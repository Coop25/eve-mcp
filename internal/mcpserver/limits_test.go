package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

func TestLimits_CallsAtOnce(t *testing.T) {
	l := newLimits()
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	var leave []func()
	for range callsPerUser {
		f, ok := l.enter(ctx, "a")
		if !ok {
			t.Fatal("refused")
		}
		leave = append(leave, f)
	}
	if _, ok := l.enter(short, "a"); ok {
		t.Error("one too many")
	}
	if f, ok := l.enter(ctx, "b"); !ok {
		t.Error("another user has to wait")
	} else {
		f()
	}
	leave[0]()
	if _, ok := l.enter(ctx, "a"); !ok {
		t.Error("no turn after one ended")
	}
}

// The panel's dashboard waits for the same turns and is held to the same
// refusals as the tools.
func TestLimits_SharedWithTheDashboard(t *testing.T) {
	users := accountstest.New(t)
	sp, lim := users.Of(users.A), NewLimits()
	h := newHandler(nil, Security{Users: users.Registry, Bans: &security.Bans{}, Resource: oauth.Resource{Header: "x"}, Limits: lim})
	x := NewDashboards(nil, nil, &fakeMarket{}, lim, time.Now, nil)
	for range callsPerUser {
		if _, ok := h.limits.enter(ctx, sp.UserID()); !ok {
			t.Fatal("no turn")
		}
	}
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := x.Show(short, sp, DashboardQuery{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the dashboard did not wait: %v", err)
	}
	for range maxRefusals {
		h.limits.asked(sp.UserID(), time.Now(), &esi.StatusError{Status: 404})
	}
	if x.lim.mayAsk(sp.UserID(), time.Now()) == nil {
		t.Error("the dashboard may still ask")
	}
}

func TestLimits_Refusals(t *testing.T) {
	l := newLimits()
	for range maxRefusals {
		must(t, l.mayAsk("a", t0))
		l.asked("a", t0, &esi.StatusError{Status: 404})
	}
	l.asked("b", t0, nil)
	if l.mayAsk("a", t0) == nil || l.mayAsk("b", t0) != nil || l.mayAsk("a", t0.Add(refusalSpan)) != nil {
		t.Error("wrong user or time")
	}
}

func TestOption_TurnedOffDuringCall(t *testing.T) {
	e := newEndpoint(t)
	type none struct{}
	var during func()
	e.serve(&fakeESI{}, func(*accounts.Space) []tool {
		return []tool{newTool("where", "Test.", Public, func(context.Context, none) (map[string]string, error) {
			during()
			return map[string]string{"system": "Jita"}, nil
		}).needs(perms.Location)}
	})
	for _, c := range []struct {
		name string
		do   func()
		want int
	}{
		{"nothing", func() {}, http.StatusOK},
		{"turned off", func() { must(t, e.st.SetOptions(ctx, 1, nil, store.Synced{})) }, http.StatusConflict},
		{"removed", func() { must(t, e.st.DeleteCharacter(ctx, 1)) }, http.StatusConflict},
	} {
		must(t, e.st.SetOptions(ctx, 1, []string{perms.Location}, store.Synced{}))
		during = c.do
		if w := e.request(call("where", nil)); w.Code != c.want {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}
