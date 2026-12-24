// Package accountstest sets up a server with an admin and two members, for
// tests.
package accountstest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite/vfs/xts"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Fixture is the server's users. A and B are members.
type Fixture struct {
	*accounts.Registry
	Admin, A, B accounts.User
	Options     accounts.Options

	t       *testing.T
	ahead   atomic.Int64
	mu      sync.Mutex
	revoked []string
	alerts  []string
}

// New makes a Fixture in a temporary directory.
func New(t *testing.T) *Fixture {
	t.Helper()
	f := &Fixture{t: t}
	f.Options = accounts.Options{Dir: t.TempDir(), AdminDiscordID: "1001", Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.Now().Add(time.Duration(f.ahead.Load())) },
		Revoke: func(_ context.Context, token string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.revoked = append(f.revoked, token)
			return nil
		},
		Alert: func(kind string, _ map[string]string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.alerts = append(f.alerts, kind)
		}}
	_, _ = rand.Read(f.Options.Key[:])
	f.Reopen()
	t.Cleanup(func() { f.Close() })
	ctx := context.Background()
	for _, u := range []accounts.NewUser{{Name: "Anna", DiscordID: "1002"}, {Name: "Bert", DiscordID: "1003"}} {
		if err := f.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	f.Admin, f.A, f.B = f.User("1001"), f.User("1002"), f.User("1003")
	return f
}

// Reopen opens the server again, as a restart does. Close it first.
func (f *Fixture) Reopen() {
	f.t.Helper()
	r, err := accounts.Open(context.Background(), f.Options)
	if err != nil {
		f.t.Fatal(err)
	}
	f.Registry = r
}

// User reads the user with that Discord ID.
func (f *Fixture) User(discordID string) accounts.User {
	f.t.Helper()
	u, ok, err := f.ByDiscord(context.Background(), discordID)
	if err != nil || !ok {
		f.t.Fatalf("user %s: %v %v", discordID, ok, err)
	}
	return u
}

// Of returns a user's space.
func (f *Fixture) Of(u accounts.User) *accounts.Space {
	f.t.Helper()
	sp, err := f.Space(context.Background(), u.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return sp
}

// Advance moves the registry's clock on.
func (f *Fixture) Advance(d time.Duration) { f.ahead.Add(int64(d)) }

// Login connects an MCP client for u as they are now.
func (f *Fixture) Login(u accounts.User) accounts.Tokens {
	f.t.Helper()
	tok, _, err := f.Connect(context.Background(), f.User(u.DiscordID), accounts.LocalClient)
	if err != nil {
		f.t.Fatal(err)
	}
	return tok
}

// Token is an MCP access token for u.
func (f *Fixture) Token(u accounts.User) string { f.t.Helper(); return f.Login(u).Access }

// Character gives u a character whose texts all contain its name and whose
// EVE refresh token is "refresh-" + name.
func (f *Fixture) Character(u accounts.User, id int64, name string) {
	f.t.Helper()
	ctx, sp := context.Background(), f.Of(u)
	enc, err := sp.Box.Seal([]byte("refresh-" + name))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, err := range []error{
		sp.AddCharacter(ctx, store.Character{ID: id, Name: name, TokenStatus: store.TokenOK, RefreshTokenEnc: enc, AddedAt: time.Unix(1000, 0)}),
		sp.Store.SetAccountLabel(ctx, id, name+" label"),
		sp.Store.SetAffiliation(ctx, id, id+1, id+2, name+" corp", name+" alliance"),
		sp.Store.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: "skills", LastError: name + " problem"}),
	} {
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

// DropAuditLog breaks the audit log, so that nothing can be recorded.
func (f *Fixture) DropAuditLog() error {
	vfs, closer, err := xts.Register("", secret.Derive(f.Options.Key, "file shared"))
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(f.Options.Dir, "eve-mcp.db"))+"?vfs="+vfs)
	if err != nil {
		return err
	}
	_, err = db.Exec("DROP TABLE audit_log")
	return errors.Join(err, db.Close(), closer.Close())
}

// Revoked lists the EVE refresh tokens that were revoked.
func (f *Fixture) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.revoked)
}

// Alerts lists the kinds of alert sent.
func (f *Fixture) Alerts() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.alerts) }
