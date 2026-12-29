package sqlite3utils_test

import (
	"os"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// TestMain leaves out the syncs, which change nothing that these tests see.
// TestPowerLoss checks that they are asked for where they are needed, and
// the tests of package vfs that they work.
func TestMain(m *testing.M) {
	vfs.SkipSyncForTest()
	os.Exit(m.Run())
}
