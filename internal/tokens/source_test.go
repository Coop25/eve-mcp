package tokens

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
)

type fakeRefresher struct {
	mu    sync.Mutex
	calls int
	got   []string
	fn    func(ctx context.Context, rt string) (sso.Tokens, error)
}

func (f *fakeRefresher) Refresh(ctx context.Context, rt string) (sso.Tokens, error) {
	f.mu.Lock()
	f.calls++
	f.got = append(f.got, rt)
	f.mu.Unlock()
	return f.fn(ctx, rt)
}

type fixture struct {
	*accountstest.Fixture
	sp  *accounts.Space
	r   *fakeRefresher
	src *Source
	now time.Time
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{Fixture: accountstest.New(t), now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	f.sp = f.Of(f.A)
	f.r = &fakeRefresher{fn: func(context.Context, string) (sso.Tokens, error) {
		return sso.Tokens{AccessToken: "at", RefreshToken: "new-rt", ExpiresAt: f.now.Add(20 * time.Minute)}, nil
	}}
	f.src = New(f.r, func() time.Time { return f.now })
	f.signIn(t, "old-rt")
	return f
}

func (f *fixture) signIn(t *testing.T, rt string) {
	t.Helper()
	enc, err := f.sp.Box.Seal([]byte(rt))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.sp.AddCharacter(context.Background(), store.Character{ID: 7, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: enc}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) stored(t *testing.T) (refreshToken, status string) {
	t.Helper()
	c, err := f.sp.Store.GetCharacter(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := f.sp.Box.Open(c.RefreshTokenEnc)
	if err != nil {
		t.Fatal(err)
	}
	return string(rt), c.TokenStatus
}

func TestSource_CachesUntilExpiry(t *testing.T) {
	f := setup(t)
	get := func() {
		t.Helper()
		if tok, err := f.src.AccessToken(context.Background(), f.sp, 7); err != nil || tok != "at" {
			t.Fatalf("%q %v", tok, err)
		}
	}
	get()
	f.now = f.now.Add(18 * time.Minute)
	get()
	if f.r.calls != 1 {
		t.Fatalf("%d refreshes, want 1", f.r.calls)
	}
	f.now = f.now.Add(61 * time.Second) // inside the last minute
	get()
	if f.r.calls != 2 {
		t.Fatalf("%d refreshes, want 2", f.r.calls)
	}
	f.src.Forget(f.A.ID, 7)
	get()
	if f.r.calls != 3 {
		t.Fatal("Forget kept the cached token")
	}
}

func TestSource_PersistsRotatedRefreshToken(t *testing.T) {
	f := setup(t)
	if _, err := f.src.AccessToken(context.Background(), f.sp, 7); err != nil {
		t.Fatal(err)
	}
	if f.r.got[0] != "old-rt" {
		t.Errorf("refreshed with %q", f.r.got[0])
	}
	if rt, _ := f.stored(t); rt != "new-rt" {
		t.Errorf("stored %q", rt)
	}
}

func TestSource_ConcurrentCallersRefreshOnce(t *testing.T) {
	f := setup(t)
	inner := f.r.fn
	f.r.fn = func(ctx context.Context, rt string) (sso.Tokens, error) {
		time.Sleep(50 * time.Millisecond)
		return inner(ctx, rt)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if tok, err := f.src.AccessToken(context.Background(), f.sp, 7); err != nil || tok != "at" {
				t.Errorf("%q %v", tok, err)
			}
		})
	}
	wg.Wait()
	if f.r.calls != 1 {
		t.Fatalf("%d refreshes, want 1", f.r.calls)
	}
}

func TestSource_InvalidGrantMarksRevoked(t *testing.T) {
	f := setup(t)
	f.r.fn = func(context.Context, string) (sso.Tokens, error) { return sso.Tokens{}, sso.ErrInvalidGrant }
	var revoked []int64
	f.src.OnRevoked = func(sp *accounts.Space, id int64) { revoked = append(revoked, id) }
	for range 2 {
		if _, err := f.src.AccessToken(context.Background(), f.sp, 7); !errors.Is(err, ErrRevoked) {
			t.Fatalf("err = %v", err)
		}
	}
	if _, status := f.stored(t); status != store.TokenRevoked {
		t.Errorf("status %q", status)
	}
	if f.r.calls != 1 || len(revoked) != 1 || revoked[0] != 7 {
		t.Errorf("refreshes %d, OnRevoked %v", f.r.calls, revoked)
	}
}

func TestSource_OtherErrorsKeepStatus(t *testing.T) {
	f := setup(t)
	f.r.fn = func(context.Context, string) (sso.Tokens, error) { return sso.Tokens{}, errors.New("HTTP 503") }
	if _, err := f.src.AccessToken(context.Background(), f.sp, 7); err == nil || errors.Is(err, ErrRevoked) {
		t.Fatalf("err = %v", err)
	}
	if rt, status := f.stored(t); status != store.TokenOK || rt != "old-rt" {
		t.Errorf("%q %q", rt, status)
	}
}

// A re-authorization while a refresh is in flight must win over its result.
func TestSource_ReauthDuringRefreshKeepsNewGrant(t *testing.T) {
	for _, result := range []error{nil, sso.ErrInvalidGrant} {
		f := setup(t)
		f.r.fn = func(_ context.Context, rt string) (sso.Tokens, error) {
			if rt == "old-rt" {
				f.signIn(t, "reauth-rt")
				f.src.Forget(f.A.ID, 7)
				return sso.Tokens{AccessToken: "stale", RefreshToken: "stale-rt", ExpiresAt: f.now.Add(time.Hour)}, result
			}
			return sso.Tokens{AccessToken: "fresh", RefreshToken: "fresh-rt", ExpiresAt: f.now.Add(time.Hour)}, nil
		}
		tok, err := f.src.AccessToken(context.Background(), f.sp, 7)
		if err != nil || tok != "fresh" {
			t.Errorf("token %q, %v", tok, err)
		}
		if rt, status := f.stored(t); rt != "fresh-rt" || status != store.TokenOK {
			t.Errorf("stored %q %q", rt, status)
		}
	}
}

// EVE rotates the refresh token when it answers, so a caller giving up must
// not stop the new one from being stored.
func TestSource_CallerCancelStillPersists(t *testing.T) {
	f := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	f.r.fn = func(ctx context.Context, _ string) (sso.Tokens, error) {
		close(started)
		<-release
		if ctx.Err() != nil {
			return sso.Tokens{}, ctx.Err()
		}
		return sso.Tokens{AccessToken: "at", RefreshToken: "new-rt", ExpiresAt: f.now.Add(time.Hour)}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { _, err := f.src.AccessToken(ctx, f.sp, 7); done <- err }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if rt, _ := f.stored(t); rt == "new-rt" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("rotated refresh token was lost")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// duringRefresh starts a refresh, runs act before EVE answers, and returns
// once the refresh is over.
func (f *fixture) duringRefresh(t *testing.T, act func() error) {
	t.Helper()
	inner := f.r.fn
	f.r.fn = func(ctx context.Context, rt string) (sso.Tokens, error) {
		if err := act(); err != nil {
			t.Error(err)
		}
		return inner(ctx, rt)
	}
	_, _ = f.src.AccessToken(context.Background(), f.sp, 7)
	f.r.fn = inner
}

func TestSource_RefreshSurvivesSuspend(t *testing.T) {
	f := setup(t)
	f.duringRefresh(t, func() error { return f.Suspend(context.Background(), f.A.ID) })
	if rt, _ := f.stored(t); rt != "new-rt" {
		t.Errorf("stored %q: the character needs a new sign-in after a restore", rt)
	}
	f.src.Forget(f.A.ID, 7)
	stopped, cancel := f.sp.Bind(context.Background())
	defer cancel()
	if _, err := f.src.AccessToken(stopped, f.sp, 7); err == nil || f.r.calls != 1 {
		t.Errorf("a stopped user's token was refreshed: %v", err)
	}
}

func TestSource_NothingAfterRemove(t *testing.T) {
	f := setup(t)
	st := f.sp.Store
	f.duringRefresh(t, func() error { return f.Remove(context.Background(), f.A.ID) })
	if _, err := st.GetCharacter(context.Background(), 7); err == nil {
		t.Error("the removed user's file is still in use")
	}
}

// Even with one character in two files, one user's token is not handed to
// the other.
func TestSource_CacheIsPerUser(t *testing.T) {
	f := setup(t)
	if _, err := f.src.AccessToken(context.Background(), f.sp, 7); err != nil {
		t.Fatal(err)
	}
	if tok, err := f.src.AccessToken(context.Background(), f.Of(f.B), 7); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("%q %v", tok, err)
	}
}
