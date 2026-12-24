package accounts_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/store"
)

// caller is the name behind an access token, or why there is none.
func caller(f *accountstest.Fixture, access string) string {
	u, _, err := f.Caller(ctx, access)
	switch {
	case errors.Is(err, accounts.ErrEnded):
		return "ended"
	case errors.Is(err, accounts.ErrForged):
		return "forged"
	case errors.Is(err, accounts.ErrStopped):
		return "stopped"
	case err != nil:
		return err.Error()
	}
	return u.Name
}

func want(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %s, want %s", what, got, want)
	}
}

func TestLogin_WhoseTokenItIs(t *testing.T) {
	f := accountstest.New(t)
	a, b := f.Login(f.A), f.Login(f.B)
	want(t, "Anna", caller(f, a.Access), "Anna")
	want(t, "Bert", caller(f, b.Access), "Bert")
	want(t, "a refresh token opens nothing", caller(f, a.Refresh), "forged")
	if _, err := f.Renew(ctx, a.Access, accounts.LocalClient); !errors.Is(err, accounts.ErrForged) {
		t.Errorf("renewed with an access token: %v", err)
	}
	if f.IsCode(a.Access) || !f.IsCode(f.NewCode()) {
		t.Error("codes and tokens are mixed up")
	}
	last := byte('A')
	if a.Access[len(a.Access)-1] == last {
		last = 'Q'
	}
	for name, tok := range map[string]string{"empty": "", "prefix": "eve-access.", "changed": a.Access[:len(a.Access)-1] + string(last),
		"cut": a.Access[:len(a.Access)-2], "made up": "eve-access." + strings.Repeat("A", 64), "relabelled": "eve-access." + strings.TrimPrefix(a.Refresh, "eve-refresh.")} {
		want(t, name, caller(f, tok), "forged")
	}
}

func TestLogin_Lifetimes(t *testing.T) {
	f := accountstest.New(t)
	tok := f.Login(f.A)
	f.Advance(8*time.Hour - time.Minute)
	want(t, "after 7:59", caller(f, tok.Access), "Anna")
	f.Advance(2 * time.Minute)
	want(t, "after 8:01", caller(f, tok.Access), "ended")
	f.Advance(29 * 24 * time.Hour)
	next, err := f.Renew(ctx, tok.Refresh, accounts.LocalClient)
	must(t, err)
	want(t, "renewed", caller(f, next.Access), "Anna")
	f.Advance(29 * 24 * time.Hour) // counted from the last use, not the login
	next, err = f.Renew(ctx, next.Refresh, accounts.LocalClient)
	must(t, err)
	f.Advance(31 * 24 * time.Hour)
	if _, err := f.Renew(ctx, next.Refresh, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("after 31 unused days: %v", err)
	}
	must(t, f.PruneConnections(ctx))
	if l, err := f.Of(f.A).Connections(ctx); err != nil || len(l) != 0 {
		t.Errorf("left: %v %v", l, err)
	}
	want(t, "pruned", caller(f, next.Access), "ended")
}

func TestRenew_TwoWindowsAtOnce(t *testing.T) {
	f := accountstest.New(t)
	tok := f.Login(f.A)
	var wg sync.WaitGroup
	got := make([]accounts.Tokens, 5)
	for i := range got {
		wg.Go(func() {
			var err error
			if got[i], err = f.Renew(ctx, tok.Refresh, accounts.LocalClient); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, g := range got {
		want(t, "renewed", caller(f, g.Access), "Anna")
		if _, err := f.Renew(ctx, g.Refresh, accounts.LocalClient); err != nil {
			t.Error(err)
		}
	}
	if l, _ := f.Of(f.A).Connections(ctx); len(l) != 1 {
		t.Errorf("%d connections", len(l))
	}
}

func TestRenew_CopiedToken(t *testing.T) {
	f := accountstest.New(t)
	tok, other := f.Login(f.A), f.Login(f.A)
	next, err := f.Renew(ctx, tok.Refresh, accounts.LocalClient)
	must(t, err)
	f.Advance(59 * time.Second)
	if _, err := f.Renew(ctx, tok.Refresh, accounts.LocalClient); err != nil {
		t.Errorf("within the grace: %v", err)
	}
	f.Advance(2 * time.Second)
	if _, err := f.Renew(ctx, tok.Refresh, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("used again late: %v", err)
	}
	want(t, "the connection", caller(f, next.Access), "ended")
	want(t, "their other connection", caller(f, other.Access), "Anna")
	if !slices.Contains(f.Alerts(), "mcp_login_copied") {
		t.Errorf("alerts %v", f.Alerts())
	}
}

func TestDisconnect(t *testing.T) {
	f := accountstest.New(t)
	a, a2, b, boss := f.Login(f.A), f.Login(f.A), f.Login(f.B), f.Login(f.Admin)
	_, aConn, err := f.Caller(ctx, a.Access)
	must(t, err)
	if err := f.Of(f.B).Disconnect(ctx, aConn); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ended somebody else's: %v", err)
	}
	want(t, "Anna", caller(f, a.Access), "Anna")
	if l, err := f.Of(f.B).Connections(ctx); err != nil || len(l) != 1 || l[0].ID == aConn {
		t.Errorf("Bert's list: %+v %v", l, err)
	}
	must(t, f.Of(f.A).Disconnect(ctx, aConn))
	want(t, "the one", caller(f, a.Access), "ended")
	want(t, "the other", caller(f, a2.Access), "Anna")
	if ok, err := f.Connected(ctx, f.A.ID, aConn); ok || err != nil {
		t.Errorf("still connected: %v %v", ok, err)
	}

	before := f.User(f.A.DiscordID)
	must(t, f.Disconnect(ctx, f.A.ID))
	want(t, "Anna, all", caller(f, a2.Access), "ended")
	want(t, "Bert", caller(f, b.Access), "Bert")
	if _, _, err := f.Connect(ctx, before, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("a login from before went through: %v", err)
	}
	want(t, "again", caller(f, f.Login(f.A).Access), "Anna")

	bert := f.User(f.B.DiscordID)
	must(t, f.DisconnectAll(ctx))
	want(t, "Bert after all", caller(f, b.Access), "ended")
	want(t, "the admin after all", caller(f, boss.Access), "ended")
	if _, _, err := f.Connect(ctx, bert, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("a login from before went through: %v", err)
	}
	if u := f.User(f.B.DiscordID); u.Epoch != bert.Epoch {
		t.Error("signed out of the panel as well")
	}
}

func TestPrune_KeepsWhoIsLoggedIn(t *testing.T) {
	f := accountstest.New(t)
	gone := f.Login(f.A)
	f.Advance(29 * 24 * time.Hour)
	kept := f.Login(f.B)
	f.Advance(2 * 24 * time.Hour) // A's login is over, of B's only the access token
	must(t, f.PruneConnections(ctx))
	if _, err := f.Renew(ctx, gone.Refresh, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("the expired login: %v", err)
	}
	next, err := f.Renew(ctx, kept.Refresh, accounts.LocalClient)
	must(t, err)
	want(t, "the one still good", caller(f, next.Access), "Bert")
}

func TestConnect_SuspendedUser(t *testing.T) {
	f := accountstest.New(t)
	must(t, f.Suspend(ctx, f.A.ID))
	u, _, err := f.Get(ctx, f.A.ID) // read after it, so nothing about them is outdated
	must(t, err)
	if _, _, err := f.Connect(ctx, u, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("a suspended user connected a client: %v", err)
	}
}

func TestLogin_StoppedUser(t *testing.T) {
	f := accountstest.New(t)
	a, boss := f.Login(f.A), f.Login(f.Admin)
	before := f.User(f.A.DiscordID)
	must(t, f.Suspend(ctx, f.A.ID))
	want(t, "suspended", caller(f, a.Access), "stopped")
	if _, err := f.Renew(ctx, a.Refresh, accounts.LocalClient); !errors.Is(err, accounts.ErrStopped) {
		t.Errorf("renewed while suspended: %v", err)
	}
	if _, _, err := f.Connect(ctx, before, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("logged in while suspended: %v", err)
	}
	must(t, f.Restore(ctx, f.A.ID))
	want(t, "restored", caller(f, a.Access), "Anna")
	must(t, f.CutOff(ctx, true))
	want(t, "cut off", caller(f, a.Access), "stopped")
	want(t, "the admin, cut off", caller(f, boss.Access), "stopped")
	must(t, f.CutOff(ctx, false))
	want(t, "let in", caller(f, a.Access), "Anna")
	must(t, f.Remove(ctx, f.A.ID))
	want(t, "removed", caller(f, a.Access), "ended")
}

func TestRename_KeepsLogins_OtherAdminEndsThem(t *testing.T) {
	f := accountstest.New(t)
	a := f.Login(f.A)
	must(t, f.Rename(ctx, f.A.ID, "Annie"))
	want(t, "renamed", caller(f, a.Access), "Annie")
	boss := f.Login(f.Admin)
	f.Close()
	f.Options.AdminDiscordID = "2001"
	f.Reopen()
	want(t, "another admin", caller(f, boss.Access), "ended")
}

// After a restore clients hold tokens the database has never seen.
func TestLogin_FromAfterTheBackup(t *testing.T) {
	f := accountstest.New(t)
	a := f.Login(f.A)
	u, id, err := f.Caller(ctx, a.Access)
	must(t, err)
	must(t, f.EndConnection(ctx, u.ID, id)) // the row is gone, as if it had never been
	f.Close()
	f.Reopen()
	want(t, "unknown to the database", caller(f, a.Access), "ended")
	f.Close()
	f.Options.Dir = t.TempDir()
	f.Options.Key[0]++
	f.Reopen()
	want(t, "another server's", caller(f, a.Access), "forged")
}

func TestTouchMCP(t *testing.T) {
	f := accountstest.New(t)
	_, id, err := f.Caller(ctx, f.Token(f.A))
	must(t, err)
	at := time.Now().Truncate(time.Millisecond).UTC()
	touch := func(client string, at time.Time) store.Connection {
		must(t, f.Shared().TouchMCP(ctx, f.A.ID, id, client, at))
		l, err := f.Of(f.A).Connections(ctx)
		must(t, err)
		return l[0]
	}
	if c := touch("Codex", at); c.Client != "Codex" || !c.LastUsed.Equal(at) {
		t.Errorf("%+v", c)
	}
	if c := touch("Codex", at.Add(30*time.Second)); !c.LastUsed.Equal(at) {
		t.Errorf("written again within a minute: %+v", c)
	}
	if c := touch("Codex", at.Add(time.Minute)); !c.LastUsed.Equal(at.Add(time.Minute)) {
		t.Errorf("%+v", c)
	}
	if u := f.User(f.A.DiscordID); !u.LastMCP.Equal(at.Add(time.Minute)) {
		t.Errorf("user: %v", u.LastMCP)
	}
}

func TestRevoke(t *testing.T) {
	f := accountstest.New(t)
	for _, pick := range []func(accounts.Tokens) string{func(t accounts.Tokens) string { return t.Access }, func(t accounts.Tokens) string { return t.Refresh }} {
		a, b := f.Login(f.A), f.Login(f.A)
		must(t, f.Revoke(ctx, pick(a), accounts.LocalClient))
		must(t, f.Revoke(ctx, pick(a), accounts.LocalClient)) // twice is fine
		want(t, "revoked", caller(f, a.Access), "ended")
		want(t, "the other", caller(f, b.Access), "Anna")
	}
	if err := f.Revoke(ctx, "junk", accounts.LocalClient); !errors.Is(err, accounts.ErrForged) {
		t.Error(err)
	}
}
