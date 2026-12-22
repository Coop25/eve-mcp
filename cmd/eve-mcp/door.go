package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/store"
)

// The local door is a second way into the panel for when Cloudflare is not
// usable (SEC-09). It is shut unless somebody on this machine runs
// "eve-mcp local-access"; nothing that happens on the network opens it.
const (
	doorSetting = "local_door_until" // RFC 3339
	doorFor     = 30 * time.Minute
	doorPoll    = time.Second
)

// localAccess is the command. It only leaves a note in the database, which the
// running server acts on.
func localAccess(args []string, getenv func(string) string, out io.Writer) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	off := len(args) == 1 && args[0] == "off"
	if len(args) > 0 && !off {
		return errors.New("usage: eve-mcp local-access [off]")
	}
	if cfg.LocalPanelURL == "" {
		return errors.New("LOCAL_PANEL_URL is not set, so there is no local door")
	}
	st, err := store.OpenShared(accounts.SharedPath(cfg.DataDir))
	if err != nil {
		return err
	}
	defer st.Close()
	if off {
		if err := st.SetSetting(context.Background(), doorSetting, ""); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "The local door is closing.")
		return err
	}
	until := time.Now().Add(doorFor)
	if err := st.SetSetting(context.Background(), doorSetting, until.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "The panel is open on the LAN at %s for %d minutes.\nClose it sooner with: eve-mcp local-access off\n", cfg.LocalPanelURL, doorFor/time.Minute)
	return err
}

// door opens and shuts the local door as doorSetting says.
type door struct {
	addr   string
	st     *store.Shared
	log    *slog.Logger
	panel  func() http.Handler // a new one each time, so no session outlives the door
	opened func()

	srv *http.Server // nil while shut
}

func (d *door) run(ctx context.Context, poll time.Duration) {
	defer d.shut()
	for {
		if d.wanted(ctx) {
			d.open(ctx)
		} else {
			d.shut()
		}
		if !sleep(ctx, poll) {
			return
		}
	}
}

func (d *door) wanted(ctx context.Context) bool {
	v, _, err := d.st.GetSetting(ctx, doorSetting)
	if err != nil {
		return false
	}
	until, err := time.Parse(time.RFC3339, v)
	left := time.Until(until)
	return err == nil && left > 0 && left <= doorFor
}

func (d *door) open(ctx context.Context) {
	if d.srv != nil {
		return
	}
	ln, err := net.Listen("tcp", d.addr)
	if err != nil {
		d.log.Error("local door not opened", "err", err)
		if err := d.st.SetSetting(ctx, doorSetting, ""); err != nil {
			d.log.Error("local door setting not cleared", "err", err)
		}
		return
	}
	d.srv = newHTTPServer(d.panel(), d.log)
	go func(s *http.Server) { _ = s.Serve(ln) }(d.srv)
	d.log.Warn("local door opened", "addr", d.addr)
	d.opened()
}

func (d *door) shut() {
	if d.srv == nil {
		return
	}
	_ = d.srv.Close()
	d.srv = nil
	d.log.Info("local door shut")
}
