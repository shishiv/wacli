package store

import (
	"fmt"
	"strings"
)

// LIDPhoneMapping pairs a LID JID with the phone-number JID WhatsApp reported
// for it, both without a device suffix (`123@lid`, `5511…@s.whatsapp.net`).
type LIDPhoneMapping struct {
	LIDJID   string
	PhoneJID string
}

// ensureLIDPhoneMap creates the fork's copy of whatsmeow's LID map. Like the
// other idempotent guards it lives in ensureCurrentSchema instead of a
// numbered migration: upstream binaries ignore the extra table, and no
// upstream migration number is taken.
//
// Sync only inserts or updates rows; `contacts prune-lid-map` deletes the
// pairs nothing else in the store names. whatsmeow forgets a LID
// once its phone number gets a new one, but history and readers may still
// hold the old LID, so its row keeps saying which number it belonged to. A
// phone JID can therefore appear in several rows; the newest updated_at is its
// current LID.
func ensureLIDPhoneMap(d *DB) error {
	if _, err := d.sql.Exec(`
		CREATE TABLE IF NOT EXISTS lid_phone_map (
			lid_jid TEXT PRIMARY KEY,
			phone_jid TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_lid_phone_map_phone_jid ON lid_phone_map(phone_jid)
	`); err != nil {
		return fmt.Errorf("create lid phone map: %w", err)
	}
	return nil
}

// UpsertLIDPhoneMappings records mappings in one transaction and returns how
// many rows it inserted or changed. Unchanged rows keep their updated_at.
func (d *DB) UpsertLIDPhoneMappings(mappings []LIDPhoneMapping) (int, error) {
	if len(mappings) == 0 {
		return 0, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`
		INSERT INTO lid_phone_map(lid_jid, phone_jid, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(lid_jid) DO UPDATE SET
			phone_jid = excluded.phone_jid,
			updated_at = excluded.updated_at
		WHERE lid_phone_map.phone_jid <> excluded.phone_jid
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := nowUTC().Unix()
	changed := 0
	for _, m := range mappings {
		res, err := stmt.Exec(m.LIDJID, m.PhoneJID, now)
		if err != nil {
			return 0, fmt.Errorf("record lid mapping: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return changed, nil
}

// RepairLIDContacts fixes contact rows written before LIDs were stored
// without a device suffix and without a phone: it folds each `X:N@lid` row,
// with its alias and tags, into `X@lid`, and clears the LID digits that older
// versions copied into phone. The digits stay in jid, so nothing is lost.
// Rerunning it changes nothing.
func (d *DB) RepairLIDContacts() error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The device-free row keeps its own names; a device row only fills blanks,
	// newest first.
	for _, step := range []struct{ name, sql string }{
		{"merge device contact rows", `
			INSERT INTO contacts(jid, phone, push_name, full_name, first_name, business_name, system_name, updated_at)
			SELECT substr(jid, 1, instr(jid, ':') - 1) || '@lid', NULL,
				push_name, full_name, first_name, business_name, system_name, updated_at
			FROM contacts WHERE jid GLOB '*:*@lid'
			ORDER BY updated_at DESC
			ON CONFLICT(jid) DO UPDATE SET
				push_name = COALESCE(NULLIF(contacts.push_name, ''), excluded.push_name),
				full_name = COALESCE(NULLIF(contacts.full_name, ''), excluded.full_name),
				first_name = COALESCE(NULLIF(contacts.first_name, ''), excluded.first_name),
				business_name = COALESCE(NULLIF(contacts.business_name, ''), excluded.business_name),
				system_name = COALESCE(NULLIF(contacts.system_name, ''), excluded.system_name),
				updated_at = max(contacts.updated_at, excluded.updated_at)`},
		{"merge device contact aliases", `
			INSERT OR IGNORE INTO contact_aliases(jid, alias, notes, updated_at)
			SELECT substr(jid, 1, instr(jid, ':') - 1) || '@lid', alias, notes, updated_at
			FROM contact_aliases WHERE jid GLOB '*:*@lid'
			ORDER BY updated_at DESC`},
		{"merge device contact tags", `
			INSERT OR IGNORE INTO contact_tags(jid, tag, updated_at)
			SELECT substr(jid, 1, instr(jid, ':') - 1) || '@lid', tag, updated_at
			FROM contact_tags WHERE jid GLOB '*:*@lid'`},
		{"drop device contact aliases", `DELETE FROM contact_aliases WHERE jid GLOB '*:*@lid'`},
		{"drop device contact tags", `DELETE FROM contact_tags WHERE jid GLOB '*:*@lid'`},
		{"drop device contact rows", `DELETE FROM contacts WHERE jid GLOB '*:*@lid'`},
		{"clear lid digits from phone", `
			UPDATE contacts SET phone = NULL
			WHERE jid GLOB '*@lid' AND phone = substr(jid, 1, instr(jid, '@') - 1)`},
	} {
		if _, err := tx.Exec(step.sql); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return tx.Commit()
}

// ListLIDPhoneMappings returns every lid_phone_map row.
func (d *DB) ListLIDPhoneMappings() ([]LIDPhoneMapping, error) {
	rows, err := d.sql.Query(`SELECT lid_jid, phone_jid FROM lid_phone_map ORDER BY phone_jid, lid_jid`)
	if err != nil {
		return nil, fmt.Errorf("list lid mappings: %w", err)
	}
	defer rows.Close()
	var out []LIDPhoneMapping
	for rows.Next() {
		var m LIDPhoneMapping
		if err := rows.Scan(&m.LIDJID, &m.PhoneJID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteLIDPhoneMappings deletes the rows that still hold exactly these
// pairs, in one transaction, and returns how many it deleted.
func (d *DB) DeleteLIDPhoneMappings(mappings []LIDPhoneMapping) (int, error) {
	if len(mappings) == 0 {
		return 0, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	deleted := 0
	for _, m := range mappings {
		res, err := tx.Exec(`DELETE FROM lid_phone_map WHERE lid_jid = ? AND phone_jid = ?`, m.LIDJID, m.PhoneJID)
		if err != nil {
			return 0, fmt.Errorf("delete lid mapping: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		deleted += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

// identityColumns lists every wacli.db column that names a person, outside
// lid_phone_map itself.
var identityColumns = []struct{ table, column string }{
	{"chats", "jid"},
	{"contacts", "jid"},
	{"contacts", "phone"},
	{"contact_aliases", "jid"},
	{"contact_tags", "jid"},
	{"groups", "owner_jid"},
	{"group_participants", "user_jid"},
	{"messages", "chat_jid"},
	{"messages", "sender_jid"},
	{"messages", "quoted_sender_jid"},
	{"status_messages", "sender_jid"},
	{"call_events", "chat_jid"},
	{"call_events", "sender_jid"},
	{"starred", "chat_jid"},
	{"starred", "sender_jid"},
	{"polls", "sender_jid"},
	{"poll_votes", "voter_jid"},
	{"message_receipts", "recipient_jid"},
}

// IdentityUsers returns the user part (see IdentityUser) of every person
// wacli.db mentions in a chat, contact, group, message, call, poll or
// receipt. A table missing from an older store contributes nothing.
func (d *DB) IdentityUsers() (map[string]bool, error) {
	users := map[string]bool{}
	for _, c := range identityColumns {
		ok, err := d.tableExists(c.table)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rows, err := d.sql.Query(`SELECT DISTINCT ` + c.column + ` FROM ` + c.table + ` WHERE ` + c.column + ` IS NOT NULL`)
		if err != nil {
			return nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return nil, err
			}
			if user, ok := IdentityUser(v); ok {
				users[user] = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return users, nil
}

// IdentityUser returns the digits that identify a person in a JID
// (`5511…@s.whatsapp.net`, `123:4@lid`), a Signal address (`123_1:0`) or a
// phone (`+5511…`). The digits may be a phone number or a LID.
func IdentityUser(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "+")
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 || (end < len(s) && !strings.ContainsRune("@:._", rune(s[end]))) {
		return "", false
	}
	return s[:end], true
}
