package tokens

import (
	"context"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/sso"
)

// EVE may have retired the old refresh token when it answers, so a shutdown
// waits for the new one to be stored.
func TestSource_CloseWaitsForRefreshes(t *testing.T) {
	f := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	f.r.fn = func(context.Context, string) (sso.Tokens, error) {
		close(started)
		<-release
		return sso.Tokens{AccessToken: "at", RefreshToken: "new-rt", ExpiresAt: f.now.Add(time.Hour)}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _, _ = f.src.AccessToken(ctx, f.sp, 7) }()
	<-started
	cancel()
	closed := make(chan struct{})
	go func() { f.src.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("closed during a refresh")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-closed
	if rt, _ := f.stored(t); rt != "new-rt" {
		t.Errorf("stored %q", rt)
	}
	f.src.Forget(f.sp.UserID(), 7)
	f.r.fn = func(context.Context, string) (sso.Tokens, error) {
		t.Error("refreshed after Close")
		return sso.Tokens{}, nil
	}
	if _, err := f.src.AccessToken(context.Background(), f.sp, 7); err == nil {
		t.Error("no error after Close")
	}
}
