package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/testjwt"
)

const (
	owner = "80351110224678912" // the admin at Discord
	anna  = "1002"              // a member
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
		"DISCORD_CLIENT_ID": "1", "DISCORD_CLIENT_SECRET": "discord-s3cret-seed", "DISCORD_OWNER_ID": owner,
		"PUBLIC_MCP_URL": "https://eve-mcp.test/mcp", "DATA_DIR": t.TempDir(), "REFDATA_URL": down.URL, "DOGMA_DATA_URL": down.URL,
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

// fakeDiscord signs in whoever the end of the code names.
func fakeDiscord(t *testing.T) discord.Options {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = r.ParseForm()
			_, id, _ := strings.Cut(r.PostForm.Get("code"), ".")
			_, _ = w.Write([]byte(`{"access_token":"discord-token-seed.` + id + `"}`))
			return
		}
		_, id, _ := strings.Cut(r.Header.Get("Authorization"), ".")
		_, _ = w.Write([]byte(`{"id":"` + id + `"}`))
	}))
	t.Cleanup(srv.Close)
	return discord.Options{TokenURL: srv.URL + "/token", UserURL: srv.URL + "/me"}
}

// signIn goes through the Discord login and returns the session cookie.
func signIn(t *testing.T, addr, host, origin, discordID string, headers ...string) string {
	t.Helper()
	w, _ := do(t, "POST", addr, "/login", host, "", append(slices.Clone(headers), "Origin", origin)...)
	loc, _ := url.Parse(w.Header.Get("Location"))
	if len(w.Cookies()) == 0 {
		t.Fatalf("login: %d", w.StatusCode)
	}
	c := w.Cookies()[0]
	w, body := do(t, "GET", addr, "/login/callback?code=discord-code-seed."+discordID+"&state="+url.QueryEscape(loc.Query().Get("state")), host, "", append(slices.Clone(headers), "Cookie", c.Name+"="+c.Value)...)
	for _, c := range w.Cookies() {
		if strings.Contains(c.Name, "session") {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("no session: %d %s", w.StatusCode, body)
	return ""
}

// running is a server under test and the world around it.
type running struct {
	t             *testing.T
	cfg           config.Config
	getenv        func(string) string
	panel, public string
	stop          func()
}

// start serves with the environment e until the test ends or stop is called.
func start(t *testing.T, e map[string]string, o options) *running {
	t.Helper()
	r := &running{t: t, getenv: func(k string) string { return e[k] }}
	var err error
	if r.cfg, err = config.Load(r.getenv); err != nil {
		t.Fatal(err)
	}
	if o.logTo == nil {
		o.logTo = io.Discard
	}
	o.discord = fakeDiscord(t)
	o.cloudsURL = "http://127.0.0.1:1" // nobody there; the built-in list serves
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	o.ready = func(panel, public string) { r.panel, r.public = panel, public; close(ready) }
	go func() { done <- serve(ctx, r.cfg, o) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatal(err)
	}
	r.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(15 * time.Second):
			t.Error("no shutdown")
		}
	})
	t.Cleanup(r.stop)
	return r
}

// browser is a user's browser, signed in.
type browser struct {
	*running
	session string
}

func (r *running) browser(discordID string) browser {
	r.t.Helper()
	return browser{r, signIn(r.t, r.panel, "eve.test", "https://eve.test", discordID, fromUS("203.0.113.9")...)}
}

func (b browser) get(path string) (*http.Response, string) {
	b.t.Helper()
	return do(b.t, "GET", b.panel, path, "eve.test", "", append(fromUS("203.0.113.9"), "Cookie", b.session)...)
}

func (b browser) post(path string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	return do(b.t, "POST", b.panel, path, "eve.test", form.Encode(), append(fromUS("203.0.113.9"), "Cookie", b.session, "Origin", "https://eve.test", "Content-Type", "application/x-www-form-urlencoded")...)
}

// addCharacter signs in at EVE with a code; it returns the state used.
func (b browser) addCharacter(code string) (state string, cookie *http.Cookie) {
	b.t.Helper()
	add, _ := b.post("/characters/add", nil)
	loc, _ := url.Parse(add.Header.Get("Location"))
	state = loc.Query().Get("state")
	if len(add.Cookies()) == 0 {
		b.t.Fatalf("add: %d", add.StatusCode)
	}
	cookie = add.Cookies()[0]
	cb, body := do(b.t, "GET", b.panel, "/callback?code="+code+"&state="+state, "eve.test", "", append(fromUS("203.0.113.9"), "Cookie", b.session+"; "+cookie.Name+"="+cookie.Value)...)
	if cb.StatusCode != 303 {
		b.t.Fatalf("callback: %d %s", cb.StatusCode, body)
	}
	return state, cookie
}

// connect logs an MCP client in, the user agreeing in this browser, and
// returns the code, the access and the refresh token.
func (b browser) connect() (code, access, refresh string) {
	b.t.Helper()
	verifier := rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(verifier))
	r, body := b.post("/oauth/authorize?"+url.Values{"client_id": {"eve-mcp"}, "response_type": {"code"}, "redirect_uri": {"http://127.0.0.1:5000/callback"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(h[:])}, "code_challenge_method": {"S256"}, "resource": {"https://eve-mcp.test/mcp"}}.Encode(), url.Values{"answer": {"connect"}})
	loc, _ := url.Parse(r.Header.Get("Location"))
	if code = loc.Query().Get("code"); code == "" {
		b.t.Fatalf("connect: %d %s", r.StatusCode, body)
	}
	r, body = do(b.t, "POST", b.panel, "/oauth/token", "eve.test", url.Values{"grant_type": {"authorization_code"}, "client_id": {"eve-mcp"}, "code": {code}, "code_verifier": {verifier},
		"redirect_uri": {"http://127.0.0.1:5000/callback"}, "resource": {"https://eve-mcp.test/mcp"}}.Encode(), append(fromUS("203.0.113.9"), "Content-Type", "application/x-www-form-urlencoded")...)
	var a struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil || r.StatusCode != 200 {
		b.t.Fatalf("token: %d %s", r.StatusCode, body)
	}
	return code, a.Access, a.Refresh
}

func (b browser) newToken() string {
	b.t.Helper()
	_, access, _ := b.connect()
	return access
}

func (b browser) addAnna() {
	b.t.Helper()
	if r, body := b.post("/admin/users", url.Values{"name": {"Anna Lindqvist"}, "discord_id": {anna}}); r.StatusCode != 303 {
		b.t.Fatalf("add user: %d %s", r.StatusCode, body)
	}
}

const listCharacters = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_characters","arguments":{}}}`

// mcp asks for the characters as an MCP client does.
func (r *running) mcp(token string) (int, string) {
	r.t.Helper()
	resp, body := do(r.t, "POST", r.public, "/mcp", "eve-mcp.test", listCharacters, append(fromUS("203.0.113.9"),
		"Content-Type", "application/json", "Accept", "application/json, text/event-stream", "Authorization", "Bearer "+token)...)
	return resp.StatusCode, body
}

// fakeEVE signs in and serves the characters 7, Zed, and 8, Abe: the code and
// the refresh token end in the ID. calls counts ESI requests.
type fakeEVE struct {
	options
	calls atomic.Int64
	hang  atomic.Bool  // ESI does not answer
	gone  atomic.Int64 // requests given up while it did not
}

func newEVE(t *testing.T) *fakeEVE {
	f := &fakeEVE{}
	iss := testjwt.New(t, "k")
	names := map[string]string{"7": "Zed Marlow", "8": "Abe Norrin"}
	ssoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id := cmp.Or(r.PostForm.Get("code"), r.PostForm.Get("refresh_token"))
		id = id[len(id)-1:]
		_ = json.NewEncoder(w).Encode(map[string]any{"refresh_token": "refresh." + id, "expires_in": 1200,
			"access_token": iss.Token(map[string]any{"iss": "login.eveonline.com", "aud": []string{"cid", "EVE Online"}, "sub": "CHARACTER:EVE:" + id,
				"name": names[id], "scp": perms.Core, "exp": time.Now().Add(time.Hour).Unix()})})
	}))
	t.Cleanup(ssoSrv.Close)
	esiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if f.hang.Load() {
			select {
			case <-r.Context().Done():
				f.gone.Add(1)
			case <-time.After(8 * time.Second):
			}
			return
		}
		id := strings.Split(r.URL.Path, "/")[2]
		body := map[string]string{
			"skills":     `{"skills":[],"total_sp":10020030` + id + `}`,
			"skillqueue": `[]`,
			"attributes": `{"charisma":20,"intelligence":20,"memory":20,"perception":20,"willpower":20}`,
		}[strings.Split(r.URL.Path+"//", "/")[3]]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(cmp.Or(body, `{}`)))
	}))
	t.Cleanup(esiSrv.Close)
	f.options = options{esiBase: esiSrv.URL, sso: sso.Options{TokenURL: ssoSrv.URL, RevokeURL: ssoSrv.URL, JWKSURL: iss.Srv.URL}}
	return f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

// From the Discord login to the MCP answer, for the admin and a member.
func TestServe_TwoUsers(t *testing.T) {
	eve := newEVE(t)
	s := start(t, env(t), eve.options)
	admin := s.browser(owner)
	admin.addAnna()
	member := s.browser(anna)
	admin.addCharacter("code.7")
	member.addCharacter("code.8")
	adminToken, memberToken := admin.newToken(), member.newToken()
	for _, c := range []struct{ token, own, sp, other, otherSP string }{
		{adminToken, "Zed", "100200307", "Abe", "100200308"},
		{memberToken, "Abe", "100200308", "Zed", "100200307"},
	} {
		var code int
		var body string
		eventually(t, c.own+" synced", func() bool { code, body = s.mcp(c.token); return strings.Contains(body, c.sp) })
		if code != 200 || !strings.Contains(body, c.own) || strings.Contains(body, c.other) || strings.Contains(body, c.otherSP) {
			t.Errorf("%s: %d %s", c.own, code, body)
		}
	}
	if _, body := admin.get("/"); strings.Contains(body, "Abe") {
		t.Error("the admin's panel shows Anna's character")
	}
	if _, body := member.get("/"); strings.Contains(body, "Zed") || !strings.Contains(body, "Abe") {
		t.Error("Anna's panel is wrong")
	}
	if r, _ := admin.post("/admin/disconnect", nil); r.StatusCode != 303 {
		t.Errorf("disconnect: %d", r.StatusCode)
	}
	for _, token := range []string{adminToken, memberToken} {
		if code, body := s.mcp(token); code != 401 || strings.Contains(body, "Abe") || strings.Contains(body, "Zed") {
			t.Errorf("after disconnecting everyone: %d %s", code, body)
		}
	}
	// Nothing about anybody can be read from the files. Long texts only: a short
	// one is in so many encrypted bytes by chance.
	s.stop()
	if err := filepath.WalkDir(s.cfg.DataDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		for _, x := range []string{"Zed Marlow", "Abe Norrin", "Anna Lindqvist", owner, "100200307", "100200308", "list_characters", "203.0.113.9", "CHARACTER:EVE:7", "refresh."} {
			if bytes.Contains(b, []byte(x)) {
				t.Errorf("%s has %q in clear", filepath.Base(path), x)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCutOff_WhileServing(t *testing.T) {
	eve := newEVE(t)
	s := start(t, env(t), eve.options)
	admin := s.browser(owner)
	admin.addAnna()
	member := s.browser(anna)
	member.addCharacter("code.8")
	adminToken, memberToken := admin.newToken(), member.newToken()
	works := func() bool {
		a, _ := s.mcp(adminToken)
		m, _ := s.mcp(memberToken)
		return a == 200 && m == 200
	}
	if !works() {
		t.Fatal("MCP does not work to begin with")
	}
	var out bytes.Buffer
	if err := cutOff(nil, s.getenv, &out); err != nil || !strings.Contains(out.String(), "Let everyone back in") {
		t.Fatalf("%v %s", err, out.String())
	}
	for who, token := range map[string]string{"the admin": adminToken, "Anna": memberToken} {
		if code, _ := s.mcp(token); code != 403 {
			t.Errorf("%s: %d", who, code)
		}
	}
	if r, _ := member.get("/"); r.StatusCode != 303 {
		t.Errorf("Anna's session: %d", r.StatusCode)
	}
	if r, body := admin.get("/admin"); r.StatusCode != 200 || !strings.Contains(body, "Let everyone back in") {
		t.Errorf("the admin's panel: %d", r.StatusCode)
	}
	if r, _ := admin.post("/admin/let-in", nil); r.StatusCode != 303 {
		t.Errorf("let in: %d", r.StatusCode)
	}
	if !works() {
		t.Error("MCP does not work again")
	}
}

func TestCutOff_EndsRunningSyncs(t *testing.T) {
	eve := newEVE(t)
	s := start(t, env(t), eve.options)
	admin := s.browser(owner)
	admin.addAnna()
	member := s.browser(anna)
	eve.hang.Store(true)
	member.addCharacter("code.7")
	member.addCharacter("code.8")
	// Two from the panel and four from the sync loop: that is all it runs at a
	// time, so it is stuck and does not notice a cut-off itself.
	eventually(t, "every slot in use", func() bool { return eve.calls.Load() >= 6 })
	time.Sleep(200 * time.Millisecond)
	if err := cutOff(nil, s.getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	eventually(t, "the request given up", func() bool { return eve.gone.Load() > 0 })
	if d := time.Since(began); d > 4*time.Second {
		t.Errorf("took %v", d)
	}
}

// EVE may retire a refresh token the moment it hands out the next one, so
// stopping waits until that is stored.
func TestServe_StopKeepsTheNewRefreshToken(t *testing.T) {
	eve := newEVE(t)
	refreshing := make(chan struct{}, 10)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		token, expires := "first.7", 1
		if r.PostForm.Get("grant_type") == "refresh_token" {
			refreshing <- struct{}{}
			time.Sleep(700 * time.Millisecond)
			token, expires = "second.7", 1200
		}
		resp, err := http.PostForm(eve.sso.RevokeURL, r.PostForm)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		var tok map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&tok)
		tok["refresh_token"], tok["expires_in"] = token, expires
		_ = json.NewEncoder(w).Encode(tok)
	}))
	defer slow.Close()
	eve.sso.TokenURL = slow.URL
	s := start(t, env(t), eve.options)
	s.browser(owner).addCharacter("code.7")
	<-refreshing
	s.stop()

	users, err := accounts.Open(context.Background(), accounts.Options{Dir: s.cfg.DataDir, Key: s.cfg.SecretKey, AdminDiscordID: owner,
		Alert: func(string, map[string]string) {}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer users.Close()
	u, _, _ := users.ByDiscord(context.Background(), owner)
	sp, err := users.Space(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, err := sp.Store.GetCharacter(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if rt, err := sp.Box.Open(c.RefreshTokenEnc); err != nil || string(rt) != "second.7" {
		t.Errorf("stored %q, %v", rt, err)
	}
}

func TestCutOff_BeforeStart(t *testing.T) {
	e := env(t)
	getenv := func(k string) string { return e[k] }
	if err := cutOff([]string{"now"}, getenv, io.Discard); err == nil {
		t.Error("unknown argument accepted")
	}
	if err := cutOff(nil, getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	s := start(t, e, options{})
	admin := s.browser(owner)
	if _, body := admin.get("/admin"); !strings.Contains(body, "Let everyone back in") {
		t.Error("started without the cut-off")
	}
	if code, _ := s.mcp(admin.newToken()); code != 403 { // the admin may log in, for afterwards
		t.Errorf("MCP: %d", code)
	}
}

func TestServe_TwoListeners(t *testing.T) {
	s := start(t, env(t), options{})
	if s.panel == s.public {
		t.Fatal("one listener")
	}
	admin := s.browser(owner)
	if r, body := admin.get("/"); r.StatusCode != 200 || !strings.Contains(body, "Add character") {
		t.Errorf("panel /: %d", r.StatusCode)
	}
	us := fromUS("203.0.113.9")
	if r, _ := do(t, "GET", s.panel, "/", "eve-mcp.test", "", us...); r.StatusCode != 421 {
		t.Errorf("panel under another host: %d", r.StatusCode)
	}
	// Neither credential opens the other door.
	if r, _ := do(t, "GET", s.panel, "/", "eve.test", "", append(us, "Authorization", "Bearer "+admin.newToken())...); r.StatusCode != 303 || r.Header.Get("Location") != "/login" {
		t.Errorf("panel with an MCP token: %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", s.public, "/mcp", "eve-mcp.test", "{}", append(us, "Cookie", admin.session)...); r.StatusCode != 401 {
		t.Errorf("/mcp with the panel's session: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", s.panel, "/", "eve.test", ""); r.StatusCode != 403 {
		t.Errorf("panel from a local process: %d", r.StatusCode)
	}
	r, _ := do(t, "POST", s.public, "/mcp", "eve-mcp.test", "{}", us...)
	at, ok := strings.CutPrefix(r.Header.Get("WWW-Authenticate"), `Bearer resource_metadata="https://eve-mcp.test`)
	if r.StatusCode != 401 || !ok {
		t.Fatalf("public /mcp without a token: %d %v", r.StatusCode, r.Header)
	}
	if _, body := do(t, "GET", s.public, strings.TrimSuffix(at, `"`), "eve-mcp.test", "", us...); !strings.Contains(body, `"authorization_servers":["https://eve.test"]`) {
		t.Errorf("where to log in: %s", body)
	}
	if _, body := do(t, "GET", s.panel, "/.well-known/oauth-authorization-server", "eve.test", "", us...); !strings.Contains(body, `"token_endpoint":"https://eve.test/oauth/token"`) {
		t.Errorf("how to log in: %s", body)
	}
	for _, p := range []string{"/", "/dashboard", "/login", "/connect", "/callback", "/admin", "/admin/security", "/admin/server", "/oauth/authorize", "/.well-known/oauth-authorization-server"} {
		if r, body := do(t, "GET", s.public, p, "eve.test", "", append(us, "Cookie", admin.session)...); r.StatusCode != 404 || body != "" {
			t.Errorf("public %s: %d %q", p, r.StatusCode, body)
		}
	}
	s.stop()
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
	iss := testjwt.New(t, "k")
	access := iss.Token(map[string]any{"iss": "login.eveonline.com", "aud": []string{"cid", "EVE Online"}, "sub": "CHARACTER:EVE:7",
		"name": "Zed", "scp": perms.Core, "exp": time.Now().Add(time.Hour).Unix()})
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
	srv := start(t, e, options{logTo: logs, esiBase: esiSrv.URL, sso: sso.Options{TokenURL: ssoSrv.URL, RevokeURL: ssoSrv.URL, JWKSURL: iss.Srv.URL}})
	admin := srv.browser(owner)
	admin.addAnna()
	member := srv.browser(anna)
	state, cookie := member.addCharacter("auth-code-seed")
	// Tokens expire at once, so the background sync refreshes, fails at ESI,
	// refreshes again and finds the character revoked.
	eventually(t, "character revoked and an alert not delivered", func() bool {
		_, body := member.get("/")
		return strings.Contains(body, "Updates have stopped") && strings.Contains(logs.String(), "alert not delivered")
	})
	mcpCode, bearer, renew := member.connect()
	if code, body := srv.mcp(bearer); code != 200 || !strings.Contains(body, "Zed") {
		t.Errorf("MCP call: %d %s", code, body)
	}
	srv.mcp("guessed-token-seed")
	for _, f := range []url.Values{{"grant_type": {"refresh_token"}, "refresh_token": {renew}}, {"grant_type": {"refresh_token"}, "refresh_token": {"guessed-token-seed"}}, {"grant_type": {"authorization_code"}, "code": {mcpCode}}} {
		f.Set("client_id", "eve-mcp")
		do(t, "POST", srv.panel, "/oauth/token", "eve.test", f.Encode(), append(fromUS("203.0.113.9"), "Content-Type", "application/x-www-form-urlencoded")...)
	}
	srv.mcp(bearer) // ended by now: its code was used twice
	do(t, "GET", srv.panel, "/callback?code=auth-code-seed&state=wrong", "eve.test", "", append(fromUS("203.0.113.9"), "Cookie", member.session+"; "+cookie.Name+"="+cookie.Value)...)
	srv.stop()
	for name, s := range map[string]string{
		"access token": access, "refresh token": "refresh-token-seed", "code": "auth-code-seed", "state": state, "MCP code": mcpCode, "MCP token": bearer, "MCP refresh token": renew, "guess": "guessed-token-seed",
		"client secret": e["EVE_CLIENT_SECRET"], "discord secret": e["DISCORD_CLIENT_SECRET"], "discord token": "discord-token-seed", "discord code": "discord-code-seed", "session": strings.SplitN(member.session, "=", 2)[1], "admin's session": strings.SplitN(admin.session, "=", 2)[1], "secret key": e["EVE_MCP_SECRET_KEY"], "webhook": "webhook-credential-seed", "authorization scheme": "Bearer ey",
	} {
		if strings.Contains(logs.String(), s) {
			t.Errorf("%s in the log", name)
		}
	}
	for _, want := range []string{"listening", "sync after panel action failed", "revoked"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q, so the test drove less than it says:\n%s", want, logs)
		}
	}
}

// Ban alert (SEC-14) and audit retention (SEC-16) as wired up by serve.
func TestServe_BanAlertAndPrune(t *testing.T) {
	e := env(t)
	alerts := &syncBuffer{}
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(alerts, r.Body) }))
	defer hook.Close()
	e["ALERT_DISCORD_WEBHOOK"] = hook.URL
	cfg, err := config.Load(func(k string) string { return e[k] })
	if err != nil {
		t.Fatal(err)
	}
	st, err := accounts.OpenShared(cfg.DataDir, cfg.SecretKey)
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
	for range 5 {
		do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", append(fromUS("198.51.100.1"), "Authorization", "Bearer guess")...)
	}
	do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", "Cf-Connecting-Ip", "198.51.100.9", "Cf-Ipcountry", "NL")
	if r, _ := do(t, "POST", public, "/mcp", "eve-mcp.test", "{}", fromUS("198.51.100.1")...); r.StatusCode != 403 {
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
	for !strings.Contains(alerts.String(), "ip_banned") || !pruned() {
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

// What the admin hears: about a member, their name and never a character's.
func TestServe_AlertsAboutMembers(t *testing.T) {
	e := env(t)
	alerts := &syncBuffer{}
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(alerts, r.Body) }))
	defer hook.Close()
	e["ALERT_DISCORD_WEBHOOK"] = hook.URL
	eve := newEVE(t)
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") == "refresh_token" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		resp, err := http.PostForm(eve.sso.RevokeURL, r.PostForm)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		var tok map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&tok)
		tok["expires_in"] = 1 // so the sync refreshes
		_ = json.NewEncoder(w).Encode(tok)
	}))
	defer refused.Close()
	eve.sso.TokenURL = refused.URL
	s := start(t, e, eve.options)
	admin := s.browser(owner)
	admin.addAnna()
	member := s.browser(anna)
	member.addCharacter("code.8")
	eventually(t, "Anna told", func() bool { _, body := member.get("/"); return strings.Contains(body, "authorized again") })
	admin.addCharacter("code.7")
	eventually(t, "revoked alert with the admin's character", func() bool { return strings.Count(alerts.String(), "Zed") >= 2 })
	if n := strings.Count(alerts.String(), "character_revoked"); n != 1 {
		t.Errorf("%d alerts about revoked characters, want the admin's own only", n)
	}
	if got := alerts.String(); strings.Contains(got, "Abe") || !strings.Contains(got, "Anna") {
		t.Errorf("alerts %s", got)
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
		done <- serve(ctx, cfg, options{logTo: io.Discard, discord: fakeDiscord(t), cloudsURL: "http://127.0.0.1:1", doorPoll: 10 * time.Millisecond, ready: func(string, string) { close(ready) }})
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
	session := signIn(t, local, local, "http://"+local, owner)
	if r, body := do(t, "GET", local, "/admin/security", local, "", "Cookie", session); r.StatusCode != 200 || !strings.Contains(body, "Local door opened") {
		t.Errorf("with a login: %d", r.StatusCode)
	}
	if err := localAccess([]string{"off"}, getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	becomes(false)

	// A session ends with the door, and a door left open closes by itself.
	st, err := accounts.OpenShared(cfg.DataDir, cfg.SecretKey)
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
