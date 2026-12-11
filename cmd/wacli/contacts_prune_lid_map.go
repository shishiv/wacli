package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/openclaw/wacli/internal/out"
	"github.com/openclaw/wacli/internal/store"
	"github.com/spf13/cobra"
)

type lidPairOutput struct {
	LID   string `json:"lid"`
	Phone string `json:"phone"`
}

func newContactsPruneLIDMapCmd(flags *rootFlags) *cobra.Command {
	var dryRun bool
	var confirm bool
	cmd := &cobra.Command{
		Use:   "prune-lid-map",
		Short: "Delete phone/LID pairs that belong to no chat, contact or group",
		Long: `Delete the phone/LID pairs that older "contacts check" runs left in
session.db (whatsmeow_lid_map) and wacli.db (lid_phone_map).

A pair is deleted only when neither its LID nor its phone appears anywhere
else in either database: no chat, contact, alias, tag, group, message, call,
poll, receipt, Signal session or address-book entry. A deleted pair is
learned again when that person's message carries both addresses or before a
send to the number.

Use --dry-run to list the pairs first; it only reads and works while
sync --follow runs. Deleting needs the store lock, so stop sync --follow.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dryRun {
				if err := flags.requireWritable(); err != nil {
					return err
				}
			}
			ctx, cancel := withTimeout(context.Background(), flags)
			defer cancel()

			a, lk, err := newApp(ctx, flags, !dryRun, false)
			if err != nil {
				return err
			}
			defer closeApp(a, lk)

			pairs, err := a.UnreferencedLIDPairs(ctx)
			if err != nil {
				return err
			}
			if dryRun {
				if flags.asJSON {
					return out.WriteJSON(os.Stdout, map[string]any{"would_delete": len(pairs), "pairs": lidPairOutputs(pairs)})
				}
				writeLIDPairs(os.Stdout, pairs)
				fmt.Fprintf(os.Stderr, "Would delete %d pair(s). Run without --dry-run to delete.\n", len(pairs))
				return nil
			}
			if len(pairs) == 0 {
				if flags.asJSON {
					return out.WriteJSON(os.Stdout, map[string]any{"deleted": 0, "session_deleted": 0, "index_deleted": 0})
				}
				fmt.Fprintln(os.Stderr, "No pairs to delete.")
				return nil
			}
			if !confirm {
				fmt.Fprintf(os.Stderr, "About to delete %d phone/LID pair(s) from session.db and wacli.db. This cannot be undone.\n", len(pairs))
				fmt.Fprint(os.Stderr, "Continue? [y/N] ")
				answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				answer = strings.TrimSpace(strings.ToLower(answer))
				if answer != "y" && answer != "yes" {
					fmt.Fprintln(os.Stderr, "Aborted.")
					return nil
				}
			}
			sessionDeleted, indexDeleted, err := a.DeleteLIDPairs(ctx, pairs)
			if err != nil {
				return err
			}
			if flags.asJSON {
				return out.WriteJSON(os.Stdout, map[string]any{
					"deleted":         len(pairs),
					"session_deleted": sessionDeleted,
					"index_deleted":   indexDeleted,
					"pairs":           lidPairOutputs(pairs),
				})
			}
			fmt.Fprintf(os.Stderr, "Deleted %d pair(s): %d from session.db, %d from wacli.db.\n", len(pairs), sessionDeleted, indexDeleted)
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list the pairs without deleting")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "skip confirmation prompt")
	return cmd
}

func lidPairOutputs(pairs []store.LIDPhoneMapping) []lidPairOutput {
	outs := make([]lidPairOutput, 0, len(pairs))
	for _, p := range pairs {
		outs = append(outs, lidPairOutput{LID: p.LIDJID, Phone: p.PhoneJID})
	}
	return outs
}

func writeLIDPairs(w io.Writer, pairs []store.LIDPhoneMapping) {
	tw := newTableWriter(w)
	fmt.Fprintln(tw, "PHONE\tLID")
	for _, p := range pairs {
		fmt.Fprintf(tw, "%s\t%s\n", p.PhoneJID, p.LIDJID)
	}
	_ = tw.Flush()
}
