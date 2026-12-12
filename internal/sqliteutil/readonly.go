package sqliteutil

import (
	"database/sql"
	"os"
	"strings"
)

// OpenReadOnly opens path read-only with SQLite's normal locking, so a writer
// that commits or checkpoints mid-read waits for the reader instead of
// changing the pages being read. A WAL database needs -wal and -shm for that;
// SQLite creates them when they are missing and the next writer to close
// removes them. Only when SQLite cannot create them, as in a directory this
// process cannot write, and none exist, does the read fall back to immutable
// mode. Other errors, such as a busy database, do not fall back: a writer can
// start at any moment, and an immutable reader would not notice.
//
// params holds the caller's connection parameters; the read-only ones are
// added here. The returned handle has already read the schema. The driver is
// the caller's "sqlite3" registration. Errors are matched by message: the
// CGO_ENABLED=0 sqlite3 stub that the Windows store test build compiles
// against has no sqlite3.Error.
func OpenReadOnly(path, params string) (*sql.DB, error) {
	params += "&mode=ro&_query_only=1"
	db, err := openReadable(path, params)
	if err == nil || !sidecarsUncreatable(err) || sidecarsExist(path) {
		return db, err
	}
	return openReadable(path, params+"&immutable=1")
}

func openReadable(path, params string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", FileURI(path, params))
	if err != nil {
		return nil, err
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func sidecarsUncreatable(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "unable to open database file") ||
		strings.Contains(msg, "attempt to write a readonly database")
}

// An empty -wal holds no frames, so it does not count.
func sidecarsExist(path string) bool {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if err == nil && (suffix != "-wal" || info.Size() > 0) {
			return true
		}
	}
	return false
}
