package app

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestConnectWithPresenceModeQuietSendsNoPresence(t *testing.T) {
	for _, tc := range []struct {
		mode SyncPresenceMode
		want []types.Presence
	}{
		{SyncPresenceModeNormal, []types.Presence{types.PresenceAvailable}},
		{SyncPresenceModeQuiet, nil},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			a := newTestApp(t)
			f := newFakeWA()
			a.wa = f
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := a.ConnectWithPresenceMode(ctx, tc.mode); err != nil {
				t.Fatalf("ConnectWithPresenceMode: %v", err)
			}
			f.mu.Lock()
			got := append([]types.Presence(nil), f.presenceCalls...)
			f.mu.Unlock()
			if len(got) != len(tc.want) {
				t.Fatalf("presence calls = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("presence calls = %v, want %v", got, tc.want)
				}
			}
		})
	}
}
