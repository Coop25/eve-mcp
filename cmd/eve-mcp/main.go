// Command eve-mcp syncs EVE Online characters from ESI and serves them over
// MCP. The admin panel and the MCP endpoint are separate listeners.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/mcpserver"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/refdata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
	"github.com/Coop25/eve-mcp/internal/tokens"
	"github.com/Coop25/eve-mcp/internal/web"
)

const (
	daily           = 24 * time.Hour
	refRetry        = 10 * time.Minute
	usersPoll       = time.Second // how soon a cut-off from the command line stops a sync
	refTimeout      = 15 * time.Minute
	shutdownTimeout = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 {
		stop() // a command simply ends on Ctrl+C
		err := errors.New("usage: eve-mcp [local-access [off] | cut-off | backup | backup-stored | restore | scopes]")
		switch os.Args[1] {
		case "local-access":
			err = localAccess(os.Args[2:], os.Getenv, os.Stdout)
		case "cut-off":
			err = cutOff(os.Args[2:], os.Getenv, os.Stdout)
		case "backup":
			err = backup(context.Background(), os.Args[2:], os.Getenv, os.Stdout)
		case "backup-stored":
			err = backupStored(context.Background(), os.Args[2:], os.Getenv)
		case "scopes": // to tick at developers.eveonline.com
			err = perms.Print(os.Stdout)
		case "restore":
			err = restore(context.Background(), os.Args[2:], os.Getenv, os.Stdin, os.Stdout)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "eve-mcp:", err)
			if errors.As(err, new(leftOutError)) {
				os.Exit(3) // backup.sh knows it
			}
			os.Exit(1)
		}
		return
	}
	if err := run(ctx, os.Getenv, nil); err != nil {
		security.NewLogger(os.Stderr, slog.LevelInfo).Error("eve-mcp stopped", "err", err)
		os.Exit(1)
	}
}

// run serves until ctx ends. ready, when set, is told both listen addresses.
func run(ctx context.Context, getenv func(string) string, ready func(panelAddr, publicAddr string)) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	return serve(ctx, cfg, options{logTo: os.Stderr, ready: ready})
}

// options are what tests replace.
type options struct {
	logTo     io.Writer
	ready     func(panelAddr, publicAddr string)
	esiBase   string
	sso       sso.Options     // URLs only
	discord   discord.Options // URLs only
	cloudsURL string
	doorPoll  time.Duration
}

func serve(ctx context.Context, cfg config.Config, o options) error {
	log := security.NewLogger(o.logTo, slog.LevelInfo)
	logf := func(format string, args ...any) { log.Warn(fmt.Sprintf(format, args...)) }

	alerts := security.NewAlerter(cfg.AlertDiscordWebhook, nil, log)
	defer alerts.Wait()
	o.sso.ClientID, o.sso.ClientSecret, o.sso.CallbackURL = cfg.EVEClientID, cfg.EVEClientSecret, cfg.EVECallbackURL
	eve := sso.New(o.sso)
	users, err := accounts.Open(ctx, accounts.Options{Dir: cfg.DataDir, Key: cfg.SecretKey,
		AdminDiscordID: cfg.DiscordOwnerID, Revoke: eve.Revoke, Alert: alerts.Notify, Log: log})
	if err != nil {
		return err
	}
	defer users.Close()
	st := users.Shared()
	ref, err := accounts.OpenRef(cfg.DataDir)
	if err != nil {
		return err
	}
	defer ref.Close()
	fits, err := dogma.Open(ctx, filepath.Join(cfg.DataDir, "dogma"))
	if err != nil {
		return err
	}
	defer fits.Close()

	audit := security.NewAudit(st)
	bans := security.NewBans(st, alerts, time.Now)
	bans.Clouds = security.NewClouds(cmp.Or(o.cloudsURL, security.ChatGPTRanges), nil)
	if cfg.AlertDiscordWebhook == "" {
		log.Warn("ALERT_DISCORD_WEBHOOK is not set: nobody will hear about an intrusion")
	}
	var bg sync.WaitGroup // finished before the databases close
	defer bg.Wait()
	source := tokens.New(eve, time.Now)
	defer source.Close()
	source.OnRevoked = func(sp *accounts.Space, id int64) {
		bg.Go(func() {
			u, _, err := users.Get(context.WithoutCancel(ctx), sp.UserID())
			if err != nil {
				log.Error("read user", "err", err)
			}
			if !u.Admin { // the panel tells them; it is not the admin's business
				return
			}
			log.Warn("EVE revoked the grant of a character of the admin's")
			fields := map[string]string{"user": u.Name}
			if c, err := sp.Store.GetCharacter(context.WithoutCancel(ctx), id); err == nil {
				fields["character"] = c.Name
			}
			alerts.Send(ctx, "character_revoked", fields)
		})
	}
	eveAPI := esi.NewClient(o.esiBase, config.UserAgent(), nil)
	worker := syncer.New(users, eveAPI, source, time.Now, logf)
	prices := market.New(eveAPI, time.Now)
	worker.Prices, worker.Types = prices, ref

	space := intel.New(intel.Options{ThreatURL: cfg.ThreatServerURL, ThreatToken: cfg.ThreatServerToken, ScoutURL: cfg.EVEScoutURL,
		UserAgent: config.UserAgent()}, eveAPI, time.Now)

	limits := mcpserver.NewLimits()
	o.discord.ClientID, o.discord.ClientSecret = cfg.DiscordClientID, cfg.DiscordClientSecret
	panelDeps := web.Deps{
		Users: users, Discord: discord.New(o.discord), SSO: eve, Audit: audit, Bans: bans, Alerts: alerts, Log: log, Now: time.Now,
		Forget: source.Forget, SyncNow: worker.SyncNow, Call: worker.Call,
		Dashboards: mcpserver.NewDashboards(ref, worker, prices, limits, time.Now, log),
		Ref:        ref, Version: config.Version, AlertsOn: cfg.AlertDiscordWebhook != "",
		PanelHost: cfg.PanelHost, PublicURL: cfg.PanelOrigin(), PublicMCPURL: cfg.PublicMCPURL,
	}
	panel := web.NewServer(panelDeps)
	resource, err := oauth.NewResource(cfg.PublicMCPURL, cfg.PanelOrigin())
	if err != nil {
		return err
	}
	publicSec := mcpserver.Security{Users: users, Resource: resource, Bans: bans, Audit: audit, Log: log, Now: time.Now, Limits: limits}
	public := mcpserver.PublicMux(mcpserver.Handler(ref, worker, prices, fits, space, publicSec), publicSec)

	panelLn, err := net.Listen("tcp", cfg.PanelListenAddr)
	if err != nil {
		return fmt.Errorf("panel listener: %w", err)
	}
	publicLn, err := net.Listen("tcp", cfg.MCPListenAddr)
	if err != nil {
		_ = panelLn.Close()
		return fmt.Errorf("public MCP listener: %w", err)
	}

	// From here on everything stops when ctx ends or a server fails.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bg.Go(func() { loadRefData(ctx, cfg.RefDataURL, ref, log) })
	bg.Go(func() { loadDogma(ctx, cfg.DogmaDataURL, fits, log) })
	bg.Go(func() { users.Watch(ctx, usersPoll) })
	bg.Go(func() { _ = worker.Run(ctx) })
	bg.Go(func() { mcpserver.NewWatcher(ref, worker, prices, space, publicSec).Run(ctx) })
	bg.Go(func() { prune(ctx, users, audit, log) })
	bg.Go(func() { refreshClouds(ctx, bans.Clouds, log) })
	if cfg.LocalPanelURL != "" {
		local := panelDeps
		local.Local = true
		local.PanelHost, local.PublicURL = cfg.LocalPanelAddr(), cfg.LocalPanelURL
		d := &door{addr: cfg.LocalPanelAddr(), st: st, log: log, panel: func() http.Handler { return web.NewServer(local) }, opened: func() {
			if err := audit.Record(ctx, security.AuditEntry{At: time.Now(), Listener: security.ListenerLocal, Tool: "(local_door_opened)", Outcome: "ok"}); err != nil {
				log.Error("audit log write failed", "err", err)
			}
			bg.Go(func() { alerts.Send(ctx, "local_door_opened", nil) })
		}}
		bg.Go(func() { d.run(ctx, cmp.Or(o.doorPoll, doorPoll)) })
	}

	servers := []*http.Server{newHTTPServer(panel, log), newHTTPServer(public, log)}
	failed := make(chan error, len(servers))
	for i, ln := range []net.Listener{panelLn, publicLn} {
		warnIfNotLoopback(ln.Addr(), log)
		bg.Go(func() { failed <- servers[i].Serve(ln) })
	}
	logStart(ctx, users, ref, panelLn.Addr(), publicLn.Addr(), log)
	if o.ready != nil {
		o.ready(panelLn.Addr().String(), publicLn.Addr().String())
	}

	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	cancel()
	sctx, done := context.WithTimeout(context.Background(), shutdownTimeout)
	defer done()
	for _, s := range servers {
		if e := s.Shutdown(sctx); e != nil {
			err = errors.Join(err, e, s.Close())
		}
	}
	return err
}

func newHTTPServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func warnIfNotLoopback(a net.Addr, log *slog.Logger) {
	if ap, err := netip.ParseAddrPort(a.String()); err != nil || !ap.Addr().Unmap().IsLoopback() {
		log.Warn("listening beyond loopback; only cloudflared on this machine should reach the app", "addr", a.String())
	}
}

func logStart(ctx context.Context, users *accounts.Registry, ref *store.Ref, panel, public net.Addr, log *slog.Logger) {
	list, err := users.List(ctx)
	if err != nil {
		log.Error("list users", "err", err)
	}
	build, err := ref.RefBuild(ctx)
	if err != nil {
		log.Error("read reference data build", "err", err)
	}
	log.Info("listening", "version", config.Version, "commit", config.Commit, "built_at", config.BuiltAt, "panel", panel.String(), "public_mcp", public.String(),
		"users", len(list), "ref_build", build)
}

// loadRefData loads reference data now and then daily, sooner after a failure.
func loadRefData(ctx context.Context, url string, st *store.Ref, log *slog.Logger) {
	hc := &http.Client{Timeout: refTimeout}
	for {
		wait := daily
		loaded, err := refdata.Load(ctx, hc, url, config.UserAgent(), st)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("reference data not loaded", "err", err)
			wait = refRetry
		case loaded:
			log.Info("reference data loaded")
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// loadDogma keeps the ship data of the fitting engine up to date like
// loadRefData does the reference data.
func loadDogma(ctx context.Context, url string, fits *dogma.Engine, log *slog.Logger) {
	hc := &http.Client{Timeout: refTimeout}
	for {
		wait := daily
		loaded, err := fits.Update(ctx, hc, url, config.UserAgent())
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("ship data not loaded", "err", err)
			wait = refRetry
		case loaded:
			log.Info("ship data loaded", "build", fits.Build())
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// prune deletes what is too old, daily.
func prune(ctx context.Context, users *accounts.Registry, audit *security.Audit, log *slog.Logger) {
	for {
		if err := audit.Prune(ctx, security.AuditRetention); err != nil && ctx.Err() == nil {
			log.Error("prune audit log", "err", err)
		}
		if err := users.PruneConnections(ctx); err != nil && ctx.Err() == nil {
			log.Error("prune MCP logins", "err", err)
		}
		if !sleep(ctx, daily) {
			return
		}
	}
}

// refreshClouds keeps up with the addresses ChatGPT uses.
func refreshClouds(ctx context.Context, c *security.Clouds, log *slog.Logger) {
	for {
		wait := daily
		if err := c.Refresh(ctx); err != nil && ctx.Err() == nil {
			log.Warn("the list of ChatGPT's addresses was not read; the last one stays", "err", err)
			wait = refRetry
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// sleep waits for d; false means ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
