package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store"
)

// sessionIdentityColumns lists the session.db columns that name a person the
// account has a relationship with: its own device, address-book contacts,
// Signal sessions and keys, privacy tokens, chat settings and message
// secrets. A phone/LID pair that only `contacts check` asked about appears in
// none of them.
var sessionIdentityColumns = []struct{ table, column string }{
	{"whatsmeow_device", "jid"},
	{"whatsmeow_device", "lid"},
	{"whatsmeow_contacts", "their_jid"},
	{"whatsmeow_sessions", "their_id"},
	{"whatsmeow_identity_keys", "their_id"},
	{"whatsmeow_sender_keys", "sender_id"},
	{"whatsmeow_privacy_tokens", "their_jid"},
	{"whatsmeow_chat_settings", "chat_jid"},
	{"whatsmeow_message_secrets", "chat_jid"},
	{"whatsmeow_message_secrets", "sender_jid"},
}

// UnreferencedLIDPairs returns the phone/LID pairs in session.db's
// whatsmeow_lid_map and wacli.db's lid_phone_map whose LID and phone are both
// absent from every other table of either database. Those are the pairs
// older `contacts check` runs left behind; a pair of anyone the account has
// a chat, contact, group, message or Signal session with is kept. It only
// reads, so it is safe while sync --follow runs.
func (a *App) UnreferencedLIDPairs(ctx context.Context) ([]store.LIDPhoneMapping, error) {
	users, err := a.db.IdentityUsers()
	if err != nil {
		return nil, err
	}
	pairs, err := a.db.ListLIDPhoneMappings()
	if err != nil {
		return nil, err
	}
	sessionPath := filepath.Join(a.opts.StoreDir, "session.db")
	if _, err := os.Stat(sessionPath); err == nil {
		db, err := sqliteutil.OpenReadOnly(sessionPath, sessionSQLiteParams)
		if err != nil {
			return nil, fmt.Errorf("open read-only session sqlite: %w", err)
		}
		defer db.Close()
		var sessionPairs []store.LIDPhoneMapping
		err = scanSessionPairs(ctx, db, "whatsmeow_lid_map", `SELECT lid, pn FROM whatsmeow_lid_map`, func(lid, pn string) {
			if allDigits(lid) && allDigits(pn) {
				sessionPairs = append(sessionPairs, store.LIDPhoneMapping{LIDJID: lid + "@lid", PhoneJID: pn + "@s.whatsapp.net"})
			}
		})
		if err != nil {
			return nil, err
		}
		if len(sessionPairs) > 0 || len(pairs) > 0 {
			if err := addSessionIdentityUsers(ctx, db, users); err != nil {
				return nil, err
			}
		}
		pairs = append(pairs, sessionPairs...)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	seen := map[store.LIDPhoneMapping]bool{}
	var out []store.LIDPhoneMapping
	for _, p := range pairs {
		lid, lidOK := lidPairUser(p.LIDJID, "@lid")
		pn, pnOK := lidPairUser(p.PhoneJID, "@s.whatsapp.net")
		if !lidOK || !pnOK || users[lid] || users[pn] || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PhoneJID != out[j].PhoneJID {
			return out[i].PhoneJID < out[j].PhoneJID
		}
		return out[i].LIDJID < out[j].LIDJID
	})
	return out, nil
}

// DeleteLIDPairs deletes exactly these pairs from session.db's
// whatsmeow_lid_map and from wacli.db's lid_phone_map, and returns how many
// rows each lost. The caller must hold the store lock: whatsmeow caches the
// LID map in memory, so a running client would keep a deleted pair and skip
// rewriting it.
func (a *App) DeleteLIDPairs(ctx context.Context, pairs []store.LIDPhoneMapping) (sessionDeleted, indexDeleted int, err error) {
	if a.opts.ReadOnly {
		return 0, 0, fmt.Errorf("read-only mode: command would delete LID pairs")
	}
	if len(pairs) == 0 {
		return 0, 0, nil
	}
	sessionPath := filepath.Join(a.opts.StoreDir, "session.db")
	if _, statErr := os.Stat(sessionPath); statErr == nil {
		if sessionDeleted, err = deleteSessionLIDPairs(ctx, sessionPath, pairs); err != nil {
			return 0, 0, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return 0, 0, statErr
	}
	indexDeleted, err = a.db.DeleteLIDPhoneMappings(pairs)
	return sessionDeleted, indexDeleted, err
}

func deleteSessionLIDPairs(ctx context.Context, path string, pairs []store.LIDPhoneMapping) (int, error) {
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "_busy_timeout=5000"))
	if err != nil {
		return 0, fmt.Errorf("open session sqlite: %w", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='whatsmeow_lid_map'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("inspect session whatsmeow_lid_map: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	deleted := 0
	for _, p := range pairs {
		lid, _ := lidPairUser(p.LIDJID, "@lid")
		pn, _ := lidPairUser(p.PhoneJID, "@s.whatsapp.net")
		res, err := tx.ExecContext(ctx, `DELETE FROM whatsmeow_lid_map WHERE lid = ? AND pn = ?`, lid, pn)
		if err != nil {
			return 0, fmt.Errorf("delete session lid mapping: %w", err)
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		deleted += int(rows)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

func addSessionIdentityUsers(ctx context.Context, db *sql.DB, users map[string]bool) error {
	for _, c := range sessionIdentityColumns {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n); err != nil {
			return fmt.Errorf("inspect session %s: %w", c.table, err)
		}
		if n == 0 {
			// A column whatsmeow renamed would hide its references and get
			// a real contact's pair deleted.
			return fmt.Errorf("session.db has no %s.%s column; refusing to decide which LID pairs are in use", c.table, c.column)
		}
		err := scanSessionPairs(ctx, db, c.table, `SELECT DISTINCT `+c.column+`, '' FROM `+c.table, func(v, _ string) {
			if user, ok := store.IdentityUser(v); ok {
				users[user] = true
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// lidPairUser returns the digits of a device-free JID on server suffix.
func lidPairUser(jid, suffix string) (string, bool) {
	user, ok := strings.CutSuffix(jid, suffix)
	return user, ok && allDigits(user)
}
