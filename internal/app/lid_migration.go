package app

import (
	"context"
	"fmt"
	"os"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

func (a *App) migrateHistoricalLIDs(ctx context.Context) error {
	if a == nil || a.db == nil || a.wa == nil {
		return nil
	}
	if err := a.db.RepairLIDContacts(); err != nil {
		return fmt.Errorf("repair LID contacts: %w", err)
	}
	lids, err := a.db.HistoricalLIDJIDs()
	if err != nil {
		return fmt.Errorf("load historical LID rows: %w", err)
	}
	for _, raw := range lids {
		if err := ctx.Err(); err != nil {
			return err
		}
		lid, err := types.ParseJID(strings.TrimSpace(raw))
		if err != nil || lid.Server != types.HiddenUserServer {
			continue
		}
		pn := a.wa.ResolveLIDToPN(ctx, lid)
		if err := ctx.Err(); err != nil {
			return err
		}
		// A known phone number wins; otherwise a device-suffixed LID still
		// folds into the device-free LID that new rows use.
		var target string
		switch {
		case !pn.IsEmpty() && pn.Server == types.DefaultUserServer:
			target = canonicalJIDString(pn)
		case lid.Device != 0:
			target = canonicalJIDString(lid)
		default:
			continue
		}
		if target == raw {
			continue
		}
		pendingMedia, err := a.db.LIDMigrationPurgedMedia(raw, target)
		if err != nil {
			return fmt.Errorf("load purged alias media for historical LID %s: %w", raw, err)
		}
		for start := 0; start < len(pendingMedia); {
			end := start + 1
			for end < len(pendingMedia) && pendingMedia[end].ChatJID == pendingMedia[start].ChatJID && pendingMedia[end].MsgID == pendingMedia[start].MsgID {
				end++
			}
			for _, media := range pendingMedia[start:end] {
				if err := os.Remove(media.LocalPath); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove purged alias media for historical LID %s: %w", raw, err)
				}
			}
			media := pendingMedia[start]
			if err := a.db.ClearMessageLocalMedia(media.ChatJID, media.MsgID); err != nil {
				return fmt.Errorf("clear purged alias media for historical LID %s: %w", raw, err)
			}
			start = end
		}
		if err := a.db.MigrateLIDToPN(raw, target); err != nil {
			return fmt.Errorf("migrate historical LID %s: %w", raw, err)
		}
	}
	return nil
}
