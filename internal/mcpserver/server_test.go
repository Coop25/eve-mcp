package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

type endpoint struct {
	t     *testing.T
	users *accountstest.Fixture
	st    *store.User // of Anna, who sends the requests
	h     http.Handler
	ref   *store.Ref
	audit *security.Audit
	logs  *bytes.Buffer
	now   time.Time
	token string
	sec   Security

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

func newEndpoint(t *testing.T, extra ...tool) *endpoint {
	e := &endpoint{t: t, users: accountstest.New(t), logs: &bytes.Buffer{}, now: t0}
	e.st, e.token = e.users.Of(e.users.A).Store, e.users.Token(e.users.A)
	now := func() time.Time { return e.now }
	ref, err := accounts.OpenRef(e.users.Options.Dir)
	must(t, err)
	t.Cleanup(func() { _ = ref.Close() })
	e.ref = ref
	seedRef(t, ref)
	seedChar(t, e.st, 1, "Zed")
	log := security.NewLogger(e.logs, 0)
	e.hook = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.posts = append(e.posts, string(b))
	}))
	t.Cleanup(e.hook.Close)
	e.audit = security.NewAudit(e.users.Shared())
	e.alerts = security.NewAlerter(e.hook.URL, nil, log)
	res, err := oauth.NewResource("https://eve-mcp.example/mcp", "https://eve.example")
	must(t, err)
	e.sec = Security{Users: e.users.Registry, Resource: res, Bans: security.NewBans(e.users.Shared(), e.alerts, now), Audit: e.audit, Log: log, Now: now}
	e.serve(&fakeESI{}, func(*accounts.Space) []tool { return extra })
	return e
}

// serve sets the handler up with extra tools beside the real ones.
func (e *endpoint) serve(f userESI, extra func(*accounts.Space) []tool) *handler {
	h := newHandler(func(sp *accounts.Space) []tool {
		d := &deps{st: sp.Store, ref: e.ref, esi: f, market: &fakeMarket{averages: map[int32]float64{gunnery: 1}}, fits: &fakeFits{}, intel: &fakeIntel{holes: []intel.Hole{}}, now: e.sec.Now, log: e.sec.Log}
		return append(d.tools(), extra(sp)...)
	}, e.sec)
	e.h = PublicMux(h, e.sec)
	return h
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
	r.Header.Set("Cf-Connecting-Ip", "203.0.113.9")
	r.Header.Set("Cf-Ipcountry", "US")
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

func TestMCP_RequestLimits(t *testing.T) {
	e := newEndpoint(t)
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
}

type countingBody struct{ read int }

func (b *countingBody) Read(p []byte) (int, error) { b.read += len(p); return len(p), nil }
func (b *countingBody) Close() error               { return nil }

// What strangers send is not kept, or it could fill the memory.
func TestMCP_StrangersBodyUnread(t *testing.T) {
	e := newEndpoint(t)
	for name, set := range map[string]func(*http.Request){
		"no token":     func(r *http.Request) { r.Header.Del("Authorization") },
		"made-up one":  header("Authorization", "Bearer guess"),
		"another kind": header("Authorization", "Basic eDp5"),
	} {
		b := &countingBody{}
		if w := e.request("", set, func(r *http.Request) { r.Body = b }); w.Code != 401 || b.read != 0 {
			t.Errorf("%s: %d after reading %d bytes", name, w.Code, b.read)
		}
	}
}

func TestMCP_NoBatches(t *testing.T) {
	e := newEndpoint(t)
	w := e.request(" ["+listCall+","+listCall+"]", header("MCP-Protocol-Version", "2025-03-26"))
	if rows := e.auditRows(); w.Code != 400 || len(rows) != 0 {
		t.Errorf("%d, %d rows", w.Code, len(rows))
	}
}

func TestPublic_OnlyMCP(t *testing.T) {
	e := newEndpoint(t)
	for _, p := range []string{"/", "/connect", "/callback", "/mcp/", "/mcp/x", "/MCP", "//mcp", "/audit", "/.well-known/oauth-authorization-server", "/oauth/token"} {
		w := e.request(listCall, func(r *http.Request) { r.URL.Path = p })
		if w.Code != 404 || w.Body.Len() != 0 {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
}

func TestAudit_RecordsCalls(t *testing.T) {
	e := newEndpoint(t)
	w := e.request(call("can_fly", map[string]any{"target": "Guardian"}))
	rows := e.auditRows()
	if len(rows) != 1 {
		t.Fatalf("%d rows: %+v", len(rows), rows)
	}
	want := security.AuditEntry{At: t0, Listener: "public", UserID: e.users.A.ID, SourceIP: "203.0.113.9", Country: "US",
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
		{listCall, header("Authorization", "Bearer wrong"), "", "denied_token"},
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
	if rows := e.auditRows(); rows[1].UserID != "" || rows[2].UserID != e.users.A.ID {
		t.Errorf("users of the last calls: %q %q", rows[1].UserID, rows[2].UserID)
	}
}

func TestPublic_ForgedOriginRefused(t *testing.T) {
	e := newEndpoint(t)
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
	e := newEndpoint(t)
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
	e := newEndpoint(t)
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

func TestPublic_ChatGPTFromAbroad(t *testing.T) {
	e := newEndpoint(t)
	e.sec.Bans.Clouds = security.NewClouds("", nil)
	from := func(r *http.Request) {
		r.Header.Set("Cf-Connecting-Ip", "104.210.139.200")
		r.Header.Set("Cf-Ipcountry", "JP")
	}
	if w := e.request(listCall, from); w.Code != 200 {
		t.Errorf("with a login: %d", w.Code)
	}
	if w := e.request(listCall, from, header("Authorization", "")); w.Code != 401 {
		t.Errorf("without one: %d", w.Code)
	}
	if rows := e.auditRows(); len(rows) != 1 || rows[0].Country != "JP" {
		t.Errorf("audit %+v", rows)
	}
}

func TestBan_StoreFailureRefuses(t *testing.T) {
	e := newEndpoint(t)
	_ = e.users.Shared().Close()
	if w := e.request(listCall); w.Code != 500 {
		t.Errorf("status %d", w.Code)
	}
}

// No call may return data without leaving a trace.
func TestAudit_FailureWithholdsData(t *testing.T) {
	e := newEndpoint(t)
	must(t, e.users.DropAuditLog())
	if w := e.request(listCall); w.Code != 500 || strings.Contains(w.Body.String(), "Zed") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestNoSecretsInResponses(t *testing.T) {
	e := newEndpoint(t)
	secrets := []string{"refresh-token-seed", e.token, strings.Repeat("ab", 32), "etag-secret"}
	must(t, e.st.UpsertCharacter(ctx, store.Character{ID: 1, Name: "Zed", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte(secrets[0])}))
	for _, body := range []string{
		listCall, call("get_skills", map[string]any{"character": "Zed"}), call("get_skill_queue", map[string]any{"character": "Zed"}),
		call("can_fly", map[string]any{"target": "Guardian"}), call("check_fit", map[string]any{"fit": "[Rifter, x]"}), call("find_modules", map[string]any{"fit": "[Rifter, x]", "kind": "x", "goal": "tank"}), call("get_skills", map[string]any{"character": "x"}), call("nope", nil),
		rpc("tools/list", map[string]any{}), "not json",
		rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}),
	} {
		w := e.request(body)
		all := w.Body.String()
		for k, v := range w.Header() {
			all += k + strings.Join(v, "")
		}
		for _, s := range secrets {
			if strings.Contains(all, s) || strings.Contains(e.logs.String(), s) {
				t.Errorf("%.60s leaks %q", body, s)
			}
		}
	}
}

// Both proxies forward a public Host name to a loopback listener, which the
// SDK would refuse by default.
func TestHandler_RealClientThroughProxyHost(t *testing.T) {
	e := newEndpoint(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "eve-mcp.example.com"
		e.h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+e.token)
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
	e := newEndpoint(t)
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
	e := newEndpoint(t)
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

type slowESI struct {
	fakeESI
	delay time.Duration
}

func (s *slowESI) EnsureFresh(context.Context, int64, string) error {
	time.Sleep(s.delay)
	return nil
}

// A call that runs out of time is an error, never an empty success.
func TestHandler_TimeoutIsAnError(t *testing.T) {
	for _, version := range []string{"2025-06-18", "2026-07-28"} {
		e := newEndpoint(t)
		h := e.serve(&slowESI{delay: 100 * time.Millisecond}, func(*accounts.Space) []tool { return nil })
		h.timeout = 50 * time.Millisecond
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_characters","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"` + version +
			`","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
		w := e.request(body, header("Mcp-Protocol-Version", version), header("Mcp-Method", "tools/call"), header("Mcp-Name", "list_characters"))
		row := e.auditRows()[0]
		if w.Body.Len() == 0 || (w.Code == 200 && !strings.Contains(w.Body.String(), "rror")) || row.Outcome == "ok" {
			t.Errorf("%s: %d %q, audited %+v", version, w.Code, w.Body, row)
		}
	}
}

// A tool nobody marked public must not be reachable over HTTP.
func TestHandler_PrivateToolsAreNotServed(t *testing.T) {
	type none struct{}
	e := newEndpoint(t, newTool("where_is_everyone", "Test.", Private, func(context.Context, none) (map[string]string, error) {
		return map[string]string{"where": "Jita-4-4"}, nil
	}))
	if w := e.request(rpc("tools/list", map[string]any{})); w.Code != 200 || !strings.Contains(w.Body.String(), "can_fly") || strings.Contains(w.Body.String(), "where_is_everyone") {
		t.Errorf("tools/list: %d %s", w.Code, w.Body)
	}
	if w := e.request(call("where_is_everyone", map[string]any{})); strings.Contains(w.Body.String(), "Jita-4-4") {
		t.Error("callable")
	}
}

func TestHandler_NeedsEveryCheck(t *testing.T) {
	e := newEndpoint(t)
	for name, drop := range map[string]func(*Security){
		"bans": func(s *Security) { s.Bans = nil }, "users": func(s *Security) { s.Users = nil }, "login address": func(s *Security) { s.Resource = oauth.Resource{} },
	} {
		sec := e.sec
		drop(&sec)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("built without %s", name)
				}
			}()
			Handler(e.ref, nil, nil, nil, nil, sec)
		}()
	}
}

// Clients pass the instructions on to their model.
func TestInstructions(t *testing.T) {
	e := newEndpoint(t)
	var got struct{ Result struct{ Instructions string } }
	w := e.request(rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}))
	must(t, json.Unmarshal(w.Body.Bytes(), &got))
	if !strings.Contains(got.Result.Instructions, "call check_fit") {
		t.Errorf("instructions %q", got.Result.Instructions)
	}
	for _, s := range []string{"find_modules", "[Ship, draft]"} {
		if !strings.Contains(got.Result.Instructions, s) {
			t.Errorf("the instructions lack %q", s)
		}
	}
}

func TestFitTools_PointToCheckFit(t *testing.T) {
	c := setup(t)
	res, err := c.cs.ListTools(ctx, nil)
	must(t, err)
	seen := 0
	for _, tool := range res.Tools {
		if slices.Contains([]string{"get_fittings", "can_fly", "plan_skills", "save_fitting"}, tool.Name) {
			if seen++; !strings.Contains(tool.Description, "check_fit") {
				t.Errorf("%s says nothing of check_fit", tool.Name)
			}
		}
	}
	if seen != 4 {
		t.Errorf("%d of 4 tools listed", seen)
	}
	for _, tool := range res.Tools {
		if slices.Contains([]string{"check_fit", "save_fitting"}, tool.Name) && !strings.Contains(tool.Description, "find_modules") {
			t.Errorf("%s says nothing of find_modules", tool.Name)
		}
	}
}
