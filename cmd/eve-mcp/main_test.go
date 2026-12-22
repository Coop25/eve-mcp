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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/discord"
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
		"EVE_MCP_SECRET_KEY": hex.EncodeToString(key), "PANEL_HOST": "eve.test",
		"PANEL_LISTEN_ADDR": "127.0.0.1:0", "MCP_LISTEN_ADDR": "127.0.0.1:0",
		"CF_ACCESS_TEAM_DOMAIN": "team.invalid", "CF_ACCESS_AUD": "aud", "CF_ACCESS_CLIENT_ID": "abc.access",
		"CF_ACCESS_PANEL_AUD": "panel-aud", "PANEL_EMAIL": "me@example.com",
		"DISCORD_CLIENT_ID": "1", "DISCORD_CLIENT_SECRET": "discord-s3cret-seed", "DISCORD_OWNER_ID": "80351110224678912",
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

type toIssuer string

func (u toIssuer) RoundTrip(r *http.Request) (*http.Response, error) {
	t, _ := url.Parse(string(u))
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.Scheme, t.Host
	return http.DefaultTransport.RoundTrip(r)
}

// cloudflare plays the edge: it signs what Access would.
type cloudflare struct{ *testjwt.Issuer }

func (c cloudflare) client() *http.Client { return &http.Client{Transport: toIssuer(c.Srv.URL)} }

// owner and desktop are the headers of requests Access let through.
func (c cloudflare) owner() []string {
	return append(fromUS("203.0.113.9"), "Cf-Access-Jwt-Assertion", c.Token(map[string]any{"iss": "https://team.invalid", "aud": []string{"panel-aud"},
		"email": "me@example.com", "exp": time.Now().Add(time.Minute).Unix()}))
}
func (c cloudflare) desktop() []string {
	return append(fromUS("203.0.113.9"), "Cf-Access-Jwt-Assertion", c.Token(map[string]any{"iss": "https://team.invalid", "aud": []string{"aud"},
		"common_name": "abc.access", "exp": time.Now().Add(time.Minute).Unix()}))
}

// fakeDiscord signs everybody in as the owner.
func fakeDiscord(t *testing.T) discord.Options {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"discord-token-seed"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"80351110224678912"}`))
	}))
	t.Cleanup(srv.Close)
	return discord.Options{TokenURL: srv.URL + "/token", UserURL: srv.URL + "/me"}
}

// signIn goes through the Discord login and returns the session cookie.
func signIn(t *testing.T, addr, host, origin string, headers ...string) string {
	t.Helper()
	w, _ := do(t, "POST", addr, "/login", host, "", append(slices.Clone(headers), "Origin", origin)...)
	loc, _ := url.Parse(w.Header.Get("Location"))
	if len(w.Cookies()) == 0 {
		t.Fatalf("login: %d", w.StatusCode)
	}
	c := w.Cookies()[0]
	w, body := do(t, "GET", addr, "/login/callback?code=discord-code-seed&state="+url.QueryEscape(loc.Query().Get("state")), host, "", append(slices.Clone(headers), "Cookie", c.Name+"="+c.Value)...)
	for _, c := range w.Cookies() {
		if strings.Contains(c.Name, "session") {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("no session: %d %s", w.StatusCode, body)
	return ""
}

func TestServe_TwoListeners(t *testing.T) {
	e := env(t)
	cfg, err := config.Load(func(k string) string { return e[k] })
	if err != nil {
		t.Fatal(err)
	}
	cf := cloudflare{testjwt.New(t, "k")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan [2]string, 1), make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, options{logTo: io.Discard, access: cf.client(), discord: fakeDiscord(t), ready: func(panel, public string) { addrs <- [2]string{panel, public} }})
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
	session := signIn(t, panel, "eve.test", "https://eve.test", cf.owner()...)
	if r, body := do(t, "GET", panel, "/", "eve.test", "", append(cf.owner(), "Cookie", session)...); r.StatusCode != 200 || !strings.Contains(body, "Add character") {
		t.Errorf("panel /: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", panel, "/", "eve-mcp.test", "", cf.owner()...); r.StatusCode != 421 {
		t.Errorf("panel under another host: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", panel, "/", "eve.test", "", append(cf.desktop(), "Cookie", session)...); r.StatusCode != 403 {
		t.Errorf("Discord session without the Access login: %d", r.StatusCode)
	}
	// Neither credential opens the other door.
	if r, _ := do(t, "GET", panel, "/", "eve.test", "", cf.desktop()...); r.StatusCode != 403 {
		t.Errorf("panel with the MCP service token: %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", cf.owner()...); r.StatusCode != 403 {
		t.Errorf("/mcp with the owner's login: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", panel, "/", "eve.test", ""); r.StatusCode != 403 {
		t.Errorf("panel from a local process: %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", cf.desktop()...); r.StatusCode != 401 {
		t.Errorf("public /mcp without a bearer: %d", r.StatusCode)
	}
	for _, p := range []string{"/", "/connect", "/callback", "/audit"} {
		if r, body := do(t, "GET", public, p, "eve.test", "", cf.owner()...); r.StatusCode != 404 || body != "" {
			t.Errorf("public %s: %d %q", p, r.StatusCode, body)
		}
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
	cf := cloudflare{iss}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan [2]string, 1), make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, options{
			logTo: logs, esiBase: esiSrv.URL, access: cf.client(), discord: fakeDiscord(t), ready: func(a, b string) { addrs <- [2]string{a, b} },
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

	session := signIn(t, panel, "eve.test", "https://eve.test", cf.owner()...)
	add, _ := do(t, "POST", panel, "/characters/add", "eve.test", "", append(cf.owner(), "Origin", "https://eve.test", "Cookie", session)...)
	loc, _ := url.Parse(add.Header.Get("Location"))
	state := loc.Query().Get("state")
	cookie := add.Cookies()[0]
	cb, body := do(t, "GET", panel, "/callback?code=auth-code-seed&state="+state, "eve.test", "", append(cf.owner(), "Cookie", session+"; "+cookie.Name+"="+cookie.Value)...)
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
	if r, body := do(t, "POST", public, "/mcp", "eve-mcp.test", list, append(cf.desktop(), mcpHeaders...)...); r.StatusCode != 200 || !strings.Contains(body, "Zed") {
		t.Errorf("MCP call: %d %s", r.StatusCode, body)
	}
	do(t, "POST", public, "/mcp", "eve-mcp.test", list, append(append(mcpHeaders, "Cf-Access-Jwt-Assertion", access), fromUS("203.0.113.9")...)...)
	do(t, "GET", panel, "/callback?code=auth-code-seed&state=wrong", "eve.test", "", append(cf.owner(), "Cookie", session+"; "+cookie.Name+"="+cookie.Value)...)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{
		"access token": access, "refresh token": "refresh-token-seed", "code": "auth-code-seed", "state": state, "bearer": bearer,
		"client secret": e["EVE_CLIENT_SECRET"], "discord secret": e["DISCORD_CLIENT_SECRET"], "discord token": "discord-token-seed", "discord code": "discord-code-seed", "session": session, "secret key": e["EVE_MCP_SECRET_KEY"], "webhook": "webhook-credential-seed", "authorization scheme": "Bearer ey",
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

func TestLocalDoor(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	local := ln.Addr().String()
	_ = ln.Close()
	alerts := &syncBuffer{}
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(alerts, r.Body) }))
	defer hook.Close()
	e := env(t)
	e["LOCAL_PANEL_URL"], e["ALERT_DISCORD_WEBHOOK"] = "http://"+local, hook.URL
	getenv := func(k string) string { return e[k] }
	cfg, err := config.Load(getenv)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, options{logTo: io.Discard, discord: fakeDiscord(t), doorPoll: 10 * time.Millisecond, ready: func(string, string) { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	isOpen := func() bool {
		c, err := net.DialTimeout("tcp", local, 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}
	becomes := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); isOpen() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("open %v, want %v", !want, want)
			}
		}
	}
	time.Sleep(50 * time.Millisecond)
	if isOpen() {
		t.Fatal("open without being asked")
	}
	var out bytes.Buffer
	if err := localAccess(nil, getenv, &out); err != nil || !strings.Contains(out.String(), "http://"+local) {
		t.Fatalf("%v %s", err, out.String())
	}
	becomes(true)
	if r, _ := do(t, "GET", local, "/", local, ""); r.StatusCode != 303 {
		t.Errorf("without a login: %d", r.StatusCode)
	}
	session := signIn(t, local, local, "http://"+local)
	if r, body := do(t, "GET", local, "/audit", local, "", "Cookie", session); r.StatusCode != 200 || !strings.Contains(body, "local_door_opened") {
		t.Errorf("with a login: %d", r.StatusCode)
	}
	if err := localAccess([]string{"off"}, getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	becomes(false)

	// A session ends with the door, and a door left open closes by itself.
	st, err := store.Open(filepath.Join(cfg.DataDir, "eve-mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting(ctx, doorSetting, time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	becomes(true)
	if r, _ := do(t, "GET", local, "/", local, "", "Cookie", session); r.StatusCode != 303 {
		t.Errorf("old session at a new door: %d", r.StatusCode)
	}
	becomes(false)
	if err := st.SetSetting(ctx, doorSetting, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if isOpen() {
		t.Error("open for longer than allowed")
	}
	if err := localAccess([]string{"forever"}, getenv, io.Discard); err == nil {
		t.Error("unknown argument accepted")
	}
	delete(e, "LOCAL_PANEL_URL")
	if err := localAccess(nil, getenv, io.Discard); err == nil {
		t.Error("opened without LOCAL_PANEL_URL")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(alerts.String(), "local_door_opened") {
		t.Errorf("alerts %q", alerts)
	}
}
