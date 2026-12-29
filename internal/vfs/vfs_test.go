//go:build linux || darwin

package vfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOS(t *testing.T) {
	db := filepath.Join(t.TempDir(), "test.db")
	f, err := OS.Open(db, os.O_RDWR|os.O_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Chmod(db, 0o666); err != nil {
		t.Fatal(err)
	}
	j, err := OS.CreateJournal(db+"-journal", db)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if st, err := os.Stat(db + "-journal"); err != nil || st.Mode().Perm() != 0o666 {
		t.Errorf("the journal's mode is %v, %v, want the database's", st.Mode(), err)
	}
	for _, f := range []File{f, j} {
		if _, err := f.WriteAt([]byte("x"), 0); err != nil {
			t.Error(err)
		}
		if err := f.Sync(); err != nil {
			t.Errorf("Sync: %v", err)
		}
	}
	OS.SyncDir(db)
	if f.Moved(db) {
		t.Error("the file has moved")
	}
	if err := os.Rename(db, db+"2"); err != nil {
		t.Fatal(err)
	}
	if !f.Moved(db) {
		t.Error("a renamed file has not moved")
	}
	writeOther := func() {
		if err := os.WriteFile(db, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if writeOther(); !f.Moved(db) {
		t.Error("a replaced file has not moved")
	}
}
