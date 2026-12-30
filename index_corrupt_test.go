package sqlite3utils_test

import (
	"encoding/binary"
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	ixCorruptSeeds = flag.Int("ixcorruptseeds", 80, "damaged files of TestIndexWritesCorrupt")
	ixCorruptFrom  = flag.Int("ixcorruptfrom", 0, "the first seed of TestIndexWritesCorrupt")
)

// TestIndexWritesCorrupt writes to tables whose indexes are damaged: the
// error and the file left must be sqlite3's.
// Of 15000 seeds two differ, 473 and 21044: an entry whose header size is
// damaged has sqlite3 read memory after the page, so that its own result
// changes from run to run.
func TestIndexWritesCorrupt(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	data := readFile(t, sqlitecli.NewDB(t, indexSetup(512, 300, "i", "CASE i % 4 WHEN 0 THEN 300 ELSE i % 40 END", "CREATE INDEX tb ON t(b); CREATE UNIQUE INDEX tc ON t(z, c)")+indexFill+";"))
	// The pages of indexes.
	var pages []int
	for p := 1; p < len(data)/512; p++ {
		if k := data[p*512]; k == 2 || k == 10 {
			pages = append(pages, p)
		}
	}
	stmts := []string{"DELETE FROM t WHERE a % 3 = 0", "INSERT INTO t SELECT k + 1000, v, w, k + 1000 FROM src", "UPDATE t SET b = b || 'x', z = -z WHERE a % 2 = 0", "DELETE FROM t", "INSERT INTO t VALUES(5000, '05', 1, 2)"}
	for seed := *ixCorruptFrom; seed < *ixCorruptFrom+*ixCorruptSeeds; seed++ {
		rnd := rand.New(rand.NewSource(int64(seed)))
		d := append([]byte(nil), data...)
		for n := 1 + rnd.Intn(3); n > 0; n-- {
			pg := d[pages[rnd.Intn(len(pages))]*512:][:512]
			nCell := int(binary.BigEndian.Uint16(pg[3:]))
			switch rnd.Intn(4) {
			case 0: // the header or the cell pointers
				pg[rnd.Intn(min(512, 12+2*nCell))] = byte(rnd.Intn(256))
			case 1: // the start of a cell
				if at := int(binary.BigEndian.Uint16(pg[12:])); at < 500 {
					pg[at+rnd.Intn(12)] = byte(rnd.Intn(256))
				}
			case 2:
				pg[rnd.Intn(512)] ^= 1 << rnd.Intn(8)
			default:
				pg[1+rnd.Intn(11)] = byte(rnd.Intn(4))
			}
		}
		s := stmts[rnd.Intn(len(stmts))]
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
			writeFile(t, a, d)
			writeFile(t, b, d)
			_, want := sqlitecli.RunErr(t, b, cliPrelude+s+";\n")
			if got := errString(goExec(a, s)); got != want && !(want == "database disk image is malformed" && len(got) > len(want) && got[:len(want)] == want) {
				t.Errorf("%s: err = %q, want %q", s, got, want)
			}
			if string(readFile(t, a)) != string(readFile(t, b)) {
				t.Errorf("%s: the files differ (%q)", s, want)
			}
		})
	}
}
