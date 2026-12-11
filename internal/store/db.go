package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/mattn/go-sqlite3"
	"github.com/openclaw/wacli/internal/fsutil"
	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store/storedb"
)

type DB struct {
	path       string
	sql        *sql.DB
	q          *storedb.Queries
	ftsEnabled bool
	// A store written by an older build has no receipt table, and a read-only
	// open cannot create one, so message queries ask for the counts only when
	// the table is there.
	receiptsEnabled bool
	readRows        queryRows
}

func Open(path string) (*DB, error) {
	return open(path, false, false)
}

func OpenReadOnly(path string) (*DB, error) {
	return openReadOnly(path, sqliteSidecarsExist)
}

// The last writer to close removes -wal and -shm. A reader that saw them a
// moment earlier opens with locking, cannot recreate them in read-only mode,
// and fails with SQLITE_CANTOPEN. Checking again picks immutable mode once
// they are gone, or locking again when another writer has opened meanwhile.
// The error is not matched by code: the CGO_ENABLED=0 sqlite3 stub that the
// Windows store test build compiles against has no sqlite3.Error.
func openReadOnly(path string, sidecarsExist func(string) bool) (*DB, error) {
	for attempt := 1; ; attempt++ {
		immutable := !sidecarsExist(path)
		db, err := open(path, true, immutable)
		if err == nil || immutable || attempt == 3 {
			return db, err
		}
	}
}

func open(path string, readOnly, immutable bool) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("db path is required")
	}
	// Reject paths that could inject SQLite URI parameters (#59).
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("db path must not contain '?' or '#'")
	}
	if readOnly {
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
	} else if err := fsutil.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}

	db, err := sql.Open("sqlite3", sqliteURI(path, readOnly, immutable))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	s := &DB{path: path, sql: db, q: storedb.New(db)}
	if readOnly {
		if err := s.validateReadable(); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open read-only sqlite: %w", err)
		}
		s.ftsEnabled = s.detectMessagesFTS()
		s.receiptsEnabled = s.hasTable("message_receipts")
		return s, nil
	}
	if err := s.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.receiptsEnabled = s.hasTable("message_receipts")
	if err := sqliteutil.ChmodFiles(path, 0o600); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (d *DB) validateReadable() error {
	var n int
	return d.sql.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n)
}

func (d *DB) hasTable(name string) bool {
	ok, err := d.tableExists(name)
	return err == nil && ok
}

func sqliteURI(path string, readOnly, immutable bool) string {
	params := "_foreign_keys=on&_busy_timeout=5000"
	if readOnly {
		params += "&mode=ro&_query_only=1&readonly_shm=1"
		if immutable {
			params += "&immutable=1"
		}
	}
	return sqliteutil.FileURI(path, params)
}

// An empty -wal holds no frames. A read-only open that fails on a WAL
// database without -shm leaves one behind.
func sqliteSidecarsExist(path string) bool {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if err == nil && (suffix != "-wal" || info.Size() > 0) {
			return true
		}
	}
	return false
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

func (d *DB) init() error {
	// Pragmas: keep consistent for writers/readers.
	_, _ = d.sql.Exec("PRAGMA journal_mode=WAL;")
	_, _ = d.sql.Exec("PRAGMA synchronous=NORMAL;")
	_, _ = d.sql.Exec("PRAGMA temp_store=MEMORY;")
	_, _ = d.sql.Exec("PRAGMA foreign_keys=ON;")

	if err := d.ensureSchema(); err != nil {
		return err
	}

	if err := d.cleanupChanges(); err != nil {
		return err
	}

	// Detect FTS5 availability independently of migration state. The migration
	// sets ftsEnabled only on first run; subsequent opens skip the migration.
	if !d.ftsEnabled {
		d.ftsEnabled = d.detectMessagesFTS()
	}

	return nil
}

func (d *DB) detectMessagesFTS() bool {
	ok, err := d.tableExists("messages_fts")
	if err != nil || !ok {
		return false
	}
	hasDisplayText, err := d.tableHasColumn("messages_fts", "display_text")
	if err != nil || !hasDisplayText {
		return false
	}
	// One row is enough: a build without FTS5 fails as soon as the table is
	// read. count(*) would walk the whole index on every open, a cost that
	// grows with the archive and that every command pays.
	var rowid int64
	err = d.sql.QueryRow("SELECT rowid FROM messages_fts LIMIT 1").Scan(&rowid)
	return err == nil || errors.Is(err, sql.ErrNoRows)
}
