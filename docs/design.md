# 設計: Go による SQLite の再実装

## 実装サマリ

- **作るもの**: 本家 sqlite3 とオンディスク互換（読み書き両方）な SQL データベースエンジンを、Go で一から手書きする。cgo なし、C の移植・機械変換なし。
- **層構成**: 本家と同じ層を下から積む。`vfs` → `pager` → `record` → `btree` → `vdbe` → `sql`（parser / planner / codegen）→ 公開 API → `database/sql` ドライバ。
- **実行方式**: SQL → VDBE バイトコード → VM 実行。オペコード名と `EXPLAIN` の列は本家に合わせる。
- **正解**: 本家 sqlite3 CLI。機能単位では CLI と結果を突き合わせ、全体の到達度は sqllogictest の通過率で測る。
- **ゴール（M1〜M8 完了時）**: 単一ファイル DB に対して、本家の CLI と同じ SQL（JOIN・集約・サブクエリ・CTE・ウィンドウ関数・トリガ・外部キー・WAL を含む）を実行でき、互いに作った `.db` を相互に読み書きでき、sqllogictest の大部分を通る。
- **スコープ外**: [スコープ](#スコープ) を参照。

マイルストーンと実装順は [マイルストーン](#マイルストーン) にある。

## 前提と方針

| 方針 | 理由 |
|---|---|
| 手書き実装（cgo・C からの変換なし） | 実用ライブラリなら modernc.org/sqlite がある。このプロジェクトの目的は内部構造を手で書くことそのもの。 |
| 本家と同じ層構成・同じ用語 | 本家のドキュメントとソースをそのまま設計資料として使える。用語がずれると対応付けのコストが毎回かかる。 |
| VDBE バイトコード方式 | `EXPLAIN` を本家と並べて比較しながら作れる。AST 直接評価は初期は楽だが、サブクエリ・トリガ・コルーチン等で本家の資料が参考にしづらくなる。 |
| 旧コード (`storage.go`) は拡張せず置き換える | ファイル全体をメモリに展開する方式なので、カーソル走査・部分読み込み・書き込み・トランザクションのどれにも拡張できない。varint・シリアル型・ページヘッダ・オーバーフローの知見は流用する。 |
| テキストエンコーディングは UTF-8 のみ | Go の `string` と一致し、実運用の DB はほぼ UTF-8。UTF-16 DB は開いたときにエラーにする。 |
| 下層は `internal/` に置く | 層の API を固めずに作り替えられるようにする。公開するのは最上位 API とドライバだけ。 |
| リポジトリ名・モジュールパスは当面そのまま | `github.com/kawakami-o3/go-sqlite3-utils`。改名は公開 API が固まってから判断する。 |

## スコープ

### スコープ内

- ファイル形式: ページサイズ 512〜65536、テーブル B-tree / インデックス B-tree、オーバーフロー、フリーリスト、ポインタマップ（autovacuum）、WITHOUT ROWID
- トランザクション: ロールバックジャーナル（DELETE モード）、WAL、`BEGIN` / `COMMIT` / `ROLLBACK` / `SAVEPOINT`
- 同時アクセス: 本家と同じ POSIX アドバイザリロック（ロールバックジャーナルモード）。本家 CLI とこちらが同じファイルを同時に開いても壊れないこと
- SQL: `SELECT`（JOIN、集約、`GROUP BY` / `HAVING`、`DISTINCT`、`ORDER BY` / `LIMIT`、複合 SELECT、サブクエリ、CTE、再帰 CTE、ウィンドウ関数）、`INSERT` / `UPDATE` / `DELETE`（UPSERT、`RETURNING`）、`CREATE` / `DROP`（TABLE / INDEX / VIEW / TRIGGER）、`ALTER TABLE`、制約（NOT NULL / CHECK / DEFAULT / UNIQUE / PRIMARY KEY / FOREIGN KEY）、主要な `PRAGMA`、`VACUUM`、`EXPLAIN`
- 組み込み関数: コアのスカラー関数・集約関数・日付時刻関数、照合順序 `BINARY` / `NOCASE` / `RTRIM`、`LIKE` / `GLOB`
- 対応 OS: ロックとファイル同期は Unix（Linux / macOS）

### スコープ外

| 項目 | 理由 |
|---|---|
| FTS3/4/5、R*Tree、JSON 関数、その他の拡張 | エンジン本体と独立した大きな機能。本体が揃ってから個別に判断する。 |
| 仮想テーブル、ロード可能拡張 | 上と同じ。仮想テーブルのフックは VDBE の設計で塞がないようにだけしておく。 |
| UTF-16 エンコーディングの DB | 上の方針を参照。 |
| WAL の複数プロセス共有（`-shm` の本家互換） | WAL インデックスの共有メモリ形式とロック手順まで本家に合わせるのはコストが大きい。WAL は本家の「共有メモリなしの WAL」（EXCLUSIVE ロックモードでの WAL）と同じ扱いにし、開いている間は他プロセスを BUSY で締め出す。**理由**: 共有メモリなしで複数プロセスが同じ WAL を使うと互いに壊すため。WAL ファイル自体の形式は本家互換にする（閉じた後に本家がチェックポイント・読み取りできるように）。 |
| Windows のロック | Unix で完成させてから判断する。 |
| コストベースのクエリプランナ（本家の NGQP 相当） | 結果の正しさには不要。単純なヒューリスティックで索引を選ぶところまでをスコープにする。 |
| `ATTACH`、共有キャッシュ、mmap I/O、暗号化 | 単一ファイル DB の機能を揃えることを優先する。 |

## パッケージ構成

```
/                       公開 API（Open, Conn, Stmt）
/driver                 database/sql ドライバ
/internal/vfs           ファイル I/O・ロックの抽象。OS 実装とメモリ実装
/internal/pager         ページキャッシュ、DB ヘッダ、ジャーナル、WAL、ロック状態
/internal/btree         B-tree カーソル、挿入・削除・バランス、フリーリスト
/internal/record        varint、シリアル型、値、レコードのエンコード・デコード・比較
/internal/vdbe          VM、レジスタ（Mem）、オペコード、ソータ、組み込み関数の呼び出し口
/internal/sql/parse     トークナイザ、パーサ、AST
/internal/sql/schema    スキーマオブジェクト（テーブル・列・索引・ビュー・トリガ）と sqlite_schema の読み書き
/internal/sql/compile   名前解決、WHERE 解析と索引選択、コード生成（AST → VDBE）
/internal/funcs         組み込みスカラー・集約・ウィンドウ関数、照合順序
/internal/sqlitecli     テスト用: 本家 CLI の呼び出し
```

依存は上から下への一方向のみ。`record` はどこにも依存しない葉パッケージで、`btree` 以上から使われる。

## 各層の設計

詳細な形式は本家ドキュメント（[参照資料](#参照資料)）に従う。ここでは各層の責務・主な型・**その層が知らないこと**を決める。

### vfs

- `VFS`（`Open` / `Delete` / `Access`）と `File`（`ReadAt` / `WriteAt` / `Truncate` / `Sync` / `Size` / `Lock` / `Unlock` / `CheckReservedLock`）。
- 実装: `osvfs`（Unix、`fcntl` による POSIX アドバイザリロック）、`memvfs`（テスト用。書き込みの欠落・途中での失敗を注入できる）。
- ロックのバイト範囲（PENDING / RESERVED / SHARED）は本家と同じにする。**理由**: 本家とこちらが同じファイルを同時に開いたときに、互いのロックを認識させるため。
- 基本のロック（SHARED / RESERVED / EXCLUSIVE と `CheckReservedLock`）は書き込みと同時に入れる。**理由**: ジャーナルが「ホット」かどうかは「存在し、かつ誰も RESERVED を持っていない」で判定する。ロックなしで判定すると、本家が書き込み中のジャーナルをこちらがロールバックして壊す。
- POSIX ロックはプロセス単位で、同じファイルのどれか 1 つの fd を閉じるとそのプロセスのロックが全部外れる。本家と同様に inode 単位のロック表をプロセス内に持ち、fd の close を遅延させる。
- 知らないこと: ページ、ジャーナルの意味。

### pager

- `Pager`: `Get(pgno) (*Page, error)`、`Write(*Page)`（書き込み意図の宣言。初回にジャーナルへ元の内容を退避）、`Allocate()`、`Free(pgno)`、`Begin(write bool)`、`Commit()`、`Rollback()`、`Savepoint` 系。
- `Page`: ページ番号、データ（`[]byte`）、dirty フラグ、参照カウント。
- DB ヘッダ（先頭 100 バイト）の読み書きを担う。書き込みのコミット時には、ファイル変更カウンタ・version-valid-for・ページ数・フリーリスト関連の各フィールドを更新する。**理由**: これを怠ると本家がファイルを不正と判断する、またはキャッシュを無効化しない。
- ロック状態機械（NONE → SHARED → RESERVED → PENDING → EXCLUSIVE）とホットジャーナルのロールバックは本家の [atomiccommit](https://www.sqlite.org/atomiccommit.html) の手順どおりに実装する。
- WAL モードは同じ `Pager` インタフェースの裏で切り替える（読み取り時は WAL を先に探す）。
- 知らないこと: B-tree のページ構造、セル。

### record

- `Value`: 型（NULL / INTEGER / REAL / TEXT / BLOB）と値。VDBE のレジスタもこれを土台にする。
- `Decode(payload) ([]Value, error)`、遅延デコード用の `Header`（列 i のシリアル型とオフセットだけを先に引く）、`Encode([]Value) []byte`。
- `Compare(a, b []byte, KeyInfo) int`: インデックスキーの比較。`KeyInfo` は列ごとの照合順序と昇降順。
- 知らないこと: ページ、カーソル、SQL の構文。照合順序は関数として受け取る（ユーザー定義の照合順序を SQL 層から差し込めるように）。

### btree

- `BTree`（1 つの DB ファイル上の全 B-tree）: `Create(flags) (root, error)`、`Drop(root)`、`Clear(root)`、`Cursor(root, write bool, *KeyInfo)`。
- `Cursor`: `First` / `Last` / `Next` / `Prev`、`SeekRowid(rowid)`、`SeekKey(key)`（`KeyInfo` で比較）、`Rowid()`、`Payload()`（オーバーフローを跨いで読む）、`Insert(rowid or key, payload)`、`Delete()`。
- バランスは本家の `balance_nonroot` 相当（兄弟 3 ページの再配分）を実装する。**理由**: 単純な 2 分割だとページ充填率が本家と大きく異なり、`integrity_check` は通っても VACUUM 前後の比較やファイルサイズの比較で差が出る。最初は 2 分割で動かし、後で置き換えてよい。
- フリーリスト（トランクページ・リーフページ）の管理と、autovacuum 時のポインタマップ更新を担う。
- 知らないこと: 列、型アフィニティ、SQL。インデックスキーの比較は `KeyInfo` 経由のみ。

### vdbe

- `Program`: オペコード列、定数、サブプログラム（トリガ用）。`Op` は本家と同じ名前・同じ P1〜P5 の意味を持つ。
- `VM`: レジスタ（`Mem`）、カーソル配列、`Step() (Row | Done, error)`。
- ソータ（`ORDER BY` / `GROUP BY` / `CREATE INDEX` 用）: メモリ上でソートし、閾値を超えたら一時ファイルに外部マージソート。一時テーブル（ephemeral table）は一時ファイル上の B-tree で実装する。
- `EXPLAIN` は本家と同じ列（addr, opcode, p1, p2, p3, p4, p5, comment）を返す。**本家とアドレス単位で一致することは目標にしない**。同じクエリで同じ種類のループ構造になっていることを確認する道具として使う。
- 知らないこと: SQL 構文。VM は渡されたプログラムを実行するだけ。

### sql（parse / schema / compile）

- `parse`: 手書きの再帰下降パーサ。式は優先順位法で解析する。本家は Lemon の LALR だが、手書きで構造を追える方を優先する。受理する文法は本家の [lang.html](https://www.sqlite.org/lang.html) の構文図に合わせる。
- `schema`: `sqlite_schema` の各行の `sql` 列をパーサにかけてスキーマオブジェクトを作る。**理由**: 列名・宣言型（→ 型アフィニティ）・`INTEGER PRIMARY KEY`（レコード上は NULL で rowid が実値）を知るには `CREATE TABLE` 文の解析が必須。このため最小の `CREATE TABLE` パーサは読み込みパス（M1）で先に作る。スキーマクッキーが変わったら再読み込みする。
- `compile`: 名前解決 → WHERE 句の解析（項の分解、索引に使える項の抽出）→ 索引選択 → コード生成。索引選択は「等号 > 範囲 > 全走査」程度のヒューリスティックから始める。

### 公開 API と database/sql ドライバ

- ルートパッケージ: `Open(path) (*Conn, error)`、`(*Conn).Prepare(sql) (*Stmt, error)`、`(*Stmt).Bind` / `Step` / `Column` / `Reset` / `Close`。本家 C API の `prepare` / `step` / `column` と同じ形にする。
- `driver`: 上を `database/sql/driver` に適合させる薄い層。名前付き・番号付きプレースホルダに対応する。

## テスト戦略

| 手段 | 何を確かめるか |
|---|---|
| 本家 CLI オラクル（`internal/sqlitecli`） | CLI で作った `.db` をこちらで読み、結果を CLI の出力と比べる。こちらで書いた `.db` を CLI で読み、`PRAGMA integrity_check` が `ok` で内容が一致することを確認する。`.db` は `t.TempDir()` に作る。CLI が無ければ skip。 |
| 同一クエリの差分テスト | 同じ SQL スクリプトを本家とこちらで実行し、結果を比較するテーブル駆動テスト。M2 以降の主力。 |
| sqllogictest | 本家が公開している SQL テストコーパスを実行するハーネスを作り、通過率を全体の到達度の指標にする（M3 の後）。コーパスの取得元とライセンスは導入時に確認し、リポジトリには同梱せず取得スクリプトにする。 |
| 障害注入 | `memvfs` で書き込みの途中失敗・Sync 前のクラッシュを再現し、ジャーナル / WAL からの復旧後に `integrity_check` が `ok` でコミット済みの内容だけが残ることを確認する。 |
| ファズ | `go test -fuzz` で record デコーダ、B-tree ページの読み取り、パーサを対象にする。壊れた入力でパニックしないこと。 |

CI（GitHub Actions）では本家 sqlite3 をインストールしてオラクルテストを実行する。sqllogictest はジョブを分け、通過率を出力する。

## マイルストーン

各マイルストーンの終わりで「何ができるようになったか」が外から確認できるようにする。タスクは 1 タスク = 1 PR を目安に分け、番号の十の位をマイルストーンに対応させる。

| マイルストーン | 到達点 | タスク |
|---|---|---|
| M0 足場 | ビルド・テスト・CI と CLI オラクル | 000 |
| M1 読み込み基盤 | 本家が作った任意の `.db` の全テーブル・全索引をカーソルで走査できる | 010–013 |
| M2 読み取り SQL | 単一テーブルへの `SELECT`（WHERE、式、関数、ORDER BY、集約）が本家と同じ結果を返す | 020–025 |
| M3 書き込み | `CREATE TABLE` / `INSERT` / `UPDATE` / `DELETE` した `.db` を本家が読め、`integrity_check` が `ok` | 030–033 |
| M4 索引・制約・トランザクション | 索引の作成・維持・利用、制約、明示トランザクション、本家との同時アクセス | 040–044 |
| M5 API | 公開 API と `database/sql` ドライバ | 050 |
| M6 クエリ機能 | JOIN、サブクエリ、複合 SELECT、CTE、ビュー、ウィンドウ関数、UPSERT / RETURNING | 060–064 |
| M7 スキーマ機能 | ALTER TABLE、トリガ、外部キー、WITHOUT ROWID | 070–073 |
| M8 ストレージ機能 | WAL、VACUUM / autovacuum、PRAGMA 群 | 080–082 |

M5（API）を M6 より前に置くのは、M6 以降の機能を `database/sql` 経由のテストでも確認できるようにするため。M5 自体は小さい。

## 参照資料

- ファイル形式: https://www.sqlite.org/fileformat2.html
- アーキテクチャ: https://www.sqlite.org/arch.html
- VDBE オペコード: https://www.sqlite.org/opcode.html
- 原子的コミット: https://www.sqlite.org/atomiccommit.html
- ロックとファイル: https://www.sqlite.org/lockingv3.html
- WAL: https://www.sqlite.org/wal.html と fileformat2.html の WAL 節
- SQL 構文: https://www.sqlite.org/lang.html
- 型とアフィニティ: https://www.sqlite.org/datatype3.html
- クエリプランナ: https://www.sqlite.org/optoverview.html
- sqllogictest: https://www.sqlite.org/sqllogictest/
