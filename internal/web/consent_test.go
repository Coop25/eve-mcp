package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/security"
)

const verifier = "a-verifier-that-is-long-enough-to-be-accepted"

// authorize is where an MCP client sends the browser; change alters the query.
func authorize(change func(url.Values)) string {
	h := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {"eve-mcp"}, "response_type": {"code"}, "redirect_uri": {"http://localhost:3118/callback"}, "state": {"client-state"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(h[:])}, "code_challenge_method": {"S256"}, "resource": {"https://eve-mcp.example.com/mcp"}}
	if change != nil {
		change(q)
	}
	return "/oauth/authorize?" + q.Encode()
}

// token redeems the code in a redirect to the client.
func (f *fixture) token(location string) (int, string) {
	f.t.Helper()
	u, err := url.Parse(location)
	if err != nil || u.Host != "localhost:3118" || u.Query().Get("state") != "client-state" {
		f.t.Fatalf("sent to %q", location)
	}
	r := newRequest("POST", "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {"eve-mcp"}, "code": u.Query()["code"], "code_verifier": {verifier},
		"redirect_uri": {"http://localhost:3118/callback"}, "resource": {"https://eve-mcp.example.com/mcp"}})
	r.Header.Del("Origin")
	keep := f.session
	f.session = nil // it is the client, not the browser
	w := f.do(r)
	f.session = keep
	var a struct {
		Token string `json:"access_token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return w.Code, a.Token
}

// The whole way of somebody who is not signed in yet.
func TestConnect_ThroughTheDiscordLogin(t *testing.T) {
	f := setup(t)
	f.session = nil
	f.discord.user = discord.User{ID: f.A.DiscordID}
	w := f.get(authorize(nil))
	to := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(to, "/login?next=") {
		t.Fatalf("%d %s", w.Code, to)
	}
	page := f.get(to).Body.String()
	_, rest, ok := strings.Cut(page, `name="next" value="`)
	next, _, _ := strings.Cut(rest, `"`)
	if !ok || html.UnescapeString(next) != authorize(nil) {
		t.Fatalf("next is %q", next)
	}
	w = f.post("/login", "next", html.UnescapeString(next))
	loc, _ := url.Parse(w.Header().Get("Location"))
	r := newRequest("GET", "/login/callback?code=c&state="+loc.Query().Get("state"), nil)
	for _, c := range w.Result().Cookies() {
		if !c.HttpOnly || !c.Secure {
			t.Errorf("cookie %+v", c)
		}
		r.AddCookie(c)
	}
	w = f.do(r)
	f.session = cookieNamed(w, "session")
	if w.Header().Get("Location") != authorize(nil) || f.session == nil {
		t.Fatalf("after the login: %d %s", w.Code, w.Header().Get("Location"))
	}
	w = f.get(authorize(nil))
	if b := w.Body.String(); w.Code != 200 || !strings.Contains(b, "Anna") || !strings.Contains(b, `value="connect"`) || !strings.Contains(b, `action="`+html.EscapeString(authorize(nil))+`"`) {
		t.Fatalf("%d %s", w.Code, b)
	}
	if l, _ := f.Of(f.A).Connections(ctx); len(l) != 0 {
		t.Error("connected without being asked")
	}
	w = f.post(authorize(nil), "answer", "connect")
	code, token := f.token(w.Header().Get("Location"))
	if u, _, err := f.Caller(ctx, token); code != 200 || err != nil || u.ID != f.A.ID {
		t.Errorf("%d, %+v %v", code, u, err)
	}
	if all := strings.Join(f.sent(), "") + f.logs.String(); strings.Contains(all, token) || strings.Contains(all, "client-state") {
		t.Error("a secret in an alert or the log")
	}
}

func TestConsent_Cancel(t *testing.T) {
	f := setup(t)
	for _, answer := range []string{"cancel", ""} {
		u, _ := url.Parse(f.post(authorize(nil), "answer", answer).Header().Get("Location"))
		if u.Host != "localhost:3118" || u.Query().Get("error") != "access_denied" || u.Query().Has("code") {
			t.Errorf("%q: %s", answer, u)
		}
	}
}

func TestConsent_NothingLeavesThisComputer(t *testing.T) {
	f := setup(t)
	for name, change := range map[string]func(url.Values){
		"another address": func(q url.Values) { q.Set("redirect_uri", "https://evil.example/callback") },
		"another client":  func(q url.Values) { q.Set("client_id", "x") },
		"no PKCE":         func(q url.Values) { q.Del("code_challenge") },
	} {
		for _, w := range []*httptest.ResponseRecorder{f.get(authorize(change)), f.post(authorize(change), "answer", "connect")} {
			if w.Code != 400 || w.Header().Get("Location") != "" || !strings.Contains(w.Body.String(), `class="problem"`) || strings.Contains(w.Body.String(), `value="connect"`) {
				t.Errorf("%s: %d %v", name, w.Code, w.Header())
			}
		}
	}
}

// A login that leaves this computer says for whom it is.
func TestConsent_NamesTheWebClient(t *testing.T) {
	f := setup(t)
	for name, c := range map[string][2]string{
		"ChatGPT": {"https://chatgpt.com/oauth/client.json", "https://chatgpt.com/connector_platform_oauth_redirect"},
		"Claude":  {"https://claude.ai/oauth/mcp-oauth-client-metadata", "https://claude.ai/api/mcp/auth_callback"},
	} {
		at := authorize(func(q url.Values) { q.Set("client_id", c[0]); q.Set("redirect_uri", c[1]) })
		if b := f.get(at).Body.String(); !strings.Contains(b, "<strong>"+name+"</strong>") || strings.Contains(b, "on this computer") || !strings.Contains(b, `value="connect"`) {
			t.Errorf("%s: %s", name, b)
		}
		if to := f.post(at, "answer", "connect").Header().Get("Location"); !strings.HasPrefix(to, c[1]+"?") || !strings.Contains(to, "code=") {
			t.Errorf("%s: sent to %s", name, to)
		}
	}
	if b := f.get(authorize(nil)).Body.String(); !strings.Contains(b, "on this computer") {
		t.Error("a program here is not said to be here")
	}
}

// ChatGPT's own servers may use what programs need from any country, and nothing else.
func TestPanel_ChatGPTFromAbroad(t *testing.T) {
	f := setup(t)
	f.bans.Clouds = security.NewClouds("", nil)
	try := func(method, path, ip string) int {
		r := newRequest(method, path, url.Values{"client_id": {"eve-mcp"}, "grant_type": {"x"}})
		r.Header.Del("Origin")
		r.Header.Set("Cf-Connecting-Ip", ip)
		r.Header.Set("Cf-Ipcountry", "JP")
		return f.do(r).Code
	}
	const chatGPT = "104.210.139.200"
	for _, p := range everyPath { // even as the admin
		if c := try("GET", p, chatGPT); c != 403 {
			t.Errorf("%s: %d", p, c)
		}
	}
	if c := try("GET", authorize(nil), chatGPT); c != 403 {
		t.Errorf("the question to the person: %d", c)
	}
	if c := try("GET", "/.well-known/oauth-authorization-server", chatGPT); c != 200 {
		t.Errorf("metadata: %d", c)
	}
	for _, p := range []string{"/oauth/token", "/oauth/revoke"} {
		if c := try("POST", p, chatGPT); c == 403 {
			t.Errorf("%s: %d", p, c)
		}
	}
	if bans, _, _ := f.bans.List(ctx); len(bans) != 0 {
		t.Errorf("bans %+v", bans)
	}
	if c := try("POST", "/oauth/token", "198.51.100.7"); c != 403 {
		t.Errorf("somebody else: %d", c)
	}
}

func TestLogin_NextStaysHere(t *testing.T) {
	f := setup(t)
	f.session = nil
	for _, next := range []string{"https://evil.example/", "//evil.example", "/\\evil.example", "/admin", "/oauth/authorize", "/oauth/authorizeX?", "", "/oauth/authorize?" + strings.Repeat("x", 5000)} {
		if b := f.get("/login?next=" + url.QueryEscape(next)).Body.String(); strings.Contains(b, `name="next"`) {
			t.Errorf("%.40q offered", next)
		}
		if c := cookieNamed(f.post("/login", "next", next), "next"); c != nil {
			t.Errorf("%.40q kept", next)
		}
		state, c := f.startLogin()
		r := newRequest("GET", "/login/callback?code=c&state="+state, nil)
		r.AddCookie(c)
		r.AddCookie(&http.Cookie{Name: nextCookie, Value: base64.RawURLEncoding.EncodeToString([]byte(next))})
		if to := f.do(r).Header().Get("Location"); to != "/" {
			t.Errorf("%.40q led to %q", next, to)
		}
	}
}

func TestConsent_NotGivenWithoutAuditRow(t *testing.T) {
	f := setup(t)
	if err := f.DropAuditLog(); err != nil {
		t.Fatal(err)
	}
	if w := f.post(authorize(nil), "answer", "connect"); w.Code != 500 || w.Header().Get("Location") != "" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
}

// Guessing at the token endpoint gets an address banned; an old login does not.
func TestTokenEndpoint_Bans(t *testing.T) {
	f := setup(t)
	f.session = nil
	try := func(ip, token string) int {
		r := newRequest("POST", "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {"eve-mcp"}, "refresh_token": {token}})
		r.Header.Del("Origin")
		r.Header.Set("Cf-Connecting-Ip", ip)
		return f.do(r).Code
	}
	old := f.Login(f.A).Refresh
	if err := f.Disconnect(ctx, f.A.ID); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		if c := try("198.51.100.1", old); c != 400 {
			t.Errorf("ended login: %d", c)
		}
	}
	for range 5 {
		if c := try("198.51.100.2", rand.Text()); c != 400 {
			t.Errorf("guess: %d", c)
		}
	}
	if c := try("198.51.100.2", old); c != 403 {
		t.Errorf("after five guesses: %d", c)
	}
	if rows, _ := f.audit.Recent(ctx, 100); len(rows) != 5 || rows[0].Outcome != "denied_token" {
		t.Errorf("audit %+v", rows)
	}
}

func TestConnectPage(t *testing.T) {
	f := setup(t)
	tok := f.Token(f.A)
	_, id, err := f.Caller(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	f.as(f.A)
	b := f.get("/connect").Body.String()
	for _, want := range []string{"claude mcp add --scope user --transport http --client-id eve-mcp eve https://eve-mcp.example.com/mcp",
		"codex mcp add eve --url https://eve-mcp.example.com/mcp --oauth-client-id eve-mcp", "/connections/" + id + "/disconnect",
		"ChatGPT", "claude.ai", ">https://eve-mcp.example.com/mcp<"} {
		if !strings.Contains(b, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(b, tok) {
		t.Error("the page shows a token")
	}
	f.as(f.B)
	if w := f.post("/connections/" + id + "/disconnect"); w.Code != 404 {
		t.Errorf("Bert: %d", w.Code)
	}
	f.as(f.A)
	if w := f.post("/connections/" + id + "/disconnect"); w.Code != http.StatusSeeOther {
		t.Errorf("Anna: %d", w.Code)
	}
	if _, _, err := f.Caller(ctx, tok); err != accounts.ErrEnded {
		t.Errorf("still connected: %v", err)
	}
}

func TestAdmin_Disconnect(t *testing.T) {
	f := setup(t)
	works := func(tok string) bool { _, _, err := f.Caller(ctx, tok); return err == nil }
	a, b := f.Token(f.A), f.Token(f.B)
	f.post("/admin/users/" + f.A.ID + "/disconnect")
	if works(a) || !works(b) {
		t.Errorf("Anna %v, Bert %v", works(a), works(b))
	}
	boss := f.Token(f.Admin)
	if w := f.post("/admin/users/" + f.Admin.ID + "/disconnect"); w.Code != http.StatusSeeOther || works(boss) {
		t.Errorf("the admin: %d", w.Code)
	}
	boss = f.Token(f.Admin)
	if w := f.post("/admin/disconnect"); w.Code != http.StatusSeeOther || works(boss) || works(b) {
		t.Errorf("everyone: %d", w.Code)
	}
}
