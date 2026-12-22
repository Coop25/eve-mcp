package esi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// clockClient is a client on a clock that stands still.
func clockClient(f *fakeESI) (*Client, *time.Time) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c := NewClient(f.srv.URL, testUA, nil)
	c.Now = func() time.Time { return now }
	return c, &now
}

// paused is for how long a call would have to wait.
func paused(c *Client, r Request) time.Duration {
	_, err := c.Do(context.Background(), r)
	var p *PausedError
	if errors.As(err, &p) {
		return p.Until.Sub(c.Now())
	}
	return 0
}

var someNames = Request{Method: http.MethodPost, Path: "/universe/names", Body: []int64{1}}

func TestRateLimit_OnlyTheCallersGroupWaits(t *testing.T) {
	f := newFakeESI(t)
	c, now := clockClient(f)
	f.header = map[string]string{"Retry-After": "7", "X-Ratelimit-Group": "wallet"}
	call := func(char int64, path string) Request { return Request{Path: path, Character: char, Token: "t"} }
	_ = paused(c, call(1, "/characters/1/wallet")) // an answer with the group
	_ = paused(c, call(2, "/characters/2/wallet/journal"))
	f.status = 429
	_ = paused(c, call(1, "/characters/1/wallet"))
	f.status = 0
	n := f.count("/characters/1/wallet")
	if d := paused(c, call(1, "/characters/1/wallet")); d != 7*time.Second {
		t.Fatalf("waits %v, want 7s", d)
	}
	if d := paused(c, call(1, "/characters/1/wallet/journal?page=2")); d != 7*time.Second {
		t.Fatalf("the rest of the group waits %v", d)
	}
	if f.count("/characters/1/wallet") != n {
		t.Fatal("asked while paused")
	}
	if paused(c, call(2, "/characters/2/wallet")) != 0 || paused(c, call(1, "/characters/1/assets")) != 0 || c.Paused() {
		t.Fatal("others wait too")
	}
	*now = now.Add(8 * time.Second)
	if paused(c, call(1, "/characters/1/wallet")) != 0 {
		t.Fatal("still paused")
	}
}

func TestErrorLimitedPausesUntilReset(t *testing.T) {
	f := newFakeESI(t)
	f.status = 420
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "0", "X-ESI-Error-Limit-Reset": "20"}
	c, now := clockClient(f)
	_ = paused(c, someNames)
	if !c.Paused() || paused(c, Request{Path: "/other"}) != 20*time.Second {
		t.Fatal("not everything is paused after 420")
	}
	*now = now.Add(21 * time.Second)
	if c.Paused() {
		t.Fatal("paused past the reset")
	}
}

func TestErrorLimitNearlyReachedPauses(t *testing.T) {
	f := newFakeESI(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "5", "X-ESI-Error-Limit-Reset": "3"}
	c, _ := clockClient(f)
	_ = paused(c, someNames)
	if d := paused(c, someNames); d != 3*time.Second {
		t.Fatalf("waits %v, want 3s", d)
	}
}

func TestHealthyErrorLimitDoesNotPause(t *testing.T) {
	f := newFakeESI(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "50", "X-ESI-Error-Limit-Reset": "30"}
	c, _ := clockClient(f)
	_ = paused(c, someNames)
	if d := paused(c, someNames); d != 0 {
		t.Fatalf("waits %v", d)
	}
}

func TestTooManyRequestsWithoutHeadersPausesAMinute(t *testing.T) {
	f := newFakeESI(t)
	f.status = 429
	c, _ := clockClient(f)
	_ = paused(c, someNames)
	if d := paused(c, someNames); d != time.Minute {
		t.Fatalf("waits %v, want 1m", d)
	}
}

func TestNearlyEmptyBucketPauses(t *testing.T) {
	for _, tc := range []struct {
		limit, remain string
		want          time.Duration
	}{{"150/15m", "12", time.Minute}, {"150/15m", "100", 0}, {"15/15m", "9", 0}, {"15/15m", "4", time.Minute}} {
		f := newFakeESI(t)
		f.header = map[string]string{"X-Ratelimit-Limit": tc.limit, "X-Ratelimit-Remaining": tc.remain, "X-Ratelimit-Group": "names"}
		c, _ := clockClient(f)
		_ = paused(c, someNames)
		if d := paused(c, someNames); d != tc.want {
			t.Errorf("%s of %s left: waits %v, want %v", tc.remain, tc.limit, d, tc.want)
		}
	}
}

func TestRouteOf(t *testing.T) {
	for in, want := range map[string]string{
		"/characters/90000007/wallet/journal?page=2": "/characters/{}/wallet/journal",
		"/universe/names": "/universe/names",
	} {
		if got := routeOf(in); got != want {
			t.Errorf("routeOf(%q) = %q", in, got)
		}
	}
}

func TestStatsCountRequestsAndBudget(t *testing.T) {
	f := newFakeESI(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "97", "X-ESI-Error-Limit-Reset": "41"}
	c, now := clockClient(f)
	if s := c.Stats(); s.OK != 0 || s.BudgetKnown {
		t.Fatalf("fresh stats = %+v", s)
	}
	_, _ = c.Names(context.Background(), []int64{1})
	f.status = 404
	_, _ = c.Names(context.Background(), []int64{1})
	f.status = 502
	_, _ = c.Names(context.Background(), []int64{1})
	s := c.Stats()
	if s.OK != 1 || s.ClientErrors != 1 || s.ServerErrors != 1 || s.NoResponse != 0 {
		t.Fatalf("stats = %+v", s)
	}
	if !s.BudgetKnown || s.BudgetRemain != 97 || !s.BudgetResets.Equal(now.Add(41*time.Second)) || s.Paused {
		t.Fatalf("budget = %+v", s)
	}
	*now = now.Add(time.Minute)
	if s := c.Stats(); s.BudgetKnown {
		t.Fatalf("budget from a finished window still shown: %+v", s)
	}
}

func TestStatsCountNoResponse(t *testing.T) {
	c := NewClient("http://127.0.0.1:1", testUA, nil)
	_, _ = c.Names(context.Background(), []int64{1})
	if s := c.Stats(); s.NoResponse != 1 {
		t.Fatalf("stats = %+v", s)
	}
}
