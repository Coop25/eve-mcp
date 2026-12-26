package intel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
)

const token = "test-token-value"

// system is a full entry; edit changes it.
func system(id int64, edit func(map[string]any)) map[string]any {
	n := func() map[string]any { return map[string]any{"ships": 0, "pods": 0} }
	m := map[string]any{"system_id": id, "known": true, "kills": map[string]any{"last_1h": n(), "last_24h": n(), "last_7d": n()},
		"categories": map[string]any{"hunter": 0, "pve_victim": 0, "fleet": 0, "gank": 0, "structure": 0, "other": 0, "unclassified": 0},
		"gang_sizes": map[string]any{"solo": 0, "small": 0, "medium": 0, "large": 0}, "last_kill_at": nil, "kills_by_hour": make([]int, 24),
		"top_attacker_ships": []any{}, "recent_kills": []any{}}
	if edit != nil {
		edit(m)
	}
	return m
}

func answer(complete, live bool, systems ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"generated_at": t0, "window_hours": 168, "coverage": map[string]any{"complete": complete, "live": live, "caught_up_at": t0}, "systems": systems, "new_field": 1})
	return string(b)
}

type clock struct{ at atomic.Int64 }

func (c *clock) now() time.Time          { return t0.Add(time.Duration(c.at.Load())) }
func (c *clock) advance(d time.Duration) { c.at.Add(int64(d)) }

func threats(t *testing.T, h http.HandlerFunc) (*Client, *clock) {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	k := &clock{}
	c := New(Options{ThreatURL: srv.URL, ThreatToken: token, UserAgent: "test"}, nil, k.now)
	c.threat.pace = 0
	return c, k
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); fmt.Fprint(w, body) }
}

func TestThreats_States(t *testing.T) {
	kill := func(m map[string]any) { m["last_kill_at"] = t0 }
	strange := func(m map[string]any) { m["known"] = false }
	for name, tc := range map[string]struct {
		body string
		want State
	}{
		"quiet":         {answer(true, true, system(1, nil)), Quiet},
		"active":        {answer(true, true, system(1, kill)), Active},
		"incomplete":    {answer(false, true, system(1, nil)), Unknown},
		"not live":      {answer(true, false, system(1, nil)), Unknown},
		"at least":      {answer(false, false, system(1, kill)), AtLeast},
		"not known":     {answer(true, true, system(1, strange)), Unknown},
		"field missing": {answer(true, true, system(1, func(m map[string]any) { delete(m, "last_kill_at") })), Unknown},
		"deep missing":  {answer(true, true, system(1, func(m map[string]any) { delete(m["categories"].(map[string]any), "gank") })), Unknown},
		"null number":   {answer(true, true, system(1, func(m map[string]any) { m["gang_sizes"].(map[string]any)["solo"] = nil })), Unknown},
		"few hours":     {answer(true, true, system(1, func(m map[string]any) { m["kills_by_hour"] = []int{1} })), Unknown},
		"other system":  {answer(true, true, system(2, nil)), Unknown},
		"twice":         {answer(true, true, system(1, kill), system(1, nil)), Unknown},
		"none":          {answer(true, true), Unknown},
		"html":          {"<html>", Unknown},
	} {
		c, _ := threats(t, says(200, tc.body))
		got, err := c.Threats(ctx, []int64{1})
		if s := got[1].State(); s != tc.want {
			t.Errorf("%s: %s %v", name, s, err)
		}
	}
}

func TestThreats_CacheAndBatches(t *testing.T) {
	var asked []int
	var fail atomic.Bool
	c, k := threats(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != "POST" {
			t.Errorf("%s %v", r.Method, r.Header)
		}
		var in struct {
			Systems []int64 `json:"systems"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if asked = append(asked, len(in.Systems)); fail.Load() {
			w.WriteHeader(500)
			return
		}
		var l []map[string]any
		for _, id := range in.Systems {
			l = append(l, system(id, nil))
		}
		fmt.Fprint(w, answer(true, true, l...))
	})
	ids := []int64{0, -4, 1 << 40}
	for i := range int64(250) {
		ids = append(ids, i+1, i+1)
	}
	if got, err := c.Threats(ctx, ids); err != nil || len(got) != 250 || fmt.Sprint(asked) != "[200 50]" {
		t.Fatalf("%d %v, asked %v", len(got), err, asked)
	}
	k.advance(50 * time.Second)
	if _, err := c.Threats(ctx, []int64{1}); err != nil || len(asked) != 2 {
		t.Errorf("asked again: %v %v", asked, err)
	}
	// A refresh that fails leaves nothing that looks quiet.
	fail.Store(true)
	k.advance(20 * time.Second)
	if got, err := c.Threats(ctx, []int64{1}); err == nil || got[1].State() != Unknown || len(got) != 0 {
		t.Errorf("after a failure: %v %v", got, err)
	}
	// Nothing is sent while it waits.
	n := len(asked)
	if _, err := c.Threats(ctx, []int64{1}); err == nil || len(asked) != n {
		t.Errorf("sent while paused: %v %v", asked, err)
	}
	h := c.Health()[0]
	if h.Failures != 1 || h.Requests != 3 || h.CacheHits != 1 || h.Problem != "status 500" || h.PausedUntil.IsZero() || h.LastOK.IsZero() {
		t.Errorf("health %+v", h)
	}
	fail.Store(false)
	k.advance(31 * time.Second)
	if got, err := c.Threats(ctx, []int64{1}); err != nil || got[1].State() != Quiet {
		t.Errorf("does not recover: %v %v", got, err)
	}
}

func TestThreats_Refused(t *testing.T) {
	for status, pause := range map[int]time.Duration{401: personWait, 403: personWait, 404: personWait, 302: personWait, 500: 30 * time.Second} {
		n := 0
		c, k := threats(t, func(w http.ResponseWriter, _ *http.Request) {
			n++
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
			fmt.Fprint(w, "Bearer "+token)
		})
		_, err := c.Threats(ctx, []int64{1})
		if err == nil || strings.Contains(err.Error(), token) || n != 1 {
			t.Errorf("%d: %v, sent %d", status, err, n)
		}
		k.advance(pause - time.Second)
		_, _ = c.Threats(ctx, []int64{1})
		if n != 1 {
			t.Errorf("%d: asked again too soon", status)
		}
		k.advance(2 * time.Second)
		if _, _ = c.Threats(ctx, []int64{1}); n != 2 {
			t.Errorf("%d: not asked again", status)
		}
	}
	if _, err := New(Options{}, nil, time.Now).Threats(ctx, []int64{1}); !errors.Is(err, ErrOff) {
		t.Errorf("off: %v", err)
	}
}

func TestHoles(t *testing.T) {
	k := &clock{}
	status, n := 200, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.WriteHeader(status)
		row := func(kind, name string, left time.Duration) string {
			return fmt.Sprintf(`{"signature_type":%q,"created_at":%q,"updated_at":%q,"completed":true,"wh_type":"U210","max_ship_size":"large","expires_at":%q,"out_system_id":31000005,"out_system_name":"Thera","out_signature":"A","in_system_id":30000711,"in_system_name":%q,"in_system_class":"ns","in_region_name":"R","in_signature":"B"}`,
				kind, t0.Format(time.RFC3339), t0.Format(time.RFC3339), t0.Add(left).Format(time.RFC3339), name)
		}
		fmt.Fprintf(w, "[%s,%s,%s]", row("wormhole", "Open", time.Hour), row("wormhole", "Closing", 6*time.Minute), row("data", "Site", time.Hour))
	}))
	defer srv.Close()
	c := New(Options{ScoutURL: srv.URL}, nil, k.now)
	names := func() (out string) {
		h, err := c.Holes(ctx)
		for _, x := range h.List {
			out += x.System + " "
		}
		if err != nil {
			out += "failed"
		}
		return out
	}
	if got := names(); got != "Open Closing " {
		t.Errorf("%q", got)
	}
	k.advance(4 * time.Minute)
	if names(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	// Old data serves for a while, without what has closed since.
	status = 503
	k.advance(4 * time.Minute)
	if got := names(); got != "Open " || n != 2 {
		t.Errorf("%q, asked %d times", got, n)
	}
	k.advance(25 * time.Minute)
	if got := names(); got != "failed" {
		t.Errorf("too old: %q", got)
	}
}

func TestKillsAndJumps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Expires", t0.Add(time.Hour).Format(http.TimeFormat))
		w.Header().Set("Last-Modified", t0.Add(-time.Minute).Format(http.TimeFormat))
		if r.URL.Path == "/universe/system_kills" {
			fmt.Fprint(w, `[{"system_id":5,"ship_kills":3,"pod_kills":1,"npc_kills":90}]`)
			return
		}
		fmt.Fprint(w, `[{"system_id":5,"ship_jumps":70}]`)
	}))
	defer srv.Close()
	k := &clock{}
	c := New(Options{}, esi.NewClient(srv.URL, "test", nil), k.now)
	kills, err := c.Kills(ctx)
	if err != nil || kills.Systems[5] != (SystemKills{3, 1, 90}) || !kills.Modified.Equal(t0.Add(-time.Minute)) {
		t.Errorf("%+v %v", kills, err)
	}
	if j, err := c.Jumps(ctx); err != nil || j.Systems[5] != 70 {
		t.Errorf("%+v %v", j, err)
	}
	_, _ = c.Kills(ctx)
	if h := c.Health()[1]; h.Requests != 2 || h.CacheHits != 1 || h.Failures != 0 || !h.Configured {
		t.Errorf("%+v", h)
	}
}

// When EVE stops answering, its last count serves for a while and says so.
func TestKills_Old(t *testing.T) {
	down := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Expires", t0.Add(time.Hour).Format(http.TimeFormat))
		w.Header().Set("Last-Modified", t0.Format(http.TimeFormat))
		fmt.Fprint(w, `[{"system_id":5,"ship_kills":3}]`)
	}))
	defer srv.Close()
	k := &clock{}
	c := New(Options{}, esi.NewClient(srv.URL, "test", nil), k.now)
	if got, err := c.Kills(ctx); err != nil || got.Old {
		t.Errorf("new: %+v %v", got, err)
	}
	down = true
	k.advance(61 * time.Minute)
	for range 2 { // asked, then held
		if got, err := c.Kills(ctx); err != nil || !got.Old || got.Systems[5].Ships != 3 || !got.Modified.Equal(t0) {
			t.Errorf("old: %+v %v", got, err)
		}
	}
}

// An answer that has expired on arrival is no empty one without an error.
func TestShared_ExpiredOnArrival(t *testing.T) {
	var s shared[int]
	k, asked := &clock{}, 0
	get := func() (int, error) {
		return s.get(ctx, k.now, 0, func(context.Context) (int, time.Time, error) { asked++; return 7, t0.Add(-time.Hour), nil })
	}
	for range 2 {
		if v, err := get(); v != 7 || err != nil || asked != 1 {
			t.Errorf("%d %v, asked %d times", v, err, asked)
		}
	}
	k.advance(retryAfter)
	if v, err := get(); v != 7 || err != nil || asked != 2 {
		t.Errorf("later: %d %v, asked %d times", v, err, asked)
	}
}

// A name without dots may still stand for a public address.
func TestPlainHTTP_PrivateOnly(t *testing.T) {
	for address, ok := range map[string]bool{"127.0.0.1:80": true, "[::1]:80": true, "10.1.2.3:80": true, "[::ffff:192.168.1.2]:80": true, "[fd00::1]:80": true,
		"8.8.8.8:80": false, "[::ffff:8.8.8.8]:80": false, "169.254.169.254:80": false, "[2001:db8::1]:80": false, "x": false} {
		if err := privateOnly("tcp", address, nil); (err == nil) != ok {
			t.Errorf("%s: %v", address, err)
		}
	}
	plain, tls := httpClient("http://threats:8080", time.Second).Transport.(*http.Transport), httpClient("https://example.com", time.Second).Transport.(*http.Transport)
	if plain.Proxy != nil || tls.Proxy == nil {
		t.Error("a proxy gets the token in the clear, or none is used with TLS")
	}
	if _, err := httpClient("http://192.0.2.1", time.Second).Get("http://192.0.2.1/"); err == nil || !strings.Contains(err.Error(), "not a private address") {
		t.Error(err)
	}
}
