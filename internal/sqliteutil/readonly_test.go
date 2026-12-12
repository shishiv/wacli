package sqliteutil

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// whatsmeow keeps session.db in rollback-journal mode, which leaves no
// sidecar between writes even while sync --follow holds the file open. A
// reader in the middle of a query keeps the rows it started on while that
// writer commits, and the writer's commit waits for the reader.
func TestOpenReadOnlyKeepsSnapshotWhileOpenWriterCommits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.db")
	writer, err := sql.Open("sqlite3", FileURI(path, "_busy_timeout=5000"))
	if err != nil {
		t.Fatalf("Open writer: %v", err)
	}
	defer writer.Close()
	if _, err := writer.Exec(`CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT NOT NULL)`); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	const pairs = 2000
	rewrite := func(tag string) error {
		tx, err := writer.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`DELETE FROM whatsmeow_lid_map`); err != nil {
			return err
		}
		for i := 0; i < pairs; i++ {
			if _, err := tx.Exec(`INSERT INTO whatsmeow_lid_map VALUES (?, ?)`, fmt.Sprintf("%05d", i), tag+strings.Repeat("x", 300)); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if err := rewrite("old"); err != nil {
		t.Fatalf("write old rows: %v", err)
	}

	reader, err := OpenReadOnly(path, "_busy_timeout=5000")
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer reader.Close()
	rows, err := reader.Query(`SELECT pn FROM whatsmeow_lid_map ORDER BY lid`)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer rows.Close()
	committed := make(chan error, 1)
	read := 0
	for rows.Next() {
		var pn string
		if err := rows.Scan(&pn); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if !strings.HasPrefix(pn, "old") {
			t.Fatalf("row %d pn = %.3q, want the rows the read started on", read, pn)
		}
		read++
		if read == 10 {
			go func() { committed <- rewrite("new") }()
			select {
			case err := <-committed:
				t.Fatalf("writer committed mid-read (err %v), want it to wait for the reader", err)
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read while the writer commits: %v (after %d rows)", err, read)
	}
	if read != pairs {
		t.Fatalf("read %d rows, want %d", read, pairs)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("Close rows: %v", err)
	}
	if err := <-committed; err != nil {
		t.Fatalf("writer commit after the read: %v", err)
	}
}

// A rollback-journal read creates no file, so it works in a directory the
// reader cannot write, such as a read-only mount.
func TestOpenReadOnlyReadsRollbackDBInReadOnlyDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.db")
	writer, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("Open writer: %v", err)
	}
	if _, err := writer.Exec(`CREATE TABLE whatsmeow_device (jid TEXT); INSERT INTO whatsmeow_device VALUES ('15551234567@s.whatsapp.net')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close writer: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	defer os.Chmod(dir, 0o700)

	reader, err := OpenReadOnly(path, "_busy_timeout=5000")
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer reader.Close()
	var jid string
	if err := reader.QueryRow(`SELECT jid FROM whatsmeow_device`).Scan(&jid); err != nil || jid != "15551234567@s.whatsapp.net" {
		t.Fatalf("read jid = %q, %v", jid, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("store files = %v, want only session.db", entries)
	}
}

func TestSidecarsExistCountsAnySidecarButAnEmptyWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("WriteFile db: %v", err)
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		sidecar := path + suffix
		if err := os.WriteFile(sidecar, []byte("sidecar"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", suffix, err)
		}
		if !sidecarsExist(path) {
			t.Fatalf("%s sidecar must keep SQLite locking", suffix)
		}
		if err := os.Remove(sidecar); err != nil {
			t.Fatalf("Remove %s: %v", suffix, err)
		}
	}
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatalf("WriteFile empty -wal: %v", err)
	}
	if sidecarsExist(path) {
		t.Fatalf("an empty -wal must allow the immutable fallback")
	}
}
