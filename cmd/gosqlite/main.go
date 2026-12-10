// Command gosqlite runs one SQL statement against a database file and prints
// the result rows, one per line, in the style of sqlite3's `.mode quote`.
//
//	gosqlite FILE SQL
package main

import (
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gosqlite FILE SQL")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(path, sql string) error {
	db, err := sqlite.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	// Every statement in turn, stopping at the first error.
	for sql != "" {
		st, tail, err := db.PrepareTail(sql)
		if err != nil {
			return err
		}
		sql = tail
		if st == nil {
			continue
		}
		err = printRows(st)
		st.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func printRows(st *sqlite.Stmt) error {
	for {
		ok, err := st.Step()
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		fields := make([]string, st.ColumnCount())
		for i := range fields {
			fields[i] = quote(st.Column(i))
		}
		fmt.Println(strings.Join(fields, ","))
	}
}

// quote formats v like `.mode quote`, except that a non-integral REAL is
// printed in Go's shortest form rather than with sqlite3's printf.
func quote(v sqlite.Value) string {
	switch v.Type {
	case sqlite.Integer:
		return strconv.FormatInt(v.Int, 10)
	case sqlite.Real:
		f := v.Float
		switch {
		case math.IsInf(f, 1):
			return "Inf"
		case math.IsInf(f, -1):
			return "-Inf"
		case f == math.Trunc(f) && f >= -0x1p63 && f < 0x1p63:
			// sqlite3 prints a REAL that fits in an int64 as "%lld.0".
			return strconv.FormatFloat(f, 'f', 1, 64)
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	case sqlite.Text:
		return "'" + strings.ReplaceAll(string(v.Bytes), "'", "''") + "'"
	case sqlite.Blob:
		return "X'" + hex.EncodeToString(v.Bytes) + "'"
	}
	return "NULL"
}
