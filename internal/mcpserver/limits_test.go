package mcpserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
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
