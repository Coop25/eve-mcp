package oauth_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/oauth"
)

const (
	issuer   = "https://eve.example"
	resource = "https://eve-mcp.example/mcp"
	redirect = "http://127.0.0.1:62461/callback"
)

type rig struct {
	*oauth.Server
	f      *accountstest.Fixture
	t      *testing.T
	now    time.Time
	forged int
}

func newRig(t *testing.T) *rig {
	g := &rig{f: accountstest.New(t), t: t, now: time.Now()}
	g.Server = &oauth.Server{Users: g.f.Registry, Issuer: issuer, Resource: resource, Now: func() time.Time { return g.now },
		Log: slog.New(slog.DiscardHandler), Forged: func(*http.Request) { g.forged++ }}
	return g
}

func ask(verifier string) url.Values {
	h := sha256.Sum256([]byte(verifier))
	return url.Values{"client_id": {"eve-mcp"}, "response_type": {"code"}, "redirect_uri": {redirect}, "state": {"st"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(h[:])}, "code_challenge_method": {"S256"}, "resource": {resource}}
}

// code lets u agree and returns the form that redeems the code.
func (g *rig) code(u accounts.User) url.Values {
	g.t.Helper()
	v := rand.Text() + rand.Text()
	r, err := g.Parse(ask(v))
	if err != nil {
		g.t.Fatal(err)
	}
	loc, err := url.Parse(g.Grant(g.f.User(u.DiscordID), r))
	if err != nil {
		g.t.Fatal(err)
	}
	q := loc.Query()
	if !strings.HasPrefix(loc.String(), redirect+"?") || q.Get("state") != "st" || q.Get("iss") != issuer || q.Get("code") == "" {
		g.t.Fatalf("sent to %s", loc)
	}
	return url.Values{"grant_type": {"authorization_code"}, "client_id": {"eve-mcp"}, "code": q["code"], "code_verifier": {v}, "redirect_uri": {redirect}, "resource": {resource}}
}

type answer struct {
	Status  int
	Error   string `json:"error"`
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Expires int    `json:"expires_in"`
}

func post(h http.HandlerFunc, form url.Values, header ...string) answer {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if len(header) == 2 {
		r.Header.Set(header[0], header[1])
	}
	w := httptest.NewRecorder()
	h(w, r)
	a := answer{Status: w.Code}
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return a
}

func (g *rig) who(access string) string {
	u, _, err := g.f.Caller(context.Background(), access)
	if err != nil {
		return err.Error()
	}
	return u.Name
}

func TestParse(t *testing.T) {
	g := newRig(t)
	ok := ask("v")
	for _, uri := range []string{redirect, "http://localhost:3118/callback", "http://localhost:1/callback", "http://127.0.0.1:65535/callback"} {
		q := ask("v")
		q.Set("redirect_uri", uri)
		if r, err := g.Parse(q); err != nil || r.RedirectURI != uri || r.State != "st" || r.Challenge != ok.Get("code_challenge") {
			t.Errorf("%s: %+v %v", uri, r, err)
		}
	}
	for _, uri := range []string{"", "https://evil.example/callback", "http://evil.example:80/callback", "http://localhost.evil.example:80/callback",
		"http://localhost:80@evil.example/callback", "http://localhost/callback", "http://localhost:0/callback", "http://localhost:65536/callback", "http://localhost:80/callback/../x",
		"http://localhost:80/callback?x=1", "http://localhost:80/callback#x", "http://localhost:80/", "https://localhost:80/callback", "http://[::1]:80/callback",
		"http://127.0.0.2:80/callback", "HTTP://localhost:80/callback", "http://localhost:80/callback\n", " http://localhost:80/callback", "eve://localhost:80/callback", "http://0.0.0.0:80/callback"} {
		q := ask("v")
		q.Set("redirect_uri", uri)
		if _, err := g.Parse(q); err == nil {
			t.Errorf("accepted %q", uri)
		}
	}
	for name, v := range map[string]string{"client_id": "other", "response_type": "token", "code_challenge_method": "plain", "code_challenge": "short", "resource": "https://other.example/mcp", "state": strings.Repeat("x", 2000)} {
		for _, v := range []string{v, ""} {
			if name == "state" && v == "" {
				continue // is optional
			}
			q := ask("v")
			q.Set(name, v)
			if _, err := g.Parse(q); err == nil {
				t.Errorf("accepted %s=%q", name, v)
			}
		}
		q := ask("v")
		q.Add(name, q.Get(name))
		if _, err := g.Parse(q); err == nil {
			t.Errorf("accepted %s twice", name)
		}
	}
}

const (
	chatGPT         = "https://chatgpt.com/oauth/client.json"
	chatGPTRedirect = "https://chatgpt.com/connector_platform_oauth_redirect"
	claude          = "https://claude.ai/oauth/mcp-oauth-client-metadata"
	claudeRedirect  = "https://claude.ai/api/mcp/auth_callback"
)

// Each client's logins go to its own address and to no other's (SEC-80).
func TestParse_ClientsOnTheWeb(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct{ id, redirect, name string }{
		{"eve-mcp", redirect, ""}, {chatGPT, chatGPTRedirect, "ChatGPT"}, {claude, claudeRedirect, "Claude"},
	} {
		for _, uri := range []string{redirect, chatGPTRedirect, claudeRedirect, chatGPTRedirect + "/", chatGPTRedirect + "?x=1", "https://chatgpt.com/", "https://claude.ai.evil.example/api/mcp/auth_callback", "http://claude.ai/api/mcp/auth_callback", ""} {
			q := ask("v")
			q.Set("client_id", c.id)
			q.Set("redirect_uri", uri)
			r, err := g.Parse(q)
			if (err == nil) != (uri == c.redirect) {
				t.Errorf("%s to %q: %v", c.id, uri, err)
			}
			if err == nil && r.WebClient() != c.name {
				t.Errorf("%s is called %q", c.id, r.WebClient())
			}
		}
	}
}

func TestToken_ClientsOnTheWeb(t *testing.T) {
	g := newRig(t)
	for id, uri := range map[string]string{chatGPT: chatGPTRedirect, claude: claudeRedirect} {
		code := func() url.Values {
			v := rand.Text() + rand.Text()
			q := ask(v)
			q.Set("client_id", id)
			q.Set("redirect_uri", uri)
			r, err := g.Parse(q)
			if err != nil {
				t.Fatal(err)
			}
			loc, _ := url.Parse(g.Grant(g.f.User(g.f.A.DiscordID), r))
			if !strings.HasPrefix(loc.String(), uri+"?") || loc.Query().Get("iss") != issuer {
				t.Fatalf("sent to %s", loc)
			}
			return url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": loc.Query()["code"], "code_verifier": {v}, "redirect_uri": {uri}, "resource": {resource}}
		}
		a := post(g.Token, code())
		if a.Status != 200 || g.who(a.Access) != "Anna" {
			t.Fatalf("%s: %+v", id, a)
		}
		for _, other := range []string{"eve-mcp", chatGPT, claude} { // a login belongs to one client
			if other == id {
				continue
			}
			if b := post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {other}, "refresh_token": {a.Refresh}}); b.Error != "invalid_grant" {
				t.Errorf("%s renews the login of %s: %+v", other, id, b)
			}
			post(g.Revoke, url.Values{"client_id": {other}, "token": {a.Refresh}})
			if g.who(a.Access) != "Anna" {
				t.Fatalf("%s ended the login of %s", other, id)
			}
		}
		if g.forged != 0 {
			t.Errorf("%d counted as forged", g.forged)
		}
		if a = post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {id}, "refresh_token": {a.Refresh}}); a.Status != 200 {
			t.Errorf("%s renews: %+v", id, a)
		}
		if r := post(g.Revoke, url.Values{"client_id": {id}, "token": {a.Refresh}}); r.Status != 200 {
			t.Errorf("%s logs out: %+v", id, r)
		}
		f := code()
		f.Set("client_id", "eve-mcp")
		if a := post(g.Token, f); a.Error != "invalid_grant" {
			t.Errorf("another client with the code of %s: %+v", id, a)
		}
	}
}

// What ChatGPT and Claude look for before they use their own client IDs.
func TestMetadata(t *testing.T) {
	g := newRig(t)
	w := httptest.NewRecorder()
	g.Metadata(w, nil)
	for _, want := range []string{`"issuer":"` + issuer + `"`, `"client_id_metadata_document_supported":true`, `"token_endpoint_auth_methods_supported":["none"]`,
		`"authorization_response_iss_parameter_supported":true`, `"code_challenge_methods_supported":["S256"]`, `"scopes_supported":["offline_access"]`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("no %s in %s", want, w.Body)
		}
	}
}

func TestToken_CodeAndRenewal(t *testing.T) {
	g := newRig(t)
	a := post(g.Token, g.code(g.f.A))
	if a.Status != 200 || a.Type != "Bearer" || a.Expires != 8*3600 || g.who(a.Access) != "Anna" {
		t.Fatalf("%+v", a)
	}
	for _, res := range []string{resource, ""} {
		b := post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {"eve-mcp"}, "refresh_token": {a.Refresh}, "resource": {res}})
		if b.Status != 200 || b.Refresh == a.Refresh || g.who(b.Access) != "Anna" {
			t.Fatalf("%+v", b)
		}
		a = b
	}
	if b := post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {"eve-mcp"}, "refresh_token": {a.Refresh}, "resource": {"https://x.example"}}); b.Error != "invalid_target" {
		t.Errorf("another resource: %+v", b)
	}
	if g.forged != 0 {
		t.Errorf("%d counted as forged", g.forged)
	}
}

func TestToken_BadCode(t *testing.T) {
	g := newRig(t)
	for name, change := range map[string]func(url.Values){
		"another verifier": func(f url.Values) { f.Set("code_verifier", rand.Text()+rand.Text()) },
		"no verifier":      func(f url.Values) { f.Del("code_verifier") },
		"another redirect": func(f url.Values) { f.Set("redirect_uri", "http://localhost:1/callback") },
		"another resource": func(f url.Values) { f.Set("resource", "https://x.example/mcp") },
		"no resource":      func(f url.Values) { f.Del("resource") },
		"too late":         func(url.Values) { g.now = g.now.Add(time.Minute) },
		"never granted":    func(f url.Values) { f.Set("code", g.f.NewCode()) },
	} {
		f := g.code(g.f.A)
		good := url.Values{}
		for k, v := range f {
			good[k] = v
		}
		change(f)
		if a := post(g.Token, f); a.Status != 400 || a.Error != "invalid_grant" || a.Access != "" {
			t.Errorf("%s: %+v", name, a)
		}
		if name == "never granted" {
			continue
		}
		if a := post(g.Token, good); a.Status != 400 { // one try only
			t.Errorf("%s, then right: %+v", name, a)
		}
	}
	if g.forged != 0 {
		t.Errorf("%d counted as forged", g.forged)
	}
	f := g.code(g.f.A)
	f.Set("code", "guess")
	post(g.Token, f)
	post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {"eve-mcp"}, "refresh_token": {"guess"}})
	post(g.Revoke, url.Values{"client_id": {"eve-mcp"}, "token": {"guess"}})
	if g.forged != 3 {
		t.Errorf("%d of 3 guesses counted", g.forged)
	}
}

func TestToken_CodeUsedTwiceEndsTheConnection(t *testing.T) {
	g := newRig(t)
	f := g.code(g.f.A)
	a := post(g.Token, f)
	if b := post(g.Token, f); b.Error != "invalid_grant" {
		t.Errorf("%+v", b)
	}
	if got := g.who(a.Access); got != accounts.ErrEnded.Error() {
		t.Errorf("the first one: %s", got)
	}
	// At the same moment: at most one gets tokens, and they are no good.
	for range 20 {
		f := g.code(g.f.B)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { post(g.Token, f) })
		}
		wg.Wait()
	}
	if l, err := g.f.Of(g.f.B).Connections(context.Background()); err != nil || len(l) != 0 {
		t.Errorf("%d connections left, %v", len(l), err)
	}
}

func TestToken_DisconnectedMeanwhile(t *testing.T) {
	g := newRig(t)
	for name, stop := range map[string]func() error{
		"disconnected":     func() error { return g.f.Disconnect(context.Background(), g.f.A.ID) },
		"all disconnected": func() error { return g.f.DisconnectAll(context.Background()) },
		"cut off":          func() error { return g.f.CutOff(context.Background(), true) },
	} {
		f := g.code(g.f.A)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if a := post(g.Token, f); a.Error != "invalid_grant" {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestToken_WhoMayAsk(t *testing.T) {
	g := newRig(t)
	if a := post(g.Token, g.code(g.f.A), "Origin", "https://evil.example"); a.Status != 403 {
		t.Errorf("a web page: %+v", a)
	}
	f := g.code(g.f.A)
	f.Set("client_id", "other")
	if a := post(g.Token, f); a.Error != "invalid_client" {
		t.Errorf("%+v", a)
	}
	f.Set("client_id", "eve-mcp")
	f.Set("grant_type", "password")
	if a := post(g.Token, f); a.Error != "unsupported_grant_type" {
		t.Errorf("%+v", a)
	}
	a := post(g.Token, g.code(g.f.A))
	if err := g.f.Suspend(context.Background(), g.f.A.ID); err != nil {
		t.Fatal(err)
	}
	if b := post(g.Token, url.Values{"grant_type": {"refresh_token"}, "client_id": {"eve-mcp"}, "refresh_token": {a.Refresh}}); b.Status != 503 {
		t.Errorf("suspended: %+v", b)
	}
}

func TestRevoke(t *testing.T) {
	g := newRig(t)
	a := post(g.Token, g.code(g.f.A))
	if r := post(g.Revoke, url.Values{"client_id": {"eve-mcp"}, "token": {a.Refresh}}); r.Status != 200 {
		t.Errorf("%+v", r)
	}
	if got := g.who(a.Access); got != accounts.ErrEnded.Error() {
		t.Error(got)
	}
}

func TestDeny(t *testing.T) {
	g := newRig(t)
	r, err := g.Parse(ask("v"))
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := url.Parse(g.Deny(r)); u.Query().Get("error") != "access_denied" || u.Query().Get("state") != "st" || u.Query().Get("code") != "" {
		t.Error(u)
	}
}

func TestResource(t *testing.T) {
	m, err := oauth.NewResource(resource, issuer)
	if err != nil || m.Path != "/.well-known/oauth-protected-resource/mcp" ||
		m.Header != `Bearer resource_metadata="https://eve-mcp.example/.well-known/oauth-protected-resource/mcp"` {
		t.Fatalf("%+v %v", m, err)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, nil)
	if b := w.Body.String(); !strings.Contains(b, `"resource":"`+resource+`"`) || !strings.Contains(b, `"authorization_servers":["`+issuer+`"]`) {
		t.Error(b)
	}
}
