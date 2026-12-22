package mcpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Coop25/eve-mcp/internal/netguard"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/testjwt"
)

type endpoint struct {
	t       *testing.T
	st      *store.Store
	dbPath  string
	h       http.Handler
	iss     *testjwt.Issuer
	lockout *security.Lockout
	audit   *security.Audit
	logs    *bytes.Buffer
	now     time.Time
	token   string

	hook   *httptest.Server
	alerts *security.Alerter
	mu     sync.Mutex
	posts  []string
}

// alerted returns the alerts of one kind.
func (e *endpoint) alerted(kind string) []string {
	e.alerts.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(e.posts), func(p string) bool { return !strings.Contains(p, kind) })
}

type toIssuer string

func (u toIssuer) RoundTrip(r *http.Request) (*http.Response, error) {
	t, _ := url.Parse(string(u))
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.Scheme, t.Host
	return http.DefaultTransport.RoundTrip(r)
}

func newEndpoint(t *testing.T, public bool, extra ...tool) *endpoint {
	path := filepath.Join(t.TempDir(), "t.db")
	e := &endpoint{t: t, st: openStore(t, path), dbPath: path, logs: &bytes.Buffer{}, now: t0, token: strings.Repeat("5e", 32)}
	now := func() time.Time { return e.now }
	seedRef(t, e.st)
	seedChar(t, e.st, 1, "Zed")
	must(t, e.st.SetSetting(ctx, "mcp_token", e.token))
	log := security.NewLogger(e.logs, 0)
	e.audit = security.NewAudit(e.st)
	sec := Security{Audit: e.audit, Log: log, Now: now}
	name := security.ListenerPanel
	if public {
		name = security.ListenerPublic
		e.iss = testjwt.New(t, "cf")
		e.lockout = security.NewLockout(now, nil)
		sec.Lockout = e.lockout
		e.hook = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			e.mu.Lock()
			defer e.mu.Unlock()
			e.posts = append(e.posts, string(b))
		}))
		t.Cleanup(e.hook.Close)
		sec.Alerts = security.NewAlerter(e.hook.URL, nil, log)
		e.alerts = sec.Alerts
		sec.Bans = security.NewBans(e.st, sec.Alerts, now)
		sec.Access = security.NewAccessVerifier("team.cloudflareaccess.com", "aud", "abc.access", &http.Client{Transport: toIssuer(e.iss.Srv.URL)}, now)
	}
	d := &deps{st: e.st, fresh: &fakeFresher{}, now: now, log: log}
	e.h = newHandler(e.st, append(d.tools(), extra...), false, sec, name)
	if public {
		e.h = PublicMux(e.h, sec)
	}
	return e
}

func (e *endpoint) jwt() string {
	return e.iss.Token(map[string]any{"aud": []string{"aud"}, "iss": "https://team.cloudflareaccess.com", "exp": e.now.Add(time.Minute).Unix(), "common_name": "abc.access"})
}

func rpc(method string, params any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	return string(b)
}

func call(tool string, args map[string]any) string {
	return rpc("tools/call", map[string]any{"name": tool, "arguments": args})
}

var listCall = call("list_characters", map[string]any{})

// request is an authorized request; edit changes it before it is sent.
func (e *endpoint) request(body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer "+e.token)
	if e.iss != nil {
		r.Header.Set("Cf-Access-Jwt-Assertion", e.jwt())
		r.Header.Set("Cf-Connecting-Ip", "203.0.113.9")
		r.Header.Set("Cf-Ipcountry", "US")
	}
	for _, f := range edit {
		f(r)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func header(k, v string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Del(k)
		if v != "" {
			r.Header.Set(k, v)
		}
	}
}

func (e *endpoint) auditRows() []security.AuditEntry {
	e.t.Helper()
	rows, err := e.audit.Recent(ctx, 100)
	must(e.t, err)
	return rows
}

func TestHandler_RequiresBearer(t *testing.T) {
	for _, public := range []bool{false, true} {
		e := newEndpoint(t, public)
		for name, v := range map[string]string{"none": "", "wrong": "Bearer " + strings.Repeat("0", 64), "bare token": e.token, "basic": "Basic " + e.token} {
			w := e.request(listCall, header("Authorization", v))
			if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "Bearer" || strings.Contains(w.Body.String(), "Zed") {
				t.Errorf("public %v, %s: %d %s", public, name, w.Code, w.Body)
			}
		}
		if w := e.request(listCall); w.Code != 200 || !strings.Contains(w.Body.String(), "Zed") {
			t.Errorf("public %v, right token: %d %s", public, w.Code, w.Body)
		}
	}
}

func TestHandler_NoTokenConfiguredDeniesAll(t *testing.T) {
	e := newEndpoint(t, false)
	must(t, e.st.SetSetting(ctx, "mcp_token", ""))
	for _, v := range []string{"Bearer ", "Bearer", ""} {
		if w := e.request(listCall, header("Authorization", v)); w.Code != 401 {
			t.Errorf("%q: %d", v, w.Code)
		}
	}
}

func TestHandler_RotationImmediate(t *testing.T) {
	e := newEndpoint(t, false)
	if w := e.request(listCall); w.Code != 200 {
		t.Fatal(w.Code)
	}
	fresh := strings.Repeat("77", 32)
	must(t, e.st.SetSetting(ctx, "mcp_token", fresh))
	if w := e.request(listCall); w.Code != 401 {
		t.Errorf("old token: %d", w.Code)
	}
	if w := e.request(listCall, header("Authorization", "Bearer "+fresh)); w.Code != 200 {
		t.Errorf("new token: %d", w.Code)
	}
}

func TestPublic_RequiresAccessJWT(t *testing.T) {
	e := newEndpoint(t, true)
	for name, v := range map[string]string{"none": "", "junk": "x.y.z"} {
		if w := e.request(listCall, header("Cf-Access-Jwt-Assertion", v)); w.Code != 403 || strings.Contains(w.Body.String(), "Zed") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestMCP_RequestLimits(t *testing.T) {
	for _, public := range []bool{false, true} {
		e := newEndpoint(t, public)
		big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", 2<<20) + `"}}`
		if w := e.request(listCall, header("Origin", "https://eve-mcp.example.com")); w.Code != 403 {
			t.Errorf("Origin: %d", w.Code)
		}
		if w := e.request(listCall, func(r *http.Request) { r.Header["Origin"] = []string{""} }); w.Code != 403 {
			t.Errorf("empty Origin: %d", w.Code)
		}
		if w := e.request(big); w.Code != 413 {
			t.Errorf("2 MiB: %d", w.Code)
		}
		if w := e.request(big, func(r *http.Request) { r.ContentLength = -1 }); w.Code != 413 {
			t.Errorf("2 MiB chunked: %d", w.Code)
		}
		for _, m := range []string{"PUT", "OPTIONS", "HEAD", "PATCH"} {
			if w := e.request("", func(r *http.Request) { r.Method = m }); w.Code != 405 || w.Header().Get("Allow") == "" {
				t.Errorf("%s: %d", m, w.Code)
			}
		}
		if e.lockout != nil {
			if locked, _ := e.lockout.Locked(); locked {
				t.Error("limits counted as failed sign-ins")
			}
		}
	}
}

func TestPublic_OnlyMCP(t *testing.T) {
	e := newEndpoint(t, true)
	for _, p := range []string{"/", "/connect", "/callback", "/mcp/", "/mcp/x", "/MCP", "//mcp", "/audit", "/.well-known/oauth-protected-resource"} {
		w := e.request(listCall, func(r *http.Request) { r.URL.Path = p })
		if w.Code != 404 || w.Body.Len() != 0 {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
}

func TestLockout_PublicListener(t *testing.T) {
	e := newEndpoint(t, true)
	for i := range 5 {
		edit := header("Authorization", "Bearer wrong")
		if i%2 == 0 {
			edit = header("Cf-Access-Jwt-Assertion", "")
		}
		// From five addresses: one alone is banned instead.
		if w := e.request(listCall, edit, header("Cf-Connecting-Ip", fmt.Sprintf("198.51.100.%d", i))); w.Code != 401 && w.Code != 403 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	for _, p := range []string{"/mcp", "/"} {
		if w := e.request(listCall, func(r *http.Request) { r.URL.Path = p }); w.Code != 503 {
			t.Errorf("%s while locked: %d", p, w.Code)
		}
	}
	e.lockout.Clear()
	if w := e.request(listCall); w.Code != 200 {
		t.Errorf("after Clear: %d", w.Code)
	}
}

// An outage at Cloudflare's key endpoint denies calls but is no attack.
func TestLockout_IgnoresUnavailableKeys(t *testing.T) {
	e := newEndpoint(t, true)
	e.iss.SetDown(true)
	for range 6 {
		if w := e.request(listCall); w.Code != 403 {
			t.Fatalf("status %d", w.Code)
		}
	}
	e.iss.SetDown(false)
	if w := e.request(listCall); w.Code != 200 {
		t.Errorf("after the outage: %d", w.Code)
	}
}

func TestAudit_RecordsCalls(t *testing.T) {
	e := newEndpoint(t, true)
	w := e.request(call("can_fly", map[string]any{"target": "Guardian"}))
	rows := e.auditRows()
	if len(rows) != 1 {
		t.Fatalf("%d rows: %+v", len(rows), rows)
	}
	want := security.AuditEntry{At: t0, Listener: "public", AccessName: "abc.access", SourceIP: "203.0.113.9", Country: "US",
		Tool: "can_fly", Outcome: "ok", Args: `{"target":"Guardian"}`, ResponseBytes: w.Body.Len()}
	if rows[0] != want {
		t.Errorf("got  %+v\nwant %+v", rows[0], want)
	}
	for _, c := range []struct {
		body          string
		edit          func(*http.Request)
		tool, outcome string
	}{
		{call("get_skills", map[string]any{"character": "Nobody"}), nil, "get_skills", "tool_error"},
		{call("no_such_tool", nil), nil, "no_such_tool", "error"},
		{rpc("tools/list", map[string]any{}), nil, "(tools/list)", "ok"},
		{listCall, header("Authorization", "Bearer wrong"), "", "denied_bearer"},
		{listCall, header("Cf-Access-Jwt-Assertion", ""), "", "denied_access"},
		{"not json", nil, "", "http_400"},
	} {
		if c.edit == nil {
			c.edit = func(*http.Request) {}
		}
		before := len(e.auditRows())
		e.request(c.body, c.edit)
		rows := e.auditRows()
		if len(rows) != before+1 || rows[0].Tool != c.tool || rows[0].Outcome != c.outcome {
			t.Errorf("want %s/%s, got %d new rows, latest %+v", c.tool, c.outcome, len(rows)-before, rows[0])
		}
	}
	if rows := e.auditRows(); rows[1].AccessName != "" || rows[2].AccessName != "abc.access" {
		t.Errorf("access names of denied calls: %q %q", rows[1].AccessName, rows[2].AccessName)
	}
}

func TestPublic_ForgedOriginRefused(t *testing.T) {
	e := newEndpoint(t, true)
	for _, edit := range [][2]string{{"Cf-Connecting-Ip", "<script>"}, {"Cf-Connecting-Ip", ""}, {"Cf-Ipcountry", "Neverland"}, {"Cf-Ipcountry", ""}} {
		if w := e.request(listCall, header(edit[0], edit[1])); w.Code != 403 || strings.Contains(w.Body.String(), "Zed") {
			t.Errorf("%v: %d %s", edit, w.Code, w.Body)
		}
	}
	if w := e.request(listCall); w.Code != 200 {
		t.Errorf("owner afterwards: %d", w.Code)
	}
}

func TestBan_FiveFailuresFromOneAddress(t *testing.T) {
	e := newEndpoint(t, true)
	for i := range 5 {
		if w := e.request(listCall, header("Authorization", "Bearer wrong")); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	for _, p := range []string{"/mcp", "/"} { // with every credential right
		if w := e.request(listCall, func(r *http.Request) { r.URL.Path = p }); w.Code != 403 {
			t.Errorf("%s while banned: %d", p, w.Code)
		}
	}
	if w := e.request(listCall, header("Cf-Connecting-Ip", "203.0.113.10")); w.Code != 200 {
		t.Errorf("another address: %d, one address locked everyone out", w.Code)
	}
	e.now = e.now.Add(48 * time.Hour)
	if w := e.request(listCall); w.Code != 403 {
		t.Errorf("two days later: %d", w.Code)
	}
	if len(e.alerted("ip_banned")) != 1 {
		t.Errorf("alerts %v", e.posts)
	}
}

func TestBan_OutsideTheUS(t *testing.T) {
	e := newEndpoint(t, true)
	if w := e.request(listCall, header("Cf-Ipcountry", "NL")); w.Code != 403 || strings.Contains(w.Body.String(), "Zed") {
		t.Fatalf("valid credentials from NL: %d %s", w.Code, w.Body)
	}
	rows := e.auditRows()
	if len(rows) != 1 || rows[0].Outcome != "banned_country" || rows[0].Country != "NL" || rows[0].SourceIP != "203.0.113.9" {
		t.Errorf("audit %+v", rows)
	}
	if w := e.request(listCall); w.Code != 403 {
		t.Errorf("same address from the US: %d", w.Code)
	}
	if n := len(e.auditRows()); n != 1 {
		t.Errorf("%d rows: a banned address can fill the audit log", n)
	}
}

func TestBan_StoreFailureRefuses(t *testing.T) {
	e := newEndpoint(t, true)
	_ = e.st.Close()
	if w := e.request(listCall); w.Code != 500 {
		t.Errorf("status %d", w.Code)
	}
}

// The Access token was right, so this caller holds the service token: that
// is worth an alert the first time.
func TestAlert_WrongBearerBehindAccess(t *testing.T) {
	e := newEndpoint(t, true)
	e.request(listCall, header("Cf-Access-Jwt-Assertion", ""), header("Authorization", "Bearer wrong"))
	if got := e.alerted("wrong_bearer"); len(got) != 0 {
		t.Errorf("alert without Access: %v", got)
	}
	e.request(listCall, header("Authorization", "Bearer wrong"))
	if got := e.alerted("wrong_bearer"); len(got) != 1 || !strings.Contains(got[0], "203.0.113.9") {
		t.Errorf("alerts %v", got)
	}
}

func TestAudit_PanelSourceIsTheLANClient(t *testing.T) {
	e := newEndpoint(t, false)
	g := netguard.New([]netip.Addr{netip.MustParseAddr("192.168.1.20")}, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, func(string, ...any) {})
	e.h = g.Middleware(e.h)
	e.request(listCall, func(r *http.Request) { r.RemoteAddr = "127.0.0.1:5"; r.Header.Set("X-Forwarded-For", "192.168.1.20") })
	if r := e.auditRows()[0]; r.SourceIP != "192.168.1.20" || r.Listener != "panel" || r.Country != "" {
		t.Errorf("got %+v", r)
	}
}

// No call may return data without leaving a trace.
func TestAudit_FailureWithholdsData(t *testing.T) {
	e := newEndpoint(t, false)
	db, err := sql.Open("sqlite", e.dbPath)
	must(t, err)
	defer db.Close()
	_, err = db.Exec("DROP TABLE audit_log")
	must(t, err)
	if w := e.request(listCall); w.Code != 500 || strings.Contains(w.Body.String(), "Zed") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestNoSecretsInResponses(t *testing.T) {
	e := newEndpoint(t, true)
	secrets := []string{"refresh-token-seed", e.token, strings.Repeat("ab", 32), "etag-secret"}
	must(t, e.st.UpsertCharacter(ctx, store.Character{ID: 1, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte(secrets[0])}))
	for _, body := range []string{
		listCall, call("get_skills", map[string]any{"character": "Zed"}), call("get_skill_queue", map[string]any{"character": "Zed"}),
		call("can_fly", map[string]any{"target": "Guardian"}), call("get_skills", map[string]any{"character": "x"}), call("nope", nil),
		rpc("tools/list", map[string]any{}), "not json",
		rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}),
	} {
		w := e.request(body)
		all := w.Body.String()
		for k, v := range w.Header() {
			all += k + strings.Join(v, "")
		}
		for _, s := range append(secrets, e.jwt()) {
			if strings.Contains(all, s) || strings.Contains(e.logs.String(), s) {
				t.Errorf("%.60s leaks %q", body, s)
			}
		}
	}
}

// Both proxies forward a public Host name to a loopback listener, which the
// SDK would refuse by default.
func TestHandler_RealClientThroughProxyHost(t *testing.T) {
	e := newEndpoint(t, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "eve-mcp.example.com"
		e.h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+e.token)
		r.Header.Set("Cf-Access-Jwt-Assertion", e.jwt())
		r.Header.Set("Cf-Connecting-Ip", "203.0.113.9")
		r.Header.Set("Cf-Ipcountry", "US")
		return http.DefaultTransport.RoundTrip(r)
	})}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: hc}, nil)
	must(t, err)
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_characters"})
	if err != nil || res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), "Zed") {
		t.Errorf("got %s", b)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Responses are buffered, so nothing may keep a request open.
func TestHandler_NoLongLivedStreams(t *testing.T) {
	e := newEndpoint(t, false)
	done := make(chan int, 1)
	go func() {
		w := e.request(`{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{"notifications":{"toolsListChanged":true},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`,
			header("Mcp-Protocol-Version", "2026-07-28"), header("Mcp-Method", "subscriptions/listen"))
		_, _ = io.Copy(io.Discard, w.Body)
		done <- w.Code
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("subscriptions/listen holds the request open")
	}
	if w := e.request("", func(r *http.Request) { r.Method = "GET" }); w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
}

func TestAudit_NothingEscapes(t *testing.T) {
	e := newEndpoint(t, true)
	for name, c := range map[string]struct {
		body string
		rows int
	}{
		"malformed params":     {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"x"}`, 1},
		"unknown method":       {rpc("no/such", map[string]any{}), 1},
		"subscriptions/listen": {rpc("subscriptions/listen", map[string]any{}), 1},
		"empty body":           {"", 1},
		"notification":         {`{"jsonrpc":"2.0","method":"notifications/initialized"}`, 0},
	} {
		before := len(e.auditRows())
		w := e.request(c.body)
		if rows := e.auditRows(); len(rows)-before != c.rows || (c.rows > 0 && rows[0].Outcome == "ok") {
			t.Errorf("%s (%d %s): %d rows, latest %+v", name, w.Code, w.Body, len(rows)-before, rows[0])
		}
	}
}

type slowFresher time.Duration

func (s slowFresher) EnsureFresh(context.Context, int64, string) error {
	time.Sleep(time.Duration(s))
	return nil
}

// A call that runs out of time is an error, never an empty success.
func TestHandler_TimeoutIsAnError(t *testing.T) {
	for _, version := range []string{"2025-06-18", "2026-07-28"} {
		e := newEndpoint(t, false)
		d := &deps{st: e.st, fresh: slowFresher(100 * time.Millisecond), now: time.Now}
		h := newHandler(e.st, d.tools(), false, Security{Audit: e.audit, Log: security.NewLogger(e.logs, 0), Now: time.Now}, security.ListenerPanel)
		h.timeout = 50 * time.Millisecond
		e.h = h
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_characters","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"` + version +
			`","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
		w := e.request(body, header("Mcp-Protocol-Version", version), header("Mcp-Method", "tools/call"), header("Mcp-Name", "list_characters"))
		row := e.auditRows()[0]
		if w.Body.Len() == 0 || (w.Code == 200 && !strings.Contains(w.Body.String(), "rror")) || row.Outcome == "ok" {
			t.Errorf("%s: %d %q, audited %+v", version, w.Code, w.Body, row)
		}
	}
}

// The public listener must refuse LAN-only tools over HTTP, whatever main
// wires up: the listener's name alone decides.
func TestHandler_ListenerDecidesToolSet(t *testing.T) {
	type none struct{}
	secretTool := newTool("where_is_everyone", "Test.", LANOnly, func(context.Context, none) (map[string]string, error) {
		return map[string]string{"where": "Jita-4-4"}, nil
	})
	for _, public := range []bool{true, false} {
		e := newEndpoint(t, public, secretTool)
		listed := strings.Contains(e.request(rpc("tools/list", map[string]any{})).Body.String(), "where_is_everyone")
		called := strings.Contains(e.request(call("where_is_everyone", map[string]any{})).Body.String(), "Jita-4-4")
		if listed == public || called == public {
			t.Errorf("public %v: listed %v, callable %v", public, listed, called)
		}
	}
}

// Checks and tool set go together: neither listener can be built with the
// other's half.
func TestHandler_RefusesMixedUpListener(t *testing.T) {
	pub := newEndpoint(t, true)
	full := Security{Access: security.NewAccessVerifier("team.cloudflareaccess.com", "aud", "abc.access", nil, nil), Lockout: pub.lockout, Bans: security.NewBans(pub.st, nil, time.Now), Audit: pub.audit, Now: time.Now}
	noBans := full
	noBans.Bans = nil
	for name, build := range map[string]func(){
		"public checks as panel": func() { Handler(pub.st, &fakeFresher{}, full, security.ListenerPanel) },
		"public without checks": func() {
			Handler(pub.st, &fakeFresher{}, Security{Audit: pub.audit, Now: time.Now}, security.ListenerPublic)
		},
		"public without bans": func() { Handler(pub.st, &fakeFresher{}, noBans, security.ListenerPublic) },
		"unknown listener":    func() { Handler(pub.st, &fakeFresher{}, Security{Audit: pub.audit, Now: time.Now}, "other") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: accepted", name)
				}
			}()
			build()
		}()
	}
}
