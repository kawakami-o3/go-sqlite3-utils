// Command simple prints every row of every table in a SQLite database file.
//
//	sqlite3 /tmp/test.db "CREATE TABLE person(id integer, name text); INSERT INTO person VALUES (1, 'hoge');"
//	go run ./_example/simple /tmp/test.db
package main

import (
	"fmt"
	"os"
	"strings"

	sqlite3utils "github.com/kawakami-o3/go-sqlite3-utils"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: simple <db file>")
		os.Exit(2)
	}
	s, err := sqlite3utils.Load(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for name, table := range s.Tables {
		fmt.Println("--", name)
		for _, e := range table.Entries {
			vals := make([]string, len(e.Datas))
			for i, d := range e.Datas {
				vals[i] = d.Value
			}
			fmt.Println(strings.Join(vals, "|"))
		}
	}
}
