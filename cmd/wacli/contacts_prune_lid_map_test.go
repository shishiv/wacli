package main

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// seedLIDMapPruneStore writes a session with two pairs, one of them for a number
// with a chat in wacli.db. Only the columns the prune reads are created; the
// app tests cover whatsmeow's real schema. All numbers are invented.
func seedLIDMapPruneStore(t *testing.T) string {
	t.Helper()
	storeDir := t.TempDir()
	db := openSystemImportStore(t, storeDir)
	if err := db.UpsertChat("15550000004@s.whatsapp.net", "dm", "Caio", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	session, err := sql.Open("sqlite3", filepath.Join(storeDir, "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.Exec(`
		CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL);
		CREATE TABLE whatsmeow_device (jid TEXT PRIMARY KEY, lid TEXT);
		CREATE TABLE whatsmeow_contacts (our_jid TEXT, their_jid TEXT);
		CREATE TABLE whatsmeow_sessions (our_jid TEXT, their_id TEXT);
		CREATE TABLE whatsmeow_identity_keys (our_jid TEXT, their_id TEXT);
		CREATE TABLE whatsmeow_sender_keys (our_jid TEXT, sender_id TEXT);
		CREATE TABLE whatsmeow_privacy_tokens (our_jid TEXT, their_jid TEXT);
		CREATE TABLE whatsmeow_chat_settings (our_jid TEXT, chat_jid TEXT);
		CREATE TABLE whatsmeow_message_secrets (our_jid TEXT, chat_jid TEXT, sender_jid TEXT);
		INSERT INTO whatsmeow_lid_map VALUES ('100000000000001', '15550000001'), ('100000000000004', '15550000004');`); err != nil {
		t.Fatal(err)
	}
	return storeDir
}

func runPruneLIDMap(t *testing.T, storeDir string, args ...string) map[string]any {
	t.Helper()
	cmd := newContactsPruneLIDMapCmd(&rootFlags{storeDir: storeDir, asJSON: true, timeout: 5 * time.Second})
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	var runErr error
	raw := captureRootStdout(t, func() { runErr = cmd.Execute() })
	if runErr != nil {
		t.Fatalf("prune-lid-map %v: %v", args, runErr)
	}
	var result struct{ Data map[string]any }
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return result.Data
}

func sessionLIDCount(t *testing.T, storeDir string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(storeDir, "session.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM whatsmeow_lid_map`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestContactsPruneLIDMapDryRunListsWithoutDeleting(t *testing.T) {
	storeDir := seedLIDMapPruneStore(t)

	dry := runPruneLIDMap(t, storeDir, "--dry-run")
	pairs, _ := json.Marshal(dry["pairs"])
	if dry["would_delete"] != float64(1) || string(pairs) != `[{"lid":"100000000000001@lid","phone":"15550000001@s.whatsapp.net"}]` {
		t.Fatalf("dry run = %v", dry)
	}
	if n := sessionLIDCount(t, storeDir); n != 2 {
		t.Fatalf("dry run left %d session pairs, want 2", n)
	}

	done := runPruneLIDMap(t, storeDir, "--confirm")
	if done["deleted"] != float64(1) || done["session_deleted"] != float64(1) {
		t.Fatalf("prune = %v", done)
	}
	if n := sessionLIDCount(t, storeDir); n != 1 {
		t.Fatalf("prune left %d session pairs, want the chat's pair only", n)
	}
}

func TestContactsPruneLIDMapRefusesReadOnlyDelete(t *testing.T) {
	storeDir := seedLIDMapPruneStore(t)
	cmd := newContactsPruneLIDMapCmd(&rootFlags{storeDir: storeDir, readOnly: true, asJSON: true, timeout: 5 * time.Second})
	cmd.SetArgs([]string{"--confirm"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	if err := cmd.Execute(); err == nil {
		t.Fatal("read-only prune accepted")
	}
	if n := sessionLIDCount(t, storeDir); n != 2 {
		t.Fatalf("read-only prune left %d session pairs, want 2", n)
	}
}
