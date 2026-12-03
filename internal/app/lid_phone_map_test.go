package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waAdv"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// writeSessionLIDTables creates the two whatsmeow tables the LID map is read
// from, with the column shapes whatsmeow uses. All numbers are invented.
func writeSessionLIDTables(t *testing.T, path string, pairs [][2]string, devices [][2]string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL);
		CREATE TABLE IF NOT EXISTS whatsmeow_device (jid TEXT PRIMARY KEY, lid TEXT);
		DELETE FROM whatsmeow_lid_map;
		DELETE FROM whatsmeow_device;
	`); err != nil {
		t.Fatal(err)
	}
	for _, p := range pairs {
		if _, err := db.Exec(`INSERT INTO whatsmeow_lid_map(lid, pn) VALUES (?, ?)`, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range devices {
		if _, err := db.Exec(`INSERT INTO whatsmeow_device(jid, lid) VALUES (?, ?)`, d[0], d[1]); err != nil {
			t.Fatal(err)
		}
	}
}

// readLIDPhoneMap reads wacli.db the way an outside reader would.
func readLIDPhoneMap(t *testing.T, storeDir string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(storeDir, "wacli.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT lid_jid, phone_jid FROM lid_phone_map`)
	if err != nil {
		t.Fatalf("read lid_phone_map: %v", err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var lid, pn string
		if err := rows.Scan(&lid, &pn); err != nil {
			t.Fatal(err)
		}
		got[lid] = pn
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func runConnectedSync(t *testing.T, a *App) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := a.Sync(ctx, SyncOptions{
		Mode:         SyncModeFollow,
		AfterConnect: func(context.Context) error { cancel(); return nil },
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

func TestSyncCopiesSessionLIDMapIntoStore(t *testing.T) {
	a := newTestApp(t)
	a.wa = newFakeWA()
	sessionPath := filepath.Join(a.opts.StoreDir, "session.db")
	writeSessionLIDTables(t, sessionPath,
		[][2]string{
			{"100000000000001", "15550000001"},
			{"100000000000002", "15550000002"},
			{"not-a-lid", "15550000003"},
		},
		[][2]string{{"15550000009:4@s.whatsapp.net", "100000000000009:4@lid"}},
	)

	runConnectedSync(t, a)

	want := map[string]string{
		"100000000000001@lid": "15550000001@s.whatsapp.net",
		"100000000000002@lid": "15550000002@s.whatsapp.net",
		"100000000000009@lid": "15550000009@s.whatsapp.net",
	}
	if got := readLIDPhoneMap(t, a.opts.StoreDir); !reflect.DeepEqual(got, want) {
		t.Fatalf("lid_phone_map after sync = %v, want %v", got, want)
	}

	// whatsmeow drops a LID when its number gets a new one; the store keeps
	// the old pair and adds the new one.
	writeSessionLIDTables(t, sessionPath,
		[][2]string{
			{"100000000000001", "15550000001"},
			{"100000000000005", "15550000002"},
		},
		nil,
	)
	runConnectedSync(t, a)
	want["100000000000005@lid"] = "15550000002@s.whatsapp.net"
	if got := readLIDPhoneMap(t, a.opts.StoreDir); !reflect.DeepEqual(got, want) {
		t.Fatalf("lid_phone_map after second sync = %v, want %v", got, want)
	}
}

func TestSyncCopiesPairsLearnedWhileConnected(t *testing.T) {
	a := newTestApp(t)
	a.wa = newFakeWA()
	sessionPath := filepath.Join(a.opts.StoreDir, "session.db")
	writeSessionLIDTables(t, sessionPath, nil, nil)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := a.Sync(ctx, SyncOptions{
		Mode: SyncModeFollow,
		AfterConnect: func(context.Context) error {
			// whatsmeow learns a pair after the start-of-sync copy.
			writeSessionLIDTables(t, sessionPath, [][2]string{{"100000000000001", "15550000001"}}, nil)
			cancel()
			return nil
		},
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	want := map[string]string{"100000000000001@lid": "15550000001@s.whatsapp.net"}
	if got := readLIDPhoneMap(t, a.opts.StoreDir); !reflect.DeepEqual(got, want) {
		t.Fatalf("lid_phone_map after a stopped follow = %v, want %v", got, want)
	}
}

func TestSyncWithoutSessionStoreLeavesLIDMapEmpty(t *testing.T) {
	a := newTestApp(t)
	a.wa = newFakeWA()
	runConnectedSync(t, a)
	if got := readLIDPhoneMap(t, a.opts.StoreDir); len(got) != 0 {
		t.Fatalf("lid_phone_map without session.db = %v", got)
	}
}

func TestStoredLIDSenderHasNoDeviceAndNoPhone(t *testing.T) {
	a := newTestApp(t)
	f := newFakeWA()
	a.wa = f
	lid := types.JID{User: "100000000000001", Server: types.HiddenUserServer}
	f.contacts[lid] = types.ContactInfo{Found: true, PushName: "Ana Teste"}
	sender := lid
	sender.Device = 27

	f.connectEvents = []any{&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: lid, Sender: sender},
			ID:            "m-lid",
			Timestamp:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			PushName:      "Ana Teste",
		},
		Message: &waProto.Message{Conversation: proto.String("oi")},
	}}
	runConnectedSync(t, a)

	msg, err := a.db.GetMessage(lid.String(), "m-lid")
	if err != nil {
		t.Fatal(err)
	}
	if msg.SenderJID != lid.String() {
		t.Fatalf("sender_jid = %q, want %q", msg.SenderJID, lid.String())
	}
	c, err := a.db.GetContact(lid.String())
	if err != nil {
		t.Fatalf("GetContact: %v", err)
	}
	if c.Phone != "" {
		t.Fatalf("LID contact phone = %q, want empty", c.Phone)
	}
}

func TestRefreshContactsStoresLIDContactsWithoutPhone(t *testing.T) {
	a := newTestApp(t)
	f := newFakeWA()
	a.wa = f
	lid := types.JID{User: "100000000000001", Server: types.HiddenUserServer}
	pn := types.JID{User: "15550000001", Server: types.DefaultUserServer}
	f.contacts[lid] = types.ContactInfo{Found: true, PushName: "Ana Teste"}
	f.contacts[pn] = types.ContactInfo{Found: true, PushName: "Caio Teste"}

	if err := a.refreshContacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	for jid, want := range map[types.JID]string{lid: "", pn: "15550000001"} {
		c, err := a.db.GetContact(jid.String())
		if err != nil {
			t.Fatalf("GetContact %s: %v", jid, err)
		}
		if c.Phone != want {
			t.Fatalf("contact %s phone = %q, want %q", jid, c.Phone, want)
		}
	}
}

func TestEnsureAuthedFoldsUnmappedDeviceLIDHistory(t *testing.T) {
	a := newTestApp(t)
	a.wa = newFakeWA()
	device := types.JID{User: "100000000000001", Device: 27, Server: types.HiddenUserServer}
	plain := device.ToNonAD()
	group := types.JID{User: "120363000000000001", Server: types.GroupServer}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := a.db.UpsertChat(group.String(), "group", "Grupo Teste", base); err != nil {
		t.Fatal(err)
	}
	for i, sender := range []types.JID{device, plain} {
		if err := a.db.UpsertMessage(store.UpsertMessageParams{
			ChatJID:   group.String(),
			MsgID:     []string{"m-device", "m-plain"}[i],
			SenderJID: sender.String(),
			Timestamp: base.Add(time.Duration(i) * time.Second),
			Text:      "oi",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.db.UpsertContact(device.String(), device.User, "Ana Push", "", "", ""); err != nil {
		t.Fatal(err)
	}

	if err := a.EnsureAuthed(t.Context()); err != nil {
		t.Fatalf("EnsureAuthed: %v", err)
	}

	for _, id := range []string{"m-device", "m-plain"} {
		msg, err := a.db.GetMessage(group.String(), id)
		if err != nil {
			t.Fatal(err)
		}
		if msg.SenderJID != plain.String() {
			t.Fatalf("%s sender_jid = %q, want %q", id, msg.SenderJID, plain.String())
		}
	}
	lids, err := a.db.HistoricalLIDJIDs()
	if err != nil || !reflect.DeepEqual(lids, []string{plain.String()}) {
		t.Fatalf("historical LIDs = %v, %v; want only %s", lids, err, plain)
	}
	c, err := a.db.GetContact(plain.String())
	if err != nil {
		t.Fatalf("GetContact: %v", err)
	}
	if c.Phone != "" || c.Name != "Ana Push" {
		t.Fatalf("folded contact = %+v", c)
	}
}

// The copy reads whatsmeow's own schema, written by whatsmeow itself.
func TestReadSessionLIDMappingsMatchesWhatsmeowSchema(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "session.db")
	container, err := sqlstore.New(ctx, "sqlite3", sqliteutil.FileURI(path, "_foreign_keys=on"), waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	defer container.Close()
	lid := func(user string) types.JID { return types.JID{User: user, Server: types.HiddenUserServer} }
	pn := func(user string) types.JID { return types.JID{User: user, Server: types.DefaultUserServer} }
	if err := container.LIDMap.PutManyLIDMappings(ctx, []waStore.LIDMapping{
		{LID: lid("100000000000001"), PN: pn("15550000001")},
		{LID: lid("100000000000002"), PN: pn("15550000002")},
	}); err != nil {
		t.Fatal(err)
	}
	device := container.NewDevice()
	own := pn("15550000009")
	own.Device = 4
	ownLID := lid("100000000000009")
	ownLID.Device = 4
	device.ID, device.LID = &own, ownLID
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{1}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := container.PutDevice(ctx, device); err != nil {
		t.Fatal(err)
	}

	got, err := readSessionLIDMappings(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.LIDPhoneMapping{
		{LIDJID: "100000000000001@lid", PhoneJID: "15550000001@s.whatsapp.net"},
		{LIDJID: "100000000000002@lid", PhoneJID: "15550000002@s.whatsapp.net"},
		{LIDJID: "100000000000009@lid", PhoneJID: "15550000009@s.whatsapp.net"},
	}
	sort.Slice(got, func(i, j int) bool { return got[i].LIDJID < got[j].LIDJID })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("session mappings = %v, want %v", got, want)
	}
}
