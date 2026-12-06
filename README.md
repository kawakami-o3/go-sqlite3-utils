# go-sqlite3-utils
[![test](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml/badge.svg)](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml)

A hand-written, pure Go implementation of SQLite, aiming for on-disk
compatibility with the reference `sqlite3`.

Work in progress: today it can run `SELECT * FROM table` on ordinary rowid
tables in a database file created by `sqlite3`, reading only. Views,
`WITHOUT ROWID` tables and generated columns return an "unsupported" error.

## Usage

```go
db, err := sqlite3utils.Open("/tmp/test.db")
if err != nil {
	log.Fatal(err)
}
defer db.Close()

st, err := db.Prepare("SELECT * FROM person")
if err != nil {
	log.Fatal(err)
}
defer st.Close()
for {
	ok, err := st.Step()
	if err != nil {
		log.Fatal(err)
	}
	if !ok {
		break
	}
	switch v := st.Column(0); v.Type {
	case sqlite3utils.Integer:
		fmt.Println(v.Int)
	case sqlite3utils.Real:
		fmt.Println(v.Float)
	case sqlite3utils.Text, sqlite3utils.Blob:
		fmt.Printf("%q\n", v.Bytes)
	default: // sqlite3utils.Null
		fmt.Println("NULL")
	}
}
```

Or from the command line, printing rows like `sqlite3`'s `.mode quote`:

```bash
go run ./cmd/gosqlite /tmp/test.db "SELECT * FROM person"
go run ./cmd/gosqlite /tmp/test.db "EXPLAIN SELECT * FROM person"
```

## Development

Tests use the reference `sqlite3` command-line shell as an oracle. It is taken
from `$SQLITE3` if set, otherwise from `PATH`; tests that need it are skipped
when it is missing. The differential tests compare `EXPLAIN` opcode sequences
and are pinned to sqlite 3.54.1; with any other version they are skipped. On
macOS, Homebrew's sqlite can be used when it is at that version:

```bash
SQLITE3=/opt/homebrew/opt/sqlite/bin/sqlite3 go test ./...
```

Without a 3.54.1 shell, the pinned tests are skipped and the rest still run:

```bash
go test ./...
```
