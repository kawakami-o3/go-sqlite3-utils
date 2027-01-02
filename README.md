# go-sqlite3-utils
[![test](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml/badge.svg)](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml)

A hand-written, pure Go implementation of SQLite, aiming for on-disk
compatibility with the reference `sqlite3`.

Work in progress: today it can run `SELECT` with expressions and `WHERE` on
ordinary rowid tables, and write with `CREATE TABLE`, `CREATE INDEX`,
`CREATE VIEW`, `INSERT`, `UPDATE` and `DELETE`, which keep the indexes of a
table in step. A `WHERE` searches the index that `sqlite3` would choose, and
`ORDER BY`, `GROUP BY`, `DISTINCT`, `min()` and `max()` take the order of an
index where it would. `Open` creates the file if it does not exist, and opens
a file it cannot write read-only.
Views and subqueries in `FROM` can be read, merged with the query around them
or run as co-routines as `sqlite3` would. So can inner and outer joins of
tables, views and subqueries, also in parentheses. `(SELECT ...)` and `EXISTS`
work in expressions, `IN (SELECT ...)` and `IN table` too, and may read the
query around them. So do `UNION`, `EXCEPT`, `INTERSECT` and `VALUES`, and
`WITH` before a `SELECT`, `INSERT`, `UPDATE` or `DELETE`, recursive too.
The common aggregates run, and the basic scalar functions (`lower`, `length`,
`abs`, `coalesce`, `iif`, `likely`, ...) and those on text and blobs (`substr`,
`trim`, `replace`, `hex`, `quote`, `concat`, ...).
Partial indexes (`CREATE INDEX ... WHERE`) are made, kept in step and searched
too. Indexes on expressions can be made, and their tables inserted into, but not
queried, updated or deleted from yet.
What is not implemented yet (the other functions, `WITHOUT ROWID` tables, WAL
databases, ...) returns an error starting with "unsupported:" and leaves the
file unchanged.

`BEGIN`, `COMMIT`, `ROLLBACK` and savepoints work as in `sqlite3`: a statement
that fails in a transaction is undone alone, but for the errors that end the
whole transaction, such as an I/O error. A write that fails with
"unsupported:" after it has changed something also ends the transaction, and
undoes all of it.

Another program can use the file at the same time, through `sqlite3` or this
package: both take the same locks and keep the same rollback journal. A
statement that finds the file in use fails with "database is locked" and
changes nothing; stepping it again tries again. A transaction left partway by
a crash is rolled back by whoever opens the file next. As with `sqlite3`'s
defaults, a power failure does not damage the file but may undo the last
commit, and on macOS the disk's own cache is not flushed. Locking needs open
file description locks, which Linux and macOS have; on other systems no file
can be read.

## Usage

```go
db, err := sqlite3utils.Open("/tmp/test.db")
if err != nil {
	log.Fatal(err)
}
defer db.Close()

if err := db.Exec("CREATE TABLE person(name TEXT); INSERT INTO person VALUES('ann')"); err != nil {
	log.Fatal(err)
}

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
when it is missing. The differential tests compare `EXPLAIN` opcode sequences,
which depend on the release and on some compile options, so they are pinned to
sqlite 3.54.1 built with the default options; with any other build they are
skipped. Distribution packages such as Homebrew's enable extra options, so build
the reference shell from source (the script prints its path):

```bash
SQLITE3=$(scripts/build-sqlite.sh) go test ./...
```

Without that shell, the pinned tests are skipped and the rest still run:

```bash
go test ./...
```
