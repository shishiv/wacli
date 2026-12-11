package app

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store"
	"go.mau.fi/whatsmeow/proto/waAdv"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func readSessionLIDMap(t *testing.T, path string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got := map[string]string{}
	if err := scanSessionPairs(t.Context(), db, "whatsmeow_lid_map", `SELECT lid, pn FROM whatsmeow_lid_map`, func(lid, pn string) { got[lid] = pn }); err != nil {
		t.Fatal(err)
	}
	return got
}

// Pairs are kept when anything in either database names the person; only
// pairs that a registration check alone produced are deleted. The session is
// written by whatsmeow itself, so the columns read match its schema. All
// numbers are invented.
func TestPruneLIDPairsDeletesOnlyPairsNothingElseNames(t *testing.T) {
	ctx := t.Context()
	a := newTestApp(t)
	sessionPath := filepath.Join(a.StoreDir(), "session.db")
	container, err := sqlstore.New(ctx, "sqlite3", sqliteutil.FileURI(sessionPath, "_foreign_keys=on"), waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	lid := func(user string) types.JID { return types.JID{User: user, Server: types.HiddenUserServer} }
	pn := func(user string) types.JID { return types.JID{User: user, Server: types.DefaultUserServer} }
	device := container.NewDevice()
	own, ownLID := pn("15550000009"), lid("100000000000009")
	own.Device, ownLID.Device = 4, 4
	device.ID, device.LID = &own, ownLID
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{1}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := container.PutDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	if err := container.LIDMap.PutManyLIDMappings(ctx, []waStore.LIDMapping{
		{LID: lid("100000000000001"), PN: pn("15550000001")}, // checked only
		{LID: lid("100000000000002"), PN: pn("15550000002")}, // address-book contact
		{LID: lid("100000000000003"), PN: pn("15550000003")}, // Signal session with the LID
		{LID: lid("100000000000004"), PN: pn("15550000004")}, // chat in wacli.db
		{LID: lid("100000000000005"), PN: pn("15550000005")}, // group member by LID
		{LID: lid("100000000000009"), PN: pn("15550000009")}, // this account
	}); err != nil {
		t.Fatal(err)
	}
	if err := device.Contacts.PutContactName(ctx, pn("15550000002"), "Ana", "Ana Teste"); err != nil {
		t.Fatal(err)
	}
	sessionLID := lid("100000000000003")
	sessionLID.Device = 2
	if err := device.Sessions.PutSession(ctx, sessionLID.SignalAddress().String(), []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := container.Close(); err != nil {
		t.Fatal(err)
	}

	if err := a.DB().UpsertChat("15550000004@s.whatsapp.net", "dm", "Caio", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.DB().UpsertGroup("120363000000000001@g.us", "Familia", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.DB().ReplaceGroupParticipants("120363000000000001@g.us", []store.GroupParticipant{{UserJID: "100000000000005@lid", Role: "member"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.refreshLIDPhoneMap(ctx); err != nil {
		t.Fatal(err)
	}
	// wacli.db keeps LIDs whatsmeow already forgot: one of a checked number,
	// one of a number with a chat.
	if _, err := a.DB().UpsertLIDPhoneMappings([]store.LIDPhoneMapping{
		{LIDJID: "100000000000006@lid", PhoneJID: "15550000006@s.whatsapp.net"},
		{LIDJID: "100000000000007@lid", PhoneJID: "15550000004@s.whatsapp.net"},
	}); err != nil {
		t.Fatal(err)
	}

	pairs, err := a.UnreferencedLIDPairs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.LIDPhoneMapping{
		{LIDJID: "100000000000001@lid", PhoneJID: "15550000001@s.whatsapp.net"},
		{LIDJID: "100000000000006@lid", PhoneJID: "15550000006@s.whatsapp.net"},
	}
	if !reflect.DeepEqual(pairs, want) {
		t.Fatalf("unreferenced pairs = %v, want %v", pairs, want)
	}

	sessionDeleted, indexDeleted, err := a.DeleteLIDPairs(ctx, pairs)
	if err != nil {
		t.Fatal(err)
	}
	if sessionDeleted != 1 || indexDeleted != 2 {
		t.Fatalf("deleted %d session and %d index rows, want 1 and 2", sessionDeleted, indexDeleted)
	}
	wantSession := map[string]string{
		"100000000000002": "15550000002",
		"100000000000003": "15550000003",
		"100000000000004": "15550000004",
		"100000000000005": "15550000005",
		"100000000000009": "15550000009",
	}
	if got := readSessionLIDMap(t, sessionPath); !reflect.DeepEqual(got, wantSession) {
		t.Fatalf("whatsmeow_lid_map = %v, want %v", got, wantSession)
	}
	wantIndex := map[string]string{"100000000000007@lid": "15550000004@s.whatsapp.net"}
	for l, p := range wantSession {
		wantIndex[l+"@lid"] = p + "@s.whatsapp.net"
	}
	if got := readLIDPhoneMap(t, a.StoreDir()); !reflect.DeepEqual(got, wantIndex) {
		t.Fatalf("lid_phone_map = %v, want %v", got, wantIndex)
	}
	if again, err := a.UnreferencedLIDPairs(ctx); err != nil || len(again) != 0 {
		t.Fatalf("second run = %v, %v; want nothing left", again, err)
	}
}

// A session.db whose schema lacks a column the check relies on must not be
// pruned: the missing column could hold the only reference to a contact.
func TestUnreferencedLIDPairsRefusesUnknownSessionSchema(t *testing.T) {
	a := newTestApp(t)
	writeSessionLIDTables(t, filepath.Join(a.StoreDir(), "session.db"), [][2]string{{"100000000000001", "15550000001"}}, nil)
	_, err := a.UnreferencedLIDPairs(t.Context())
	if err == nil || !strings.Contains(err.Error(), "whatsmeow_contacts.their_jid") {
		t.Fatalf("err = %v, want refusal naming the missing column", err)
	}
}
