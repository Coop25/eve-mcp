package security

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type webhook struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	status int
}

func newWebhook(t *testing.T) *webhook {
	h := &webhook{status: 204}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.bodies = append(h.bodies, string(b))
		w.WriteHeader(h.status)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *webhook) got() []string { h.mu.Lock(); defer h.mu.Unlock(); return h.bodies }

var (
	fakeJWT = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJl"
	fakeHex = strings.Repeat("a1", 32)
)

func TestAlerts_NoSecrets(t *testing.T) {
	h := newWebhook(t)
	a := NewAlerter(h.URL, nil, NewLogger(io.Discard, 0))
	a.Send(ctx, "token_rotated", map[string]string{"note": "got " + fakeJWT, "other": fakeHex, "refresh_token": "opaque-value", "character": "@everyone Zed"})
	if len(h.got()) != 1 {
		t.Fatalf("%d posts", len(h.got()))
	}
	body := h.got()[0]
	for _, s := range []string{fakeJWT, fakeHex, "opaque-value"} {
		if strings.Contains(body, s) {
			t.Errorf("alert contains %q", s)
		}
	}
	var p struct {
		Content         string `json:"content"`
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Content, "token_rotated") || !strings.Contains(p.Content, "Zed") {
		t.Errorf("content %q", p.Content)
	}
	if p.AllowedMentions.Parse == nil || len(p.AllowedMentions.Parse) != 0 {
		t.Error("a character name could ping everyone")
	}
}

func TestAlerts_FailureIsLoggedWithoutTheURL(t *testing.T) {
	var log bytes.Buffer
	h := newWebhook(t)
	h.status = 500
	NewAlerter(h.URL+"/api/webhooks/1/hook-credential", nil, NewLogger(&log, 0)).Send(ctx, "x", nil)
	h.Close()
	NewAlerter(h.URL+"/api/webhooks/1/hook-credential", nil, NewLogger(&log, 0)).Send(ctx, "x", nil)
	if n := strings.Count(log.String(), "\n"); n != 2 {
		t.Errorf("%d log lines: %s", n, log.String())
	}
	if strings.Contains(log.String(), "hook-credential") {
		t.Errorf("webhook URL logged: %s", log.String())
	}
}

func TestAlerts_SlowWebhookIsAbandoned(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	a := NewAlerter(srv.URL, nil, NewLogger(io.Discard, 0))
	a.timeout = 50 * time.Millisecond
	start := time.Now()
	a.Send(ctx, "x", nil)
	if time.Since(start) > 3*time.Second {
		t.Error("Send waited for the webhook")
	}
}

func TestAlerts_DisabledIsNoop(t *testing.T) {
	NewAlerter("", nil, NewLogger(io.Discard, 0)).Send(ctx, "x", nil)
	(*Alerter)(nil).Send(ctx, "x", nil)
}

func TestAlerts_NotifyIsThrottledPerKind(t *testing.T) {
	h := newWebhook(t)
	a := NewAlerter(h.URL, nil, NewLogger(io.Discard, 0))
	now := t0
	a.now = func() time.Time { return now }
	for range 3 {
		a.Notify("wrong_bearer", map[string]string{"source_ip": "203.0.113.9"})
	}
	a.Notify("ip_banned", nil)
	a.Wait()
	if len(h.got()) != 2 {
		t.Fatalf("alerts %v", h.got())
	}
	now = now.Add(notifyEvery)
	a.Notify("wrong_bearer", nil)
	a.Wait()
	if got := h.got(); len(got) != 3 || !strings.Contains(got[2], "left_out: 2") {
		t.Errorf("alerts %v", got)
	}
	(*Alerter)(nil).Notify("x", nil)
	(*Alerter)(nil).Wait()
}
