package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
)

// backup is the command that writes everybody's data, still encrypted, to out
// as a tar. An error means that what came out is not a backup.
func backup(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("usage: eve-mcp backup > FILE.tar")
	}
	if isTerminal(out) {
		return errors.New("backup: this writes a file, not text for a terminal; send it somewhere: eve-mcp backup > FILE.tar")
	}
	o, err := dataOptions(getenv)
	if err != nil {
		return err
	}
	if err := accounts.Backup(ctx, o, out); err != nil {
		return fmt.Errorf("backup failed, do not keep what was written: %w", err)
	}
	return nil
}

// restore is the command that reads such a tar and lays it ready for the next
// start.
func restore(ctx context.Context, args []string, getenv func(string) string, in io.Reader, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("usage: eve-mcp restore < FILE.tar")
	}
	if isTerminal(in) {
		return errors.New("restore: no backup to read; send one in: docker exec -i eve-mcp-app /eve-mcp restore < FILE.tar")
	}
	o, err := dataOptions(getenv)
	if err != nil {
		return err
	}
	r, err := accounts.Restore(ctx, o, in)
	if err != nil {
		return fmt.Errorf("restore: %w. Nothing was changed", err)
	}
	removed := ""
	if r.Removed > 0 {
		removed = fmt.Sprintf("\n%d more were being removed when it was made; the restart finishes that.", r.Removed)
	}
	_, err = fmt.Fprintf(out, `The backup is good and lies ready, with %d users.%s
Nothing has changed yet. To start using it: docker restart -t 45 eve-mcp-app
Everybody is cut off then. Sign in as the admin, check the users, and choose Let everyone back in on the People page. MCP clients have to log in again.
`, r.Users, removed)
	return err
}

func dataOptions(getenv func(string) string) (accounts.Options, error) {
	cfg, err := config.Load(getenv)
	return accounts.Options{Dir: cfg.DataDir, Key: cfg.SecretKey, AdminDiscordID: cfg.DiscordOwnerID}, err
}

func isTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
