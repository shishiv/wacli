package app

import (
	"context"

	"go.mau.fi/whatsmeow/types"
)

// canonicalJID names a person or chat, not one of their devices: a phone or
// LID JID loses its device suffix.
func canonicalJID(jid types.JID) types.JID {
	if jid.Server == types.DefaultUserServer || jid.Server == types.HiddenUserServer {
		return jid.ToNonAD()
	}
	return jid
}

func canonicalJIDString(jid types.JID) string {
	return canonicalJID(jid).String()
}

func (a *App) canonicalStoreJID(ctx context.Context, jid types.JID) types.JID {
	if a == nil || a.wa == nil {
		return canonicalJID(jid)
	}
	return canonicalJID(a.wa.ResolveLIDToPN(ctx, jid))
}

func (a *App) canonicalStoreJIDString(ctx context.Context, raw string) string {
	jid, err := types.ParseJID(raw)
	if err != nil {
		return raw
	}
	return a.canonicalStoreJID(ctx, jid).String()
}
