package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/testjwt"
)

func env(t *testing.T) map[string]string {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	t.Cleanup(down.Close)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return map[string]string{
		"EVE_CLIENT_ID": "cid", "EVE_CLIENT_SECRET": "client-s3cret-seed", "EVE_CALLBACK_URL": "https://eve.test/callback",
		"EVE_MCP_SECRET_KEY": hex.EncodeToString(key), "ALLOWED_IPS": "127.0.0.1", "PANEL_HOST": "eve.test",
		"PANEL_LISTEN_ADDR": "127.0.0.1:0", "MCP_LISTEN_ADDR": "127.0.0.1:0",
		"CF_ACCESS_TEAM_DOMAIN": "team.invalid", "CF_ACCESS_AUD": "aud", "CF_ACCESS_CLIENT_ID": "abc.access",
		"PUBLIC_MCP_URL": "https://eve-mcp.test/mcp", "DATA_DIR": t.TempDir(), "REFDATA_URL": down.URL,
	}
}

// fromUS are the headers Cloudflare adds to a request from the US.
func fromUS(ip string) []string { return []string{"Cf-Connecting-Ip", ip, "Cf-Ipcountry", "US"} }

// do sends one request to addr under another Host name.
func do(t *testing.T, method, addr, path, host, body string, headers ...string) (*http.Response, string) {
	t.Helper()
	r, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Host = host
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestRun_TwoListeners(t *testing.T) {
	e := env(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan [2]string, 1), make(chan error, 1)
	go func() {
		done <- run(ctx, func(k string) string { return e[k] }, func(panel, public string) { addrs <- [2]string{panel, public} })
	}()
	var a [2]string
	select {
	case a = <-addrs:
	case err := <-done:
		t.Fatal(err)
	}
	panel, public := a[0], a[1]
	if panel == public {
		t.Fatal("one listener")
	}
	if r, body := do(t, "GET", panel, "/", "eve.test", ""); r.StatusCode != 200 || !strings.Contains(body, "Add character") {
		t.Errorf("panel /: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", panel, "/", "eve-mcp.test", ""); r.StatusCode != 421 {
		t.Errorf("panel under another host: %d", r.StatusCode)
	}
	for _, p := range []string{"/", "/connect", "/callback", "/audit"} {
		if r, body := do(t, "GET", public, p, "eve.test", "", fromUS("203.0.113.9")...); r.StatusCode != 404 || body != "" {
			t.Errorf("public %s: %d %q", p, r.StatusCode, body)
		}
	}
	if r, _ := do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", fromUS("203.0.113.9")...); r.StatusCode != 403 {
		t.Errorf("public /mcp without an Access JWT: %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", panel, "/mcp", "eve.test", "{}"); r.StatusCode != 401 {
		t.Errorf("panel /mcp without a bearer: %d", r.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no shutdown")
	}
}

func TestRun_BadConfig(t *testing.T) {
	err := run(context.Background(), func(string) string { return "" }, nil)
	if err == nil || !strings.Contains(err.Error(), "EVE_CLIENT_ID") {
		t.Errorf("err = %v", err)
	}
}

func TestRun_AddressInUse(t *testing.T) {
	busy := httptest.NewServer(http.NotFoundHandler())
	defer busy.Close()
	e := env(t)
	e["MCP_LISTEN_ADDR"] = busy.Listener.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx, func(k string) string { return e[k] }, nil); err == nil {
		t.Error("started without its public listener")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// Drives sign-in, token refresh, sync and MCP calls, all with failures mixed
// in, and checks that no credential reaches the log (SEC-40).
func TestLog_Redaction(t *testing.T) {
	e := env(t)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusInternalServerError) }))
	defer hook.Close()
	e["ALERT_DISCORD_WEBHOOK"] = hook.URL + "/api/webhooks/1/webhook-credential-seed"
	cfg, err := config.Load(func(k string) string { return e[k] })
	if err != nil {
		t.Fatal(err)
	}
	iss := testjwt.New(t, "k")
	access := iss.Token(map[string]any{"iss": "login.eveonline.com", "aud": []string{"cid", "EVE Online"}, "sub": "CHARACTER:EVE:7",
		"name": "Zed", "scp": sso.Scopes, "exp": time.Now().Add(time.Hour).Unix()})
	var refreshes int
	var mu sync.Mutex
	ssoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		if r.PostForm.Get("grant_type") == "refresh_token" {
			if refreshes++; refreshes > 1 { // later refreshes: revoked, echoing the token
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"` + r.PostForm.Get("refresh_token") + `"}`))
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": "refresh-token-seed", "expires_in": 1})
	}))
	defer ssoSrv.Close()
	esiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad token `+r.Header.Get("Authorization")+`"}`, http.StatusBadGateway)
	}))
	defer esiSrv.Close()

	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan [2]string, 1), make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, options{
			logTo: logs, esiBase: esiSrv.URL, ready: func(a, b string) { addrs <- [2]string{a, b} },
			sso: sso.Options{TokenURL: ssoSrv.URL, RevokeURL: ssoSrv.URL, JWKSURL: iss.Srv.URL},
		})
	}()
	var a [2]string
	select {
	case a = <-addrs:
	case err := <-done:
		t.Fatal(err)
	}
	panel, public := a[0], a[1]

	add, _ := do(t, "POST", panel, "/characters/add", "eve.test", "", "Origin", "https://eve.test")
	loc, _ := url.Parse(add.Header.Get("Location"))
	state := loc.Query().Get("state")
	cookie := add.Cookies()[0]
	cb, body := do(t, "GET", panel, "/callback?code=auth-code-seed&state="+state, "eve.test", "", "Cookie", cookie.Name+"="+cookie.Value)
	if cb.StatusCode != 303 {
		t.Fatalf("callback: %d %s", cb.StatusCode, body)
	}
	// Tokens expire at once, so the background sync refreshes, fails at ESI,
	// refreshes again and finds the character revoked.
	st, err := store.Open(filepath.Join(cfg.DataDir, "eve-mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	deadline := time.Now().Add(15 * time.Second)
	for {
		c, err := st.GetCharacter(ctx, 7)
		if err == nil && c.TokenStatus == store.TokenRevoked && strings.Contains(logs.String(), "alert not delivered") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("character never revoked (%+v, %v)\n%s", c.TokenStatus, err, logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	bearer, _, _ := st.GetSetting(ctx, "mcp_token")
	mcpHeaders := []string{"Content-Type", "application/json", "Accept", "application/json, text/event-stream", "Authorization", "Bearer " + bearer}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_characters","arguments":{}}}`
	if r, body := do(t, "POST", panel, "/mcp", "eve.test", list, mcpHeaders...); r.StatusCode != 200 || !strings.Contains(body, "Zed") {
		t.Errorf("panel MCP call: %d %s", r.StatusCode, body)
	}
	do(t, "POST", public, "/mcp", "eve-mcp.test", list, append(append(mcpHeaders, "Cf-Access-Jwt-Assertion", access), fromUS("203.0.113.9")...)...)
	do(t, "GET", panel, "/callback?code=auth-code-seed&state=wrong", "eve.test", "", "Cookie", cookie.Name+"="+cookie.Value)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{
		"access token": access, "refresh token": "refresh-token-seed", "code": "auth-code-seed", "state": state, "bearer": bearer,
		"client secret": e["EVE_CLIENT_SECRET"], "secret key": e["EVE_MCP_SECRET_KEY"], "webhook": "webhook-credential-seed", "authorization scheme": "Bearer ey",
	} {
		if strings.Contains(logs.String(), s) {
			t.Errorf("%s in the log", name)
		}
	}
	for _, want := range []string{"listening", "character signed in", "revoked"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q, so the test drove less than it says:\n%s", want, logs)
		}
	}
}

// Lockout alert (SEC-14) and audit retention (SEC-16) as wired up by serve.
func TestServe_LockoutAlertAndPrune(t *testing.T) {
	e := env(t)
	alerts := &syncBuffer{}
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(alerts, r.Body) }))
	defer hook.Close()
	e["ALERT_DISCORD_WEBHOOK"] = hook.URL
	st, err := store.Open(filepath.Join(e["DATA_DIR"], "eve-mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for tool, age := range map[string]time.Duration{"old": 91, "recent": 89} {
		if err := st.AddAudit(ctx, store.AuditEntry{At: time.Now().Add(-age * 24 * time.Hour), Tool: tool, Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	addrs, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- run(ctx, func(k string) string { return e[k] }, func(_, public string) { addrs <- public })
	}()
	var public string
	select {
	case public = <-addrs:
	case err := <-done:
		t.Fatal(err)
	}
	for i := range 5 {
		do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", fromUS(fmt.Sprintf("198.51.100.%d", i))...)
	}
	do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", "Cf-Connecting-Ip", "198.51.100.9", "Cf-Ipcountry", "NL")
	if r, _ := do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", fromUS("203.0.113.9")...); r.StatusCode != 503 {
		t.Errorf("sixth call: %d", r.StatusCode)
	}
	pruned := func() bool {
		rows, err := st.RecentAudit(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		tools := ""
		for _, r := range rows {
			tools += r.Tool + " "
		}
		return strings.Contains(tools, "recent") && !strings.Contains(tools, "old")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(alerts.String(), "lockout_started") || !strings.Contains(alerts.String(), "ip_banned") || !pruned() {
		if time.Now().After(deadline) {
			t.Fatalf("alerts %q, pruned %v", alerts, pruned())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The panel behind a Unix socket: X-Forwarded-For decides, a stale socket
// file is replaced, a stranger is reported.
func TestRun_PanelOnUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "eve") // t.TempDir is too long a path for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "p.sock")
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()

	alerts := &syncBuffer{}
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(alerts, r.Body) }))
	defer hook.Close()
	e := env(t)
	e["ALERT_DISCORD_WEBHOOK"], e["PANEL_LISTEN_ADDR"], e["ALLOWED_IPS"] = hook.URL, "unix:"+path, "192.168.1.20"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- run(ctx, func(k string) string { return e[k] }, func(string, string) { close(ready) })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	defer hc.CloseIdleConnections()
	for xff, want := range map[string]int{"192.168.1.20": 200, "192.168.1.66": 403, "": 403} {
		r, _ := http.NewRequest("GET", "http://eve.test/", nil)
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		resp, err := hc.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("client %q: %d, want %d", xff, resp.StatusCode, want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(alerts.String(), "panel_denied") {
		t.Errorf("alerts %q", alerts)
	}
}

func TestListen_KeepsAnOrdinaryFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := listenPanel("unix:" + path); err == nil {
		_ = ln.Close()
		t.Error("listened over a file")
	}
	if b, _ := os.ReadFile(path); string(b) != "x" {
		t.Error("file replaced")
	}
}
