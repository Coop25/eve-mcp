package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/security"
)

// leftOutError means that a backup is good, but lacks the people it names.
type leftOutError []string

func (e leftOutError) Error() string {
	return fmt.Sprintf("the backup is good, but without %s: their file is damaged or gone. Older backups may still have it, so keep those", strings.Join(e, ", "))
}

// backup is the command that writes everybody's data, still encrypted, to out
// as a tar. An error other than leftOutError means that what came out is not a
// backup.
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
	left, err := accounts.Backup(ctx, o, out)
	if err != nil {
		return fmt.Errorf("backup failed, do not keep what was written: %w", err)
	}
	if len(left) == 0 {
		return nil
	}
	var names leftOutError
	for _, u := range left {
		names = append(names, security.Sanitize(u.Name))
	}
	alerts := security.NewAlerter(getenv("ALERT_DISCORD_WEBHOOK"), nil, security.NewLogger(os.Stderr, slog.LevelInfo))
	alerts.Send(ctx, "backup_incomplete", map[string]string{"without": strings.Join(names, ", ")})
	return names
}

// backupStored is the command that says that a complete backup is in its place.
// Only whoever stored it knows that.
func backupStored(ctx context.Context, args []string, getenv func(string) string) error {
	if len(args) > 0 {
		return errors.New("usage: eve-mcp backup-stored")
	}
	o, err := dataOptions(getenv)
	if err != nil {
		return err
	}
	st, err := accounts.OpenShared(o.Dir, o.Key)
	if err != nil {
		return err
	}
	return errors.Join(st.SetLastBackup(ctx, time.Now()), st.Close())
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
	more := ""
	if len(r.Missing) > 0 {
		more = fmt.Sprintf("\nIt has no data of %s, whose file was damaged or gone when it was made. An older backup may have it. If you use this one, remove them on the People page and add them again.", security.Sanitize(strings.Join(r.Missing, ", ")))
	}
	if r.Removed > 0 {
		more += fmt.Sprintf("\n%d more were being removed when it was made; the restart finishes that.", r.Removed)
	}
	_, err = fmt.Fprintf(out, `The backup is good and lies ready, with %d users.%s
Nothing has changed yet. To start using it: docker restart -t 45 eve-mcp-app
Everybody is cut off then. Sign in as the admin, check the users, and choose Let everyone back in on the People page. MCP clients have to log in again.
`, r.Users, more)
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
