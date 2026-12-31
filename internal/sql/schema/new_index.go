package schema

import (
	"errors"
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
)

// NewIndex makes the checks of sqlite3CreateIndex, in its order, for a
// CREATE INDEX statement, and returns the table and the index to make. The
// index is nil when IF NOT EXISTS finds one of the name.
func (s *Schema) NewIndex(ci *parse.CreateIndex) (*Table, *Index, error) {
	if err := ci.CheckNulls(); err != nil {
		return nil, nil, err
	}
	// The temp schema holds no table but its own schema table.
	temp := parse.EqualName(ci.Schema, "temp")
	switch n := parse.FoldName(ci.Table); {
	case ci.Schema != "" && !temp && !parse.EqualName(ci.Schema, "main"):
		return nil, nil, fmt.Errorf("unknown database %s", ci.SchemaToken)
	case (n == "sqlite_temp_master" || n == "sqlite_temp_schema") && (temp || ci.Schema == ""):
		return nil, nil, errors.New("table sqlite_temp_master may not be indexed")
	}
	t, ok := s.Table(ci.Table)
	switch {
	case !ok && temp:
		return nil, nil, fmt.Errorf("no such table: %s", ci.Table)
	case !ok:
		return nil, nil, fmt.Errorf("no such table: main.%s", ci.Table)
	case temp:
		return nil, nil, fmt.Errorf("cannot create a TEMP index on non-TEMP table \"%s\"", t.masterName())
	case parse.InternalName(t.masterName()):
		return nil, nil, fmt.Errorf("table %s may not be indexed", t.masterName())
	case t.IsView:
		return nil, nil, errors.New("views may not be indexed")
	case t.isVirtual:
		return nil, nil, errors.New("virtual tables may not be indexed")
	case parse.InternalName(ci.Name):
		return nil, nil, fmt.Errorf("object name reserved for internal use: %s", ci.Name)
	}
	if _, ok := s.Table(ci.Name); ok {
		return nil, nil, fmt.Errorf("there is already a table named %s", ci.Name)
	}
	for _, o := range s.tables {
		for _, x := range o.Indexes {
			if !parse.EqualName(x.Name, ci.Name) {
				continue
			}
			if ci.IfNotExists {
				return t, nil, nil
			}
			return nil, nil, fmt.Errorf("index %s already exists", ci.Name)
		}
	}
	if t.Columns == nil {
		return nil, nil, t.Unsupported
	}
	collate := func(name string) string {
		for _, c := range t.Columns {
			if parse.EqualName(c.Name, name) {
				return c.Collate
			}
		}
		return ""
	}
	if err := ci.CheckNew(t.Name, t.hasColumn, collate, !t.withoutRowid); err != nil {
		return nil, nil, err
	}
	x := newIndex(t, ci.Name, ci, 0, ci.Unique, s.format4)
	switch {
	case t.Unsupported != nil:
		return nil, nil, t.Unsupported
	case x.Opaque:
		return nil, nil, errors.New("unsupported: CREATE INDEX on expressions or with a WHERE")
	}
	return t, x, nil
}
