package store

import (
	"reflect"
	"testing"
)

func lidPhoneMapRows(t *testing.T, db *DB) map[string]string {
	t.Helper()
	rows, err := db.sql.Query(`SELECT lid_jid, phone_jid FROM lid_phone_map`)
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

func TestUpsertLIDPhoneMappingsUpdatesChangedRowsAndKeepsForgottenOnes(t *testing.T) {
	db := openTestDB(t)

	n, err := db.UpsertLIDPhoneMappings([]LIDPhoneMapping{
		{LIDJID: "100000000000001@lid", PhoneJID: "15550000001@s.whatsapp.net"},
		{LIDJID: "100000000000002@lid", PhoneJID: "15550000002@s.whatsapp.net"},
	})
	if err != nil || n != 2 {
		t.Fatalf("first upsert = %d, %v; want 2 rows", n, err)
	}
	// A rerun with the same pairs changes nothing; a LID moved to a new
	// number is updated; a LID absent from the new snapshot stays.
	n, err = db.UpsertLIDPhoneMappings([]LIDPhoneMapping{
		{LIDJID: "100000000000001@lid", PhoneJID: "15550000001@s.whatsapp.net"},
		{LIDJID: "100000000000003@lid", PhoneJID: "15550000002@s.whatsapp.net"},
	})
	if err != nil || n != 1 {
		t.Fatalf("second upsert = %d, %v; want 1 new row", n, err)
	}
	n, err = db.UpsertLIDPhoneMappings([]LIDPhoneMapping{
		{LIDJID: "100000000000001@lid", PhoneJID: "15550000009@s.whatsapp.net"},
	})
	if err != nil || n != 1 {
		t.Fatalf("third upsert = %d, %v; want 1 changed row", n, err)
	}

	want := map[string]string{
		"100000000000001@lid": "15550000009@s.whatsapp.net",
		"100000000000002@lid": "15550000002@s.whatsapp.net",
		"100000000000003@lid": "15550000002@s.whatsapp.net",
	}
	if got := lidPhoneMapRows(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("lid_phone_map = %v, want %v", got, want)
	}
}

func TestRepairLIDContactsFoldsDeviceRowsAndClearsLIDPhones(t *testing.T) {
	db := openTestDB(t)
	// What older versions wrote: LID digits in phone, and a device-suffixed
	// row next to the plain one.
	for _, c := range []struct{ jid, phone, push, full string }{
		{"100000000000001@lid", "100000000000001", "", ""},
		{"100000000000001:27@lid", "100000000000001", "Ana Push", "Ana Teste"},
		{"100000000000002:5@lid", "100000000000002", "Bia Push", ""},
		{"15550000001@s.whatsapp.net", "15550000001", "Caio", ""},
	} {
		if err := db.UpsertContact(c.jid, c.phone, c.push, c.full, "", ""); err != nil {
			t.Fatalf("UpsertContact %s: %v", c.jid, err)
		}
	}
	if err := db.SetAlias([]string{"100000000000001:27@lid"}, "Ana"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTag([]string{"100000000000001:27@lid"}, "familia"); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		if err := db.RepairLIDContacts(); err != nil {
			t.Fatalf("RepairLIDContacts run %d: %v", run, err)
		}
	}

	var count int
	if err := db.sql.QueryRow(`SELECT count(*) FROM contacts WHERE jid GLOB '*:*@lid'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("device-suffixed LID contacts left = %d, %v", count, err)
	}
	ana, err := db.GetContact("100000000000001@lid")
	if err != nil {
		t.Fatal(err)
	}
	if ana.Phone != "" || ana.Alias != "Ana" || !reflect.DeepEqual(ana.Tags, []string{"familia"}) {
		t.Fatalf("folded LID contact = %+v", ana)
	}
	var fullName string
	if err := db.sql.QueryRow(`SELECT full_name FROM contacts WHERE jid = '100000000000001@lid'`).Scan(&fullName); err != nil || fullName != "Ana Teste" {
		t.Fatalf("folded LID contact full_name = %q, %v", fullName, err)
	}
	bia, err := db.GetContact("100000000000002@lid")
	if err != nil {
		t.Fatal(err)
	}
	if bia.Phone != "" || bia.Name != "Bia Push" {
		t.Fatalf("LID contact created from its device row = %+v", bia)
	}
	caio, err := db.GetContact("15550000001@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if caio.Phone != "15550000001" {
		t.Fatalf("phone contact lost its phone: %+v", caio)
	}
}

func TestIdentityUserReadsEveryStoredIdentityForm(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"15550000001@s.whatsapp.net", "15550000001", true},
		{"100000000000001:27@lid", "100000000000001", true},
		{"100000000000001_1:0", "100000000000001", true}, // Signal address of a LID
		{"15550000001.0:3", "15550000001", true},
		{"+15550000001", "15550000001", true},
		{"15550000001", "15550000001", true},
		{" 15550000001@s.whatsapp.net ", "15550000001", true},
		{"status@broadcast", "", false},
		{"1555 0000001", "", false},
		{"", "", false},
	} {
		got, ok := IdentityUser(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("IdentityUser(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
