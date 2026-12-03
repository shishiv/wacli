package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store"
	"go.mau.fi/whatsmeow/types"
)

// refreshLIDPhoneMap copies the LID-to-phone map whatsmeow keeps in
// session.db into wacli.db's lid_phone_map, so readers of wacli.db can join
// @lid identities to phone numbers without opening the key-bearing session
// store. A store that has never paired has nothing to copy.
func (a *App) refreshLIDPhoneMap(ctx context.Context) error {
	if a == nil || a.db == nil || a.opts.ReadOnly {
		return nil
	}
	mappings, err := readSessionLIDMappings(ctx, filepath.Join(a.opts.StoreDir, "session.db"))
	if err != nil {
		return err
	}
	_, err = a.db.UpsertLIDPhoneMappings(mappings)
	return err
}

func (a *App) refreshLIDPhoneMapOrWarn(ctx context.Context) {
	if err := a.refreshLIDPhoneMap(ctx); err != nil {
		a.emitWarning(
			"lid_map_refresh_failed",
			fmt.Sprintf("warning: failed to refresh the LID phone map: %v", err),
			map[string]any{"error": err.Error()},
		)
	}
}

// readSessionLIDMappings reads whatsmeow_lid_map, plus this account's own
// LID from whatsmeow_device, through a separate read-only connection. It does
// not use immutable mode: whatsmeow may be writing the file meanwhile.
func readSessionLIDMappings(ctx context.Context, path string) ([]store.LIDPhoneMapping, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "_busy_timeout=5000&mode=ro&_query_only=1"))
	if err != nil {
		return nil, fmt.Errorf("open session sqlite: %w", err)
	}
	defer db.Close()

	var out []store.LIDPhoneMapping
	add := func(lid, pn types.JID) {
		lid, pn = lid.ToNonAD(), pn.ToNonAD()
		if lid.Server == types.HiddenUserServer && pn.Server == types.DefaultUserServer && allDigits(lid.User) && allDigits(pn.User) {
			out = append(out, store.LIDPhoneMapping{LIDJID: lid.String(), PhoneJID: pn.String()})
		}
	}
	// whatsmeow_lid_map holds bare user parts; whatsmeow_device holds full JIDs.
	err = scanSessionPairs(ctx, db, "whatsmeow_lid_map", `SELECT lid, pn FROM whatsmeow_lid_map`, func(lid, pn string) {
		add(types.JID{User: lid, Server: types.HiddenUserServer}, types.JID{User: pn, Server: types.DefaultUserServer})
	})
	if err != nil {
		return nil, err
	}
	err = scanSessionPairs(ctx, db, "whatsmeow_device", `SELECT jid, lid FROM whatsmeow_device`, func(pnText, lidText string) {
		pn, pnErr := types.ParseJID(strings.TrimSpace(pnText))
		lid, lidErr := types.ParseJID(strings.TrimSpace(lidText))
		if pnErr == nil && lidErr == nil {
			add(lid, pn)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// scanSessionPairs calls fn for each two-column row of query, and does
// nothing when table does not exist yet.
func scanSessionPairs(ctx context.Context, db *sql.DB, table, query string, fn func(a, b string)) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
		return fmt.Errorf("inspect session %s: %w", table, err)
	}
	if n == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read session %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var a, b sql.NullString
		if err := rows.Scan(&a, &b); err != nil {
			return fmt.Errorf("scan session %s: %w", table, err)
		}
		fn(a.String, b.String)
	}
	return rows.Err()
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
