package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/store"
)

// cutOff is the command behind "Cut off everyone" for when the panel is out of
// reach, and after restoring a backup. The running server acts on it at once,
// one that is not running when it starts.
func cutOff(args []string, getenv func(string) string, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("usage: eve-mcp cut-off")
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	st, err := store.OpenShared(accounts.SharedPath(cfg.DataDir))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.SetCutOff(context.Background(), true); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Everybody is cut off: members from the panel, everybody from MCP.\nTo undo it, sign in to the panel as the admin and choose Let everyone back in on the Admin page.")
	return err
}
