package function

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestList compares the function lists with those of the pinned
// shell.
func TestList(t *testing.T) {
	if v := sqlitecli.Version(t); v != sqlitecli.Pinned {
		t.Skipf("sqlite3 is %s, not %s", v, sqlitecli.Pinned)
	}
	if d := sqlitecli.OptionsDiff(t); d != "" {
		t.Skipf("sqlite3 is not the default build (%s)", d)
	}
	out := sqlitecli.Run(t, ":memory:", "SELECT name || '/' || narg || ' ' || type || ' ' || builtin || ' ' || "+
		"((flags & 0x80000) <> 0) || ' ' || ((flags & 0x200000) <> 0) || ' ' || ((flags & 0x800) <> 0) FROM pragma_function_list;")
	var want []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var name, typ string
		var builtin, direct, innocuous, constant int
		if _, err := fmt.Sscan(line, &name, &typ, &builtin, &direct, &innocuous, &constant); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if builtin == 0 {
			name, _, _ = strings.Cut(name, "/")
			want = append(want, name+" shell")
			continue
		}
		kind := "scalar"
		switch {
		case direct != 0:
			kind = "direct"
		case innocuous == 0:
			kind = "unsafe"
		case typ != "s":
			kind = "aggregate"
		}
		want = append(want, name+" "+kind)
		// SQLITE_FUNC_SLOCHNG does not show in the list.
		slow := strings.HasPrefix(name, "current_") || strings.HasPrefix(name, "sqlite_")
		fn, arg, _ := strings.Cut(name, "/")
		n, _ := strconv.Atoi(arg)
		if n < 0 {
			n = -n
		}
		if got := Constant(fn, n); kind == "scalar" && got != (constant != 0 || slow) {
			t.Errorf("Constant(%q, %d) = %v", fn, n, got)
		}
	}
	var got []string
	for name, list := range defs {
		for _, d := range list {
			switch d.Kind {
			case Internal: // not listed by sqlite3
			case Shell:
				got = append(got, name+" shell")
			default:
				// A window function is listed like an aggregate.
				kind := map[Kind]string{Scalar: "scalar", Aggregate: "aggregate", Window: "aggregate",
					Direct: "direct", Unsafe: "unsafe"}[d.Kind]
				got = append(got, fmt.Sprintf("%s/%d %s", name, d.NArg, kind))
			}
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if want = slices.Compact(want); !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}
