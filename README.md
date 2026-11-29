# go-sqlite3-utils
[![test](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml/badge.svg)](https://github.com/kawakami-o3/go-sqlite3-utils/actions/workflows/test.yml)

A hand-written, pure Go implementation of SQLite, aiming for on-disk
compatibility with the reference `sqlite3`.

Work in progress: today the package can only read a database file into memory.
This reader will be replaced by a pager / B-tree based implementation.

## Usage

```go
s, err := sqlite3utils.Load("/tmp/test.db")
// first value of the second row in table "person"
v := s.Tables["person"].Entries[1].Datas[0].Value
```

See [_example/simple](_example/simple) for a runnable example.

## Development

Tests use the reference `sqlite3` command-line shell as an oracle. It is taken
from `$SQLITE3` if set, otherwise from `PATH`; tests that need it are skipped
when it is missing.

```bash
go test ./...
```
