package accounts_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/store"
)

var ctx = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func userFile(f *accountstest.Fixture, u accounts.User) string {
	return filepath.Join(f.Options.Dir, "users", u.ID+".db")
}

func names(t *testing.T, sp *accounts.Space) []string {
	t.Helper()
	l, err := sp.Store.ListCharacters(ctx)
	must(t, err)
	out := []string{}
	for _, c := range l {
		out = append(out, c.Name)
	}
	return out
}

func TestOpen_AdminSettingsChange(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.Admin, 1, "Boss")
	if !f.Admin.Admin || len(f.Admin.ID) != 32 {
		t.Fatalf("%+v", f.Admin)
	}
	f.Close()
	f.Options.AdminDiscordID, f.Options.AdminClientID = "2001", "admin2.access"
	f.Reopen()
	u := f.User("2001")
	if u.ID != f.Admin.ID || !u.Admin || u.ClientID != "admin2.access" || !slices.Equal(names(t, f.Of(u)), []string{"Boss"}) {
		t.Errorf("%+v", u)
	}
	if _, ok, _ := f.ByDiscord(ctx, "1001"); ok {
		t.Error("the old Discord account still counts")
	}
	if l, err := f.List(ctx); err != nil || len(l) != 3 {
		t.Errorf("%d users, %v", len(l), err)
	}
}

func TestOpen_AdminClashesWithMember(t *testing.T) {
	f := accountstest.New(t)
	f.Close()
	for want, change := range map[string]func(*accounts.Options){
		"DISCORD_OWNER_ID":    func(o *accounts.Options) { o.AdminDiscordID = f.A.DiscordID },
		"CF_ACCESS_CLIENT_ID": func(o *accounts.Options) { o.AdminClientID = f.A.ClientID },
	} {
		o := f.Options
		change(&o)
		r, err := accounts.Open(ctx, o)
		if err == nil {
			r.Close()
			t.Fatal("started")
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	f.Reopen()
}

func TestAdd_Input(t *testing.T) {
	f := accountstest.New(t)
	ok := accounts.NewUser{Name: "Carl", DiscordID: "1004", ClientID: "c.access"}
	for name, change := range map[string]func(*accounts.NewUser){
		"no name":           func(u *accounts.NewUser) { u.Name = "  " },
		"long name":         func(u *accounts.NewUser) { u.Name = strings.Repeat("x", 51) },
		"Discord name":      func(u *accounts.NewUser) { u.DiscordID = "carl#1" },
		"Discord ID 0":      func(u *accounts.NewUser) { u.DiscordID = "0" },
		"no client ID":      func(u *accounts.NewUser) { u.ClientID = "" },
		"client ID spaces":  func(u *accounts.NewUser) { u.ClientID = "a b" },
		"Discord ID in use": func(u *accounts.NewUser) { u.DiscordID = f.A.DiscordID },
		"client ID in use":  func(u *accounts.NewUser) { u.ClientID = f.Admin.ClientID },
		"name in use":       func(u *accounts.NewUser) { u.Name = "ANNA" },
	} {
		u := ok
		change(&u)
		var in accounts.InputError
		if err := f.Add(ctx, u); !errors.As(err, &in) {
			t.Errorf("add, %s: %v", name, err)
		}
		if err := f.Edit(ctx, f.B.ID, u); !errors.As(err, &in) {
			t.Errorf("edit, %s: %v", name, err)
		}
	}
	if u := f.User("1003"); u.Name != f.B.Name || u.Epoch != 0 {
		t.Errorf("a refused edit changed %+v", u)
	}
	if files, _ := filepath.Glob(filepath.Join(f.Options.Dir, "users", "*.db")); len(files) != 3 {
		t.Errorf("a refused user left a file: %v", files)
	}
	must(t, f.Add(ctx, accounts.NewUser{Name: " Carl ", DiscordID: " 1004 ", ClientID: " c.access "}))
	if u := f.User("1004"); u.Name != "Carl" || u.ClientID != "c.access" || u.Admin {
		t.Errorf("%+v", u)
	}
	for _, err := range []error{f.Edit(ctx, f.Admin.ID, ok), f.Suspend(ctx, f.Admin.ID), f.Remove(ctx, f.Admin.ID)} {
		if !errors.Is(err, accounts.ErrAdmin) {
			t.Errorf("done to the admin: %v", err)
		}
	}
}

func TestAddCharacter_Claimed(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	b := f.Of(f.B)
	err := b.AddCharacter(ctx, store.Character{ID: 7, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}})
	if !errors.Is(err, store.ErrClaimed) || len(names(t, b)) != 0 {
		t.Fatalf("%v, %v", err, names(t, b))
	}
	if err := b.RemoveCharacter(ctx, 7); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("removed somebody else's: %v", err)
	}
	must(t, f.Of(f.A).RemoveCharacter(ctx, 7))
	f.Character(f.B, 7, "Zed")
}

func TestAddCharacter_Again(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	sp := f.Of(f.A)
	must(t, sp.AddCharacter(ctx, store.Character{ID: 7, Name: "Zed II", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{9}}))
	c, err := sp.Store.GetCharacter(ctx, 7)
	if err != nil || c.Name != "Zed II" || c.AccountLabel != "Zed label" || c.CorporationName != "Zed corp" {
		t.Errorf("%+v %v", c, err)
	}
}

func TestAddCharacter_FailedWriteFreesClaim(t *testing.T) {
	f := accountstest.New(t)
	a := f.Of(f.A)
	must(t, f.Suspend(ctx, f.A.ID))
	if err := a.AddCharacter(ctx, store.Character{ID: 7, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); !errors.Is(err, store.ErrStopped) {
		t.Fatal(err)
	}
	f.Character(f.B, 7, "Zed")
}

func TestToken(t *testing.T) {
	f := accountstest.New(t)
	if accounts.TokenMatches(f.A, "") {
		t.Error("no token matches the empty one")
	}
	first, second := f.Token(f.A), f.Token(f.A)
	u := f.User(f.A.DiscordID)
	if accounts.TokenMatches(u, first) || !accounts.TokenMatches(u, second) || accounts.TokenMatches(u, second+"x") || accounts.TokenMatches(f.User(f.B.DiscordID), second) {
		t.Error("wrong token accepted or the right one refused")
	}
	if len(second) != 64 || bytes.Contains(u.TokenHash, []byte(second)) {
		t.Errorf("token %q, stored %q", second, u.TokenHash)
	}
}

func active(t *testing.T, f *accountstest.Fixture) (ids []string) {
	t.Helper()
	l, err := f.Active(ctx)
	must(t, err)
	for _, sp := range l {
		ids = append(ids, sp.UserID())
	}
	return ids
}

func TestSuspend_StopsAndRestoreRevives(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	sp := f.Of(f.A)
	bound, cancel := sp.Bind(ctx)
	defer cancel()
	c, err := sp.Store.GetCharacter(ctx, 7)
	must(t, err)
	must(t, f.Suspend(ctx, f.A.ID))

	if <-bound.Done(); bound.Err() == nil {
		t.Error("still running")
	}
	if late, cancel := sp.Bind(ctx); late.Err() == nil {
		cancel()
		t.Error("work can start while suspended")
	}
	if err := sp.Store.SetAccountLabel(ctx, 7, "x"); !errors.Is(err, store.ErrStopped) {
		t.Errorf("written while suspended: %v", err)
	}
	if ok, err := sp.Store.ReplaceRefreshToken(ctx, 7, c.RefreshTokenEnc, []byte{3}); !ok || err != nil {
		t.Errorf("refresh token lost: %v %v", ok, err)
	}
	if slices.Contains(active(t, f), f.A.ID) {
		t.Error("still syncing")
	}
	if u := f.User(f.A.DiscordID); !u.Suspended || u.Epoch != 1 {
		t.Errorf("%+v", u)
	}

	must(t, f.Restore(ctx, f.A.ID))
	if !slices.Contains(active(t, f), f.A.ID) {
		t.Error("not syncing after restore")
	}
	again, cancel := sp.Bind(ctx)
	defer cancel()
	if again.Err() != nil {
		t.Error("work cannot start after restore")
	}
	must(t, sp.Store.SetAccountLabel(ctx, 7, "x"))
}

func TestRemove_DeletesEverything(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	f.Character(f.A, 8, "Yan")
	f.Character(f.B, 9, "Kim")
	bound, cancel := f.Of(f.A).Bind(ctx)
	defer cancel()
	must(t, f.Remove(ctx, f.A.ID))
	if <-bound.Done(); bound.Err() == nil {
		t.Error("still running")
	}
	got := f.Revoked()
	slices.Sort(got)
	if !slices.Equal(got, []string{"refresh-Yan", "refresh-Zed"}) {
		t.Errorf("revoked %v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(f.Options.Dir, "users", f.A.ID+"*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if _, ok, err := f.ByClient(ctx, f.A.ClientID); ok || err != nil {
		t.Errorf("still a user: %v %v", ok, err)
	}
	if _, err := f.Space(ctx, f.A.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("space: %v", err)
	}
	if err := f.Remove(ctx, f.A.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("twice: %v", err)
	}
	f.Character(f.B, 7, "Zed") // free again
	if got := names(t, f.Of(f.B)); !slices.Equal(got, []string{"Kim", "Zed"}) {
		t.Errorf("the other member has %v", got)
	}
}

func TestRemove_FinishedAtStart(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	must(t, f.Shared().SetRemoving(ctx, f.A.ID)) // and then the power went
	if _, ok, err := f.ByDiscord(ctx, f.A.DiscordID); ok || err != nil {
		t.Errorf("signed in during removal: %v %v", ok, err)
	}
	f.Close()
	f.Reopen()
	if _, err := os.Stat(userFile(f, f.A)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file: %v", err)
	}
	if got := f.Revoked(); !slices.Equal(got, []string{"refresh-Zed"}) {
		t.Errorf("revoked %v", got)
	}
	f.Character(f.B, 7, "Zed")
}

func TestCutOff_FromAnotherProcess(t *testing.T) {
	f := accountstest.New(t)
	bound, cancel := f.Of(f.A).Bind(ctx)
	defer cancel()
	other, err := store.OpenShared(filepath.Join(f.Options.Dir, "eve-mcp.db"))
	must(t, err)
	defer other.Close()
	must(t, other.SetCutOff(ctx, true))

	for _, c := range []struct {
		u          accounts.User
		panel, mcp bool
	}{{f.Admin, true, false}, {f.A, false, false}} {
		if ok, err := f.MayUsePanel(ctx, c.u); ok != c.panel || err != nil {
			t.Errorf("%s, panel: %v %v", c.u.Name, ok, err)
		}
		if ok, err := f.MayUseMCP(ctx, c.u); ok != c.mcp || err != nil {
			t.Errorf("%s, MCP: %v %v", c.u.Name, ok, err)
		}
	}
	if got := active(t, f); !slices.Equal(got, []string{f.Admin.ID}) {
		t.Errorf("active %v", got)
	}
	if <-bound.Done(); bound.Err() == nil {
		t.Error("still running")
	}
	must(t, f.Suspend(ctx, f.B.ID))
	must(t, f.CutOff(ctx, false))
	if got := active(t, f); len(got) != 2 || slices.Contains(got, f.B.ID) {
		t.Errorf("after letting in: %v", got)
	}
	if ok, _ := f.MayUseMCP(ctx, f.User(f.B.DiscordID)); ok {
		t.Error("letting everybody in lifted a suspension")
	}
}

func TestOpen_Reconciles(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	f.Character(f.B, 8, "Kim")
	f.Character(f.B, 9, "Lou")
	_, err := f.Shared().Claim(ctx, 70, f.A.ID) // no such character in the file
	must(t, err)
	must(t, f.Shared().Release(ctx, 9, f.B.ID)) // the claim is missing
	must(t, f.Shared().Release(ctx, 8, f.B.ID)) // somebody else has it
	_, err = f.Shared().Claim(ctx, 8, f.Admin.ID)
	must(t, err)
	f.Close()
	orphan := filepath.Join(f.Options.Dir, "users", strings.Repeat("e", 32)+".db")
	must(t, os.WriteFile(orphan, []byte("x"), 0o600))
	must(t, os.Remove(userFile(f, f.A)))
	f.Reopen()

	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("the unknown file was touched: %v", err)
	}
	if _, err := f.Space(ctx, f.A.ID); err == nil {
		t.Error("a user without a file got a space")
	}
	if _, err := os.Stat(userFile(f, f.A)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an empty file took the lost one's place: %v", err)
	}
	if got := active(t, f); !slices.Equal(got, []string{f.Admin.ID, f.B.ID}) {
		t.Errorf("active %v", got)
	}
	// The admin holds claim 8 without the character, so it is dropped before B
	// is opened, and B gets it back.
	if got := names(t, f.Of(f.B)); !slices.Contains(got, "Lou") {
		t.Errorf("characters %v", got)
	}
	for _, want := range []string{"user_file_unknown", "user_file_unusable"} {
		if !slices.Contains(f.Alerts(), want) {
			t.Errorf("no alert %s in %v", want, f.Alerts())
		}
	}
	must(t, f.Suspend(ctx, f.A.ID)) // the admin can still act on them
	must(t, f.Remove(ctx, f.A.ID))
}

func TestOpen_CharacterClaimedByAnother(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.B, 8, "Kim")
	must(t, f.Shared().Release(ctx, 8, f.B.ID))
	f.Character(f.A, 8, "Kim") // both files have it now, A the claim
	f.Close()
	f.Reopen()
	if got := names(t, f.Of(f.B)); len(got) != 0 {
		t.Errorf("served %v", got)
	}
	if got := names(t, f.Of(f.A)); !slices.Equal(got, []string{"Kim"}) {
		t.Errorf("the owner has %v", got)
	}
	if !slices.Contains(f.Alerts(), "character_claim_conflict") {
		t.Errorf("alerts %v", f.Alerts())
	}
}

func TestSpace_SwappedFiles(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	f.Close()
	a, b := userFile(f, f.A), userFile(f, f.B)
	must(t, os.Rename(a, a+".tmp"))
	must(t, os.Rename(b, a))
	must(t, os.Rename(a+".tmp", b))
	f.Reopen()
	for _, u := range []accounts.User{f.A, f.B} {
		if _, err := f.Space(ctx, u.ID); err == nil {
			t.Errorf("%s got somebody else's file", u.Name)
		}
	}
}

func TestSpace_ConcurrentOpen(t *testing.T) {
	f := accountstest.New(t)
	f.Close()
	f.Reopen()
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[*accounts.Space]bool{}
	for range 20 {
		wg.Go(func() {
			sp, err := f.Space(ctx, f.A.ID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			seen[sp] = true
		})
	}
	wg.Wait()
	if len(seen) != 1 {
		t.Errorf("%d spaces for one user", len(seen))
	}
}

// The command line changes the database only; Watch is what acts on it.
func TestWatch(t *testing.T) {
	f := accountstest.New(t)
	bound, cancel := f.Of(f.A).Bind(ctx)
	defer cancel()
	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f.Watch(wctx, time.Millisecond) }()
	must(t, f.Shared().SetCutOff(ctx, true))
	select {
	case <-bound.Done():
	case <-time.After(5 * time.Second):
		t.Error("still running")
	}
	stop()
	<-done
}

// A character removed and added again at the same moment keeps its owner.
func TestAddCharacter_WhileRemoving(t *testing.T) {
	f := accountstest.New(t)
	sp := f.Of(f.A)
	for range 50 {
		f.Character(f.A, 7, "Zed")
		var wg sync.WaitGroup
		wg.Go(func() { _ = sp.RemoveCharacter(ctx, 7) })
		wg.Go(func() {
			_ = sp.AddCharacter(ctx, store.Character{ID: 7, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}})
		})
		wg.Wait()
		claims, err := f.Shared().Claims(ctx, f.A.ID)
		must(t, err)
		if len(claims) != len(names(t, sp)) {
			t.Fatalf("%d characters, %d claims", len(names(t, sp)), len(claims))
		}
	}
}

func TestRemove_ForgetsWhatTheyAsked(t *testing.T) {
	f := accountstest.New(t)
	record := func() {
		for _, u := range []accounts.User{f.A, f.B} {
			must(t, f.Shared().AddAudit(ctx, store.AuditEntry{At: time.Now(), UserID: u.ID, Tool: "can_fly", Outcome: "ok", Args: "asked by " + u.Name}))
		}
	}
	record()
	must(t, f.Remove(ctx, f.A.ID))
	record() // a call that was still running
	rows, err := f.Shared().RecentAudit(ctx, 10)
	must(t, err)
	if len(rows) != 4 {
		t.Fatalf("%d rows", len(rows))
	}
	for _, r := range rows {
		if want := map[string]string{f.A.ID: "", f.B.ID: "asked by Bert"}[r.UserID]; r.Args != want {
			t.Errorf("args %q, want %q", r.Args, want)
		}
	}
}

func TestAdd_RefusesASecretAsClientID(t *testing.T) {
	f := accountstest.New(t)
	for name, n := range map[string]accounts.NewUser{
		"client secret": {Name: "Cleo", DiscordID: "1004", ClientID: strings.Repeat("ab", 32)},
		"leading zero":  {Name: "Dora", DiscordID: "01005", ClientID: "d.access"},
		"plus sign":     {Name: "Emil", DiscordID: "+1006", ClientID: "e.access"},
	} {
		var in accounts.InputError
		if err := f.Add(ctx, n); !errors.As(err, &in) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
