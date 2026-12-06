package fp

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// randomFloats returns doubles covering normal and subnormal values of both
// signs, decimal-looking values, and edge cases.
func randomFloats(n int) []float64 {
	r := rand.New(rand.NewPCG(1, 2))
	out := []float64{
		1, -1, 0.1, 1.0 / 3, 49.47, 1e15, 1e16, 1e17, 1e20, 1e-5, 1e-4, 123456789012345678,
		0.5, 2.5, 9007199254740993, math.MaxFloat64, math.SmallestNonzeroFloat64,
		-math.MaxFloat64, 5e-324, 2.2250738585072014e-308, 1.7976931348623157e308,
		0.30000000000000004, 100, 1e22, 1e23, 9.999999999999999e22,
	}
	for len(out) < n {
		var f float64
		switch r.IntN(3) {
		case 0:
			f = math.Float64frombits(r.Uint64())
		case 1:
			f = float64(r.Int64N(1_000_000_000)) / math.Pow10(r.IntN(12))
		default:
			f = r.NormFloat64() * math.Pow10(r.IntN(40)-20)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func blobHex(f float64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(f))
	return fmt.Sprintf("%X", b)
}

func TestFormat(t *testing.T) {
	db := filepath.Join(t.TempDir(), "t.db")
	fs := randomFloats(3000)
	var sql strings.Builder
	for _, f := range fs {
		fmt.Fprintf(&sql, "SELECT CAST(ieee754_from_blob(x'%s') AS TEXT);\n", blobHex(f))
	}
	got := strings.Split(strings.TrimSuffix(sqlitecli.Run(t, db, sql.String()), "\n"), "\n")
	if len(got) != len(fs) {
		t.Fatalf("sqlite3 returned %d lines for %d values", len(got), len(fs))
	}
	for i, f := range fs {
		if s := Format(f); s != got[i] {
			t.Errorf("Format(%v) [%s] = %q, sqlite3 %q", f, blobHex(f), s, got[i])
		}
	}
}

func TestAtoF(t *testing.T) {
	db := filepath.Join(t.TempDir(), "t.db")
	r := rand.New(rand.NewPCG(3, 4))
	inputs := []string{
		"1", "-1", "0.1", "  2.5  ", "1e400", "-1e400", "1e-400", "4.9e-324", "2.4e-324",
		"3500000000000000.2500001", "123456789012345678901234567890", "0.000000000000000000000123456789012345678901",
		"1.", ".5", "-.5", "+3", "1e", "1e+", "12abc", "abc", "", " ", "-", ".", "1e5x", "0x10", "9007199254740993",
		"18446744073709551615", "18446744073709551616", "1.7976931348623157e308", "1.7976931348623159e308",
	}
	for _, f := range randomFloats(1500) {
		inputs = append(inputs, strconv.FormatFloat(f, 'g', -1, 64), Format(f))
	}
	for range 500 {
		var b strings.Builder
		for range 1 + r.IntN(25) {
			b.WriteByte(byte('0' + r.IntN(10)))
		}
		if r.IntN(2) == 0 {
			fmt.Fprintf(&b, ".%d", r.Uint64())
		}
		if r.IntN(2) == 0 {
			fmt.Fprintf(&b, "e%d", r.IntN(700)-350)
		}
		inputs = append(inputs, b.String())
	}
	var sql strings.Builder
	for _, in := range inputs {
		fmt.Fprintf(&sql, "SELECT hex(ieee754_to_blob(CAST('%s' AS REAL)));\n", in)
	}
	got := strings.Split(strings.TrimSuffix(sqlitecli.Run(t, db, sql.String()), "\n"), "\n")
	if len(got) != len(inputs) {
		t.Fatalf("sqlite3 returned %d lines for %d inputs", len(got), len(inputs))
	}
	for i, in := range inputs {
		f, state, _ := AtoF([]byte(in))
		if state&AnyPrefix == 0 {
			f = 0
		}
		if h := blobHex(f); h != got[i] {
			t.Errorf("AtoF(%q) = %v [%s], sqlite3 [%s]", in, f, h, got[i])
		}
	}
}
