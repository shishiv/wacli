package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// A read-only open of a closed store creates empty sidecars so SQLite can lock;
// the next writer to close removes them.
func TestOpenReadOnlySidecarsOfClosedStoreGoAwayWithNextWriter(t *testing.T) {
	path := closedWALStore(t)
	db, err := OpenReadOnly(path)
	assertReadsClosedWALStore(t, db, err)
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() != 0 {
		t.Fatalf("-wal size = %d after a read-only open, want 0", info.Size())
	}

	writer, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteSidecars(t, path)
}

// A store directory the reader cannot write, such as a read-only mount, leaves
// SQLite no way to create -wal and -shm for a closed store.
func TestOpenReadOnlyReadsClosedStoreInReadOnlyDirectory(t *testing.T) {
	path := closedWALStore(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	defer os.Chmod(dir, 0o700)

	db, err := OpenReadOnly(path)
	assertReadsClosedWALStore(t, db, err)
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

// An empty -wal holds no frames, so it must not block the immutable fallback.
func TestOpenReadOnlyIgnoresEmptyWALInReadOnlyDirectory(t *testing.T) {
	path := closedWALStore(t)
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatalf("WriteFile -wal: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	defer os.Chmod(dir, 0o700)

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

// A writer that died with the store open leaves -wal and -shm behind. Copying
// the files of a writer that is still open produces that state.
func storeLeftOpenByCrashedWriter(t *testing.T) string {
	t.Helper()
	live := filepath.Join(t.TempDir(), "live.db")
	db, err := Open(live)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := db.UpsertChat("123@s.whatsapp.net", "direct", "Crashed", nowUTC()); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}
	path := filepath.Join(t.TempDir(), "test.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(live + suffix)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", suffix, err)
		}
		if err := os.WriteFile(path+suffix, data, 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", suffix, err)
		}
	}
	return path
}

// SQLite shares one wal-index mapping per database file within a process. A
// read-only handle that mapped it first must not make a later writer in the
// same process fail with "attempt to write a readonly database".
func TestOpenWritesWhileReadOnlyHandleIsOpenInSameProcess(t *testing.T) {
	path := storeLeftOpenByCrashedWriter(t)
	roDB, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer roDB.Close()
	if _, err := roDB.CountChats(); err != nil {
		t.Fatalf("CountChats: %v", err)
	}

	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open while read-only handle is open: %v", err)
	}
	defer db.Close()
	if err := db.UpsertChat("456@s.whatsapp.net", "direct", "Writer", nowUTC()); err != nil {
		t.Fatalf("UpsertChat while read-only handle is open: %v", err)
	}
}

// A reader that opened a closed store keeps the snapshot it started reading
// while a writer opens, rewrites every row, and closes.
func TestOpenReadOnlyKeepsSnapshotWhileWriterRewritesClosedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const chats = 2000
	writeChats := func(db *DB, name string) {
		t.Helper()
		for i := 0; i < chats; i++ {
			jid := fmt.Sprintf("%05d@s.whatsapp.net", i)
			if err := db.UpsertChat(jid, "direct", name+strings.Repeat("x", 300), nowUTC()); err != nil {
				t.Fatalf("UpsertChat: %v", err)
			}
		}
	}
	writeChats(db, "old")
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteSidecars(t, path)

	roDB, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer roDB.Close()
	rows, err := roDB.sql.Query("SELECT name FROM chats ORDER BY jid")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if !strings.HasPrefix(name, "old") {
			t.Fatalf("row %d name = %.3q, want the snapshot the read started on", read, name)
		}
		read++
		if read == 10 {
			writer, err := Open(path)
			if err != nil {
				t.Fatalf("Open writer: %v", err)
			}
			if _, err := writer.sql.Exec("DELETE FROM chats"); err != nil {
				t.Fatalf("DELETE: %v", err)
			}
			writeChats(writer, "new")
			if err := writer.Close(); err != nil {
				t.Fatalf("Close writer: %v", err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read after the writer closed: %v (after %d rows)", err, read)
	}
	if read != chats {
		t.Fatalf("read %d rows, want %d", read, chats)
	}
}
