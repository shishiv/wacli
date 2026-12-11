package wa

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func TestParseRegistrationListKeepsLIDAndQuery(t *testing.T) {
	lid := types.NewJID("123456789012345", types.HiddenUserServer)
	pn := types.NewJID("4366412345678", types.DefaultUserServer)
	unregistered := types.NewJID("15550000001", types.DefaultUserServer)
	list := &waBinary.Node{Tag: "list", Content: []waBinary.Node{
		{Tag: "user", Attrs: waBinary.Attrs{"jid": lid, "pn_jid": pn}, Content: []waBinary.Node{
			{Tag: "contact", Attrs: waBinary.Attrs{"type": "in"}, Content: []byte("+4366412345678@c.us")},
		}},
		{Tag: "user", Attrs: waBinary.Attrs{"jid": unregistered}, Content: []waBinary.Node{
			{Tag: "contact", Attrs: waBinary.Attrs{"type": "out"}, Content: []byte("+15550000001@c.us")},
		}},
		{Tag: "user"},
	}}

	got := parseRegistrationList(list)
	if len(got) != 2 {
		t.Fatalf("got %d responses, want 2: %+v", len(got), got)
	}
	if got[0].Query != "+4366412345678" || !got[0].IsIn || got[0].JID != lid || got[0].PhoneNumber != pn {
		t.Fatalf("registered response = %+v, want LID %s for %s", got[0], lid, pn)
	}
	if got[1].Query != "+15550000001" || got[1].IsIn || got[1].JID != unregistered {
		t.Fatalf("unregistered response = %+v", got[1])
	}
}
