package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenUsesExactPercentEscapedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store%3fprod%23one", "wacli.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.UpsertChat("123@s.whatsapp.net", "direct", "Exact", nowUTC()); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Stat exact db path: %v", err)
	}

	roDB, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer roDB.Close()
	count, err := roDB.CountChats()
	if err != nil {
		t.Fatalf("CountChats: %v", err)
	}
	if count != 1 {
		t.Fatalf("CountChats = %d, want exact DB row", count)
	}
}

func TestOpenReadOnlyDoesNotCreateWALSidecars(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteSidecars(t, path)

	roDB, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	if err := roDB.Close(); err != nil {
		t.Fatalf("Close read-only: %v", err)
	}
	assertNoSQLiteSidecars(t, path)
}

func TestOpenReadOnlyReadsLiveWALSidecars(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := db.UpsertChat("123@s.whatsapp.net", "direct", "Live", nowUTC()); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}
	assertSQLiteSidecarsExist(t, path)

	roDB, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer roDB.Close()
	count, err := roDB.CountChats()
	if err != nil {
		t.Fatalf("CountChats: %v", err)
	}
	if count != 1 {
		t.Fatalf("CountChats = %d, want live WAL row", count)
	}
}

func TestOpenReadOnlyUsesLockingForAnySQLiteSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(path, []byte(""), 0o600); err != nil {
		t.Fatalf("WriteFile db: %v", err)
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		sidecar := path + suffix
		if err := os.WriteFile(sidecar, []byte("sidecar"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", suffix, err)
		}
		if !sqliteSidecarsExist(path) {
			t.Fatalf("%s sidecar must preserve SQLite locking", suffix)
		}
		if err := os.Remove(sidecar); err != nil {
			t.Fatalf("Remove %s: %v", suffix, err)
		}
	}
	if sqliteSidecarsExist(path) {
		t.Fatalf("clean read-only open must use immutable mode")
	}
}

func closedWALStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.UpsertChat("123@s.whatsapp.net", "direct", "Closed", nowUTC()); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteSidecars(t, path)
	return path
}

func assertReadsClosedWALStore(t *testing.T, db *DB, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer db.Close()
	count, err := db.CountChats()
	if err != nil {
		t.Fatalf("CountChats: %v", err)
	}
	if count != 1 {
		t.Fatalf("CountChats = %d, want checkpointed row", count)
	}
}

// The last writer closed between the reader's sidecar check and its open, so
// the reader chose locking mode for a WAL database whose -wal and -shm are gone.
func TestOpenReadOnlySurvivesSidecarsRemovedBeforeOpen(t *testing.T) {
	path := closedWALStore(t)
	checks := 0
	sawSidecarsOnce := func(string) bool {
		checks++
		return checks == 1
	}
	db, err := openReadOnly(path, sawSidecarsOnce)
	assertReadsClosedWALStore(t, db, err)
	if checks != 2 {
		t.Fatalf("sidecar checks = %d, want a recheck after the failed locking open", checks)
	}
}

// That failed locking open leaves an empty -wal, which must not send every
// later reader down the same failing path.
func TestOpenReadOnlyIgnoresEmptyWALLeftByFailedReader(t *testing.T) {
	path := closedWALStore(t)
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatalf("WriteFile -wal: %v", err)
	}
	db, err := OpenReadOnly(path)
	assertReadsClosedWALStore(t, db, err)
}

func assertNoSQLiteSidecars(t *testing.T, path string) {
	t.Helper()
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s stat error = %v, want not exist", path+suffix, err)
		}
	}
}

func assertSQLiteSidecarsExist(t *testing.T, path string) {
	t.Helper()
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err != nil {
			t.Fatalf("%s stat error = %v, want exist", path+suffix, err)
		}
	}
}
