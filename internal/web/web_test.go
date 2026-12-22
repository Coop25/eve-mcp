package web

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	panelHost = "eve.example.com"
	origin    = "https://" + panelHost
)

var ctx = context.Background()

type fakeSSO struct {
	exchanged []string
	revoked   []string
	id        sso.Identity
	verifyErr error
	revokeErr error
	onVerify  func()
}

func (f *fakeSSO) AuthorizeURL(state string) string {
	return "https://login.eveonline.com/v2/oauth/authorize?state=" + url.QueryEscape(state)
}
func (f *fakeSSO) Exchange(_ context.Context, code string) (sso.Tokens, error) {
	f.exchanged = append(f.exchanged, code)
	return sso.Tokens{AccessToken: "access", RefreshToken: "refresh-plain"}, nil
}
func (f *fakeSSO) Verify(context.Context, string) (sso.Identity, error) {
	if f.onVerify != nil {
		f.onVerify()
	}
	return f.id, f.verifyErr
}
func (f *fakeSSO) Revoke(_ context.Context, rt string) error {
	f.revoked = append(f.revoked, rt)
	return f.revokeErr
}

type fakeDiscord struct {
	user      discord.User
	err       error
	redirects []string
}

func (f *fakeDiscord) AuthorizeURL(state, redirect string) string {
	f.redirects = append(f.redirects, redirect)
	return "https://discord.com/oauth2/authorize?state=" + url.QueryEscape(state)
}
func (f *fakeDiscord) Identify(_ context.Context, code, redirect string) (discord.User, error) {
	f.redirects = append(f.redirects, redirect)
	return f.user, f.err
}

// fixture is a panel for an admin and the members Anna (A) and Bert (B).
type fixture struct {
	*accountstest.Fixture
	t            *testing.T
	srv          *server
	h            http.Handler
	local        bool
	session      *http.Cookie // sent by do unless nil; the admin's at first
	discord      *fakeDiscord
	sso          *fakeSSO
	lockout      *security.Lockout
	userLockouts *security.UserLockouts
	audit        *security.Audit
	bans         *security.Bans
	alerter      *security.Alerter
	synced       chan string // user ID/character ID
	forgot       []string
	logs         *bytes.Buffer
	log          *slog.Logger

	mu     sync.Mutex
	alerts []string
}

func setup(t *testing.T) *fixture { return setupPanel(t, false) }

func setupPanel(t *testing.T, local bool) *fixture {
	f := &fixture{Fixture: accountstest.New(t), t: t, local: local, synced: make(chan string, 100), logs: &bytes.Buffer{}}
	f.sso = &fakeSSO{id: sso.Identity{CharacterID: 7, Name: "Test Pilot", Scopes: sso.Scopes}}
	f.discord = &fakeDiscord{user: discord.User{ID: f.Admin.DiscordID, MFA: true}}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.alerts = append(f.alerts, b.String())
	}))
	t.Cleanup(hook.Close)
	f.log = security.NewLogger(f.logs, 0)
	f.alerter = security.NewAlerter(hook.URL, nil, f.log)
	t.Cleanup(f.alerter.Wait)
	f.build()
	f.as(f.Admin)
	return f
}

// build makes the panel, for the registry as it is now.
func (f *fixture) build() {
	f.audit = security.NewAudit(f.Shared())
	f.bans = security.NewBans(f.Shared(), f.alerter, time.Now)
	f.lockout = security.NewLockout(time.Now, nil)
	f.userLockouts = security.NewUserLockouts(time.Now, nil)
	f.srv = newServer(Deps{
		Users: f.Registry, Discord: f.discord, Local: f.local, SSO: f.sso, Log: f.log, Alerts: f.alerter, Audit: f.audit,
		Lockout: f.lockout, UserLockouts: f.userLockouts, Bans: f.bans, Now: time.Now,
		Forget: func(user string, id int64) { f.forgot = append(f.forgot, fmt.Sprint(user, "/", id)) },
		SyncNow: func(_ context.Context, sp *accounts.Space, id int64) error {
			f.synced <- fmt.Sprint(sp.UserID(), "/", id)
			return nil
		},
		PanelHost: panelHost, PublicURL: origin, PublicMCPURL: "https://eve-mcp.example.com/mcp",
	})
	f.h = f.srv.handler()
}

// as signs u in, in a new browser.
func (f *fixture) as(u accounts.User) *http.Cookie {
	f.t.Helper()
	u, ok, err := f.Get(ctx, u.ID)
	if err != nil || !ok {
		f.t.Fatal(ok, err)
	}
	f.session = &http.Cookie{Name: f.srv.sessionCookie(), Value: f.srv.sessions.start(u)}
	return f.session
}

// sent waits for the alerts under way and returns all so far.
func (f *fixture) sent() []string {
	f.alerter.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.alerts)
}

func (f *fixture) characters(u accounts.User) []store.Character {
	f.t.Helper()
	l, err := f.Of(u).Store.ListCharacters(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) waitSynced(want string) {
	f.t.Helper()
	select {
	case got := <-f.synced:
		if got != want {
			f.t.Errorf("synced %s, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		f.t.Error("SyncNow not called")
	}
}

func newRequest(method, target string, form url.Values) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	r.Host = panelHost
	r.Header.Set("Cf-Connecting-Ip", "192.0.2.1")
	r.Header.Set("Cf-Ipcountry", "US")
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
	}
	return r
}

// do sends r with the current session.
func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
	if f.local {
		r.Header.Del("Cf-Connecting-Ip")
		r.Header.Del("Cf-Ipcountry")
		if r.RemoteAddr == "192.0.2.1:1234" { // httptest's default
			r.RemoteAddr = "192.168.1.20:1234"
		}
	}
	if f.session != nil {
		r.AddCookie(f.session)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *fixture) get(target string) *httptest.ResponseRecorder {
	return f.do(newRequest("GET", target, nil))
}

func (f *fixture) post(target string, kv ...string) *httptest.ResponseRecorder {
	form := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}
	return f.do(newRequest("POST", target, form))
}

// signIn starts a sign-in and returns the state and its cookie.
func (f *fixture) signIn() (state string, cookie *http.Cookie) {
	f.t.Helper()
	w := f.post("/characters/add")
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther || loc.Host != "login.eveonline.com" || len(w.Result().Cookies()) != 1 {
		f.t.Fatalf("%d %v %v", w.Code, w.Header(), err)
	}
	return loc.Query().Get("state"), w.Result().Cookies()[0]
}

func (f *fixture) callback(state string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := newRequest("GET", "/callback?code=the-code&state="+url.QueryEscape(state), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return f.do(r)
}

func TestAdd_StateCookie(t *testing.T) {
	f := setup(t)
	s1, c := f.signIn()
	s2, _ := f.signIn()
	if len(s1) != 43+1+64 || s1 == s2 {
		t.Errorf("states %q %q: want 32 random bytes", s1, s2)
	}
	if c.Value != s1 || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/callback" || c.MaxAge != 600 {
		t.Errorf("cookie %+v", c)
	}
}

func TestCallback_RejectsBadState(t *testing.T) {
	f := setup(t)
	state, cookie := f.signIn()
	empty := *cookie
	empty.Value = ""
	for name, w := range map[string]*httptest.ResponseRecorder{
		"other state": f.callback("other", cookie),
		"no cookie":   f.callback(state, nil),
		"no state":    f.callback("", cookie),
		"both empty":  f.callback("", &empty),
	} {
		if w.Code != 400 {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}
	if l := f.characters(f.Admin); len(l) != 0 || len(f.sso.exchanged) != 0 {
		t.Errorf("stored %v, exchanged %v", l, f.sso.exchanged)
	}
}

func TestCallback_StoresCharacterSealed(t *testing.T) {
	f := setup(t)
	w := f.callback(f.signIn())
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 || c[0].Path != "/callback" {
		t.Errorf("state cookie not cleared: %v", c)
	}
	c, err := f.Of(f.Admin).Store.GetCharacter(ctx, 7)
	if err != nil || c.Name != "Test Pilot" || c.TokenStatus != store.TokenOK || c.AddedAt.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	if bytes.Contains(c.RefreshTokenEnc, []byte("refresh-plain")) {
		t.Error("refresh token stored in clear")
	}
	if rt, err := f.Of(f.Admin).Box.Open(c.RefreshTokenEnc); err != nil || string(rt) != "refresh-plain" {
		t.Errorf("opened %q, %v", rt, err)
	}
	f.waitSynced(f.Admin.ID + "/7")
	if len(f.forgot) != 1 || f.sso.exchanged[0] != "the-code" {
		t.Errorf("forgot %v exchanged %v", f.forgot, f.sso.exchanged)
	}
}

func TestCallback_MissingScopeFlagged(t *testing.T) {
	f := setup(t)
	f.sso.id.Scopes = sso.Scopes[:15]
	f.callback(f.signIn())
	if c, err := f.Of(f.Admin).Store.GetCharacter(ctx, 7); err != nil || c.TokenStatus != store.TokenMissingScopes {
		t.Errorf("%+v %v", c, err)
	}
}

func TestCallback_UnverifiedTokenStoresNothing(t *testing.T) {
	f := setup(t)
	f.sso.verifyErr = errors.New("bad signature")
	if w := f.callback(f.signIn()); w.Code != http.StatusBadGateway {
		t.Errorf("status %d", w.Code)
	}
	if l := f.characters(f.Admin); len(l) != 0 {
		t.Errorf("stored %v", l)
	}
}

func TestRemove_RevokesAndDeletes(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	f.Character(f.Admin, 8, "Abe")
	f.sso.revokeErr = errors.New("SSO down") // best effort: still removed
	if w := f.post("/characters/7/remove"); w.Code != http.StatusSeeOther {
		t.Fatalf("status %d", w.Code)
	}
	if len(f.sso.revoked) != 1 || f.sso.revoked[0] != "refresh-Zed" {
		t.Errorf("revoked %v", f.sso.revoked)
	}
	if l := f.characters(f.Admin); len(l) != 1 || l[0].ID != 8 {
		t.Errorf("left %v", l)
	}
	if len(f.forgot) != 1 || f.forgot[0] != f.Admin.ID+"/7" {
		t.Errorf("forgot %v", f.forgot)
	}
	if w := f.post("/characters/99/remove"); w.Code != 404 {
		t.Errorf("unknown character: %d", w.Code)
	}
}

func TestSyncAndLabel(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	if w := f.post("/characters/7/label", "label", "  Main\u200b  account "); w.Code != http.StatusSeeOther {
		t.Fatalf("label: %d", w.Code)
	}
	if c, _ := f.Of(f.Admin).Store.GetCharacter(ctx, 7); c.AccountLabel != "Main account" {
		t.Errorf("label %q", c.AccountLabel)
	}
	if w := f.post("/characters/7/sync"); w.Code != http.StatusSeeOther || len(f.synced) > 1 {
		t.Errorf("sync: %d", w.Code)
	}
	f.waitSynced(f.Admin.ID + "/7")
}

func TestPost_CrossOriginRejected(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	for _, bad := range []string{"https://evil.example", "null", "", "http://" + panelHost, origin + ".evil.example"} {
		for _, path := range []string{"/characters/add", "/characters/7/remove", "/connect/token", "/lockout/clear", "/bans/remove", "/admin/users", "/admin/users/" + f.A.ID + "/remove", "/admin/cut-off"} {
			r := newRequest("POST", path, nil)
			r.Header.Del("Origin")
			if bad != "" {
				r.Header.Set("Origin", bad)
			}
			if w := f.do(r); w.Code != 403 {
				t.Errorf("Origin %q on %s: %d", bad, path, w.Code)
			}
		}
	}
	if _, err := f.Of(f.Admin).Store.GetCharacter(ctx, 7); err != nil {
		t.Error("character removed cross-origin")
	}
}

func TestCharactersPage_Renders(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed <script>")
	finish := time.Now().Add(3 * time.Hour)
	c, err := f.Of(f.Admin).Store.GetCharacter(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		f.Of(f.Admin).Store.ReplaceSkills(ctx, 7, store.SkillSet{TotalSP: 12345678, UpdatedAt: time.Now()}),
		f.Of(f.Admin).Store.ReplaceQueue(ctx, 7, []store.QueueEntry{{SkillID: 1, FinishedLevel: 5, FinishDate: &finish}}, time.Now()),
		f.Of(f.Admin).Store.SetAffiliation(ctx, 7, 1, 2, "Some Corp", "Some Alliance"),
		f.Of(f.Admin).Store.ChangeTokenStatus(ctx, 7, c.RefreshTokenEnc, store.TokenOK, store.TokenRevoked),
		f.Of(f.Admin).Store.PutSyncState(ctx, store.SyncState{CharacterID: 7, Endpoint: "skillqueue", LastError: "esi: HTTP 503"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	w := f.get("/")
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "<script>") {
		t.Fatalf("%d, name escaped: %v", w.Code, !strings.Contains(body, "<script>"))
	}
	for _, want := range []string{"Zed &lt;script&gt;", "Add character", "12,345,678", "Some Corp", "Some Alliance", "Re-authorize", "skillqueue", "esi: HTTP 503",
		"https://images.evetech.net/characters/7/portrait?size=64", finish.UTC().Format("2006-01-02 15:04"), "Log in with a different account"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if w := f.get("/nope"); w.Code != 404 {
		t.Errorf("/nope: %d", w.Code)
	}
}

func TestToken_ShownOnce(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	page := f.get("/connect").Body.String()
	for _, want := range []string{"https://eve-mcp.example.com/mcp", "EVE_MCP_TOKEN", "EVE_CF_ID", "EVE_CF_SECRET", "You have no token yet"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	token := func() string {
		t.Helper()
		w := f.post("/connect/token")
		_, rest, ok := strings.Cut(w.Body.String(), `<code class="token">`)
		if w.Code != 200 || !ok || len(rest) < 64 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
		return rest[:64]
	}
	first := token()
	if !accounts.TokenMatches(f.User("1002"), first) {
		t.Error("the token shown is not the user's")
	}
	second := token()
	if u := f.User("1002"); first == second || accounts.TokenMatches(u, first) || !accounts.TokenMatches(u, second) {
		t.Error("the old token was not replaced")
	}
	for _, p := range []string{"/connect", "/", "/activity"} {
		if b := f.get(p).Body.String(); strings.Contains(b, first) || strings.Contains(b, second) {
			t.Errorf("%s shows the token again", p)
		}
	}
	if all := strings.Join(f.sent(), "") + f.logs.String(); strings.Contains(all, first) || strings.Contains(all, second) {
		t.Error("token in an alert or the log")
	}
	if f.User("1003").TokenHash != nil || f.User("1001").TokenHash != nil {
		t.Error("somebody else got a token")
	}
}

func TestAuditPageAndLockoutBanner(t *testing.T) {
	f := setup(t)
	if err := f.audit.Record(ctx, security.AuditEntry{At: time.Now(), Listener: "public", AccessName: "abc.access", SourceIP: "203.0.113.9", Country: "NL", Tool: "can_fly", Outcome: "ok", Args: `{"target":"<b>"}`, ResponseBytes: 4321}); err != nil {
		t.Fatal(err)
	}
	body := f.get("/audit").Body.String()
	for _, want := range []string{"203.0.113.9", "NL", "can_fly", "abc.access", "4321", "&lt;b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("audit page lacks %q", want)
		}
	}
	if strings.Contains(body, "/lockout/clear") {
		t.Error("lockout banner without a lockout")
	}
	for range 5 {
		f.lockout.Fail()
	}
	if !strings.Contains(f.get("/").Body.String(), "/lockout/clear") {
		t.Error("no lockout banner")
	}
	if w := f.post("/lockout/clear"); w.Code != http.StatusSeeOther {
		t.Errorf("clear: %d", w.Code)
	}
	if locked, _ := f.lockout.Locked(); locked {
		t.Error("still locked")
	}
}

var everyPath = []string{"/", "/connect", "/activity", "/admin", "/audit", "/login", "/callback", "/static/style.css", "/nope"}

func TestPanel_OnlyFromTheUS(t *testing.T) {
	f := setup(t)
	for country, banned := range map[string]int{"": 0, "XX": 0, "NL": 1} {
		r := newRequest("GET", "/", nil)
		r.Header.Set("Cf-Ipcountry", country)
		if w := f.do(r); w.Code != 403 { // even the admin
			t.Errorf("country %q: %d", country, w.Code)
		}
		if bans, _ := f.bans.List(ctx); banned == 1 && (len(bans) != 1 || bans[0].Country != "NL") {
			t.Errorf("country %q: bans %+v", country, bans)
		}
	}
	r := newRequest("GET", "/", nil)
	r.Header.Del("Cf-Connecting-Ip")
	if w := f.do(r); w.Code != 403 {
		t.Errorf("no address: %d", w.Code)
	}
}

func TestPanel_HostCheck(t *testing.T) {
	f := setup(t)
	for _, h := range []string{"evil.example", "192.0.2.1", "eve-mcp.example.com", panelHost + ":8090", ""} {
		for _, p := range everyPath {
			r := newRequest("GET", p, nil)
			r.Host = h
			if w := f.do(r); w.Code != http.StatusMisdirectedRequest {
				t.Errorf("Host %q on %s: %d", h, p, w.Code)
			}
		}
	}
}

func TestPanel_SecurityHeaders(t *testing.T) {
	f := setup(t)
	denied := newRequest("GET", "/", nil)
	denied.Host = "evil.example"
	for _, w := range []*httptest.ResponseRecorder{f.get("/"), f.get("/nope"), f.do(denied)} {
		for k, want := range map[string]string{
			"Content-Security-Policy":   "default-src 'self'; img-src 'self' https://images.evetech.net; frame-ancestors 'none'",
			"X-Content-Type-Options":    "nosniff",
			"Referrer-Policy":           "no-referrer",
			"Strict-Transport-Security": "max-age=31536000",
			"Cache-Control":             "no-store",
		} {
			if got := w.Header().Get(k); got != want {
				t.Errorf("%d: %s = %q", w.Code, k, got)
			}
		}
	}
}

// Whoever is in the panel, the admin hears about it (SEC-14, SEC-16).
func TestPanelActions_AlertedAndAudited(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 8, "Old Pilot")
	state, cookie := f.signIn()
	bert := "/admin/users/" + f.B.ID
	for _, c := range []struct {
		kind, detail string
		do           func() *httptest.ResponseRecorder
	}{
		{"token_created", "", func() *httptest.ResponseRecorder { return f.post("/connect/token") }},
		{"character_added", "Test Pilot", func() *httptest.ResponseRecorder { return f.callback(state, cookie) }},
		{"character_removed", "Old Pilot", func() *httptest.ResponseRecorder { return f.post("/characters/8/remove") }},
		{"lockout_cleared", "", func() *httptest.ResponseRecorder { return f.post("/lockout/clear") }},
		{"ip_unbanned", "203.0.113.9", func() *httptest.ResponseRecorder { return f.post("/bans/remove", "addr", "203.0.113.9") }},
		{"user_added", "Cleo", func() *httptest.ResponseRecorder {
			return f.post("/admin/users", "name", "Cleo", "discord_id", "1004", "client_id", "c.access")
		}},
		{"user_suspended", "Bert", func() *httptest.ResponseRecorder { return f.post(bert + "/suspend") }},
		{"user_restored", "Bert", func() *httptest.ResponseRecorder { return f.post(bert + "/restore") }},
		{"user_edited", "Bert", func() *httptest.ResponseRecorder {
			return f.post(bert+"/edit", "name", "Bert", "discord_id", "1005", "client_id", "b.access")
		}},
		{"user_removed", "Bert", func() *httptest.ResponseRecorder { return f.post(bert+"/remove", "confirm", "Bert") }},
		{"cut_off", "", func() *httptest.ResponseRecorder { return f.post("/admin/cut-off") }},
		{"let_back_in", "", func() *httptest.ResponseRecorder { return f.post("/admin/let-in") }},
	} {
		before := len(f.sent())
		if w := c.do(); w.Code != 200 && w.Code != 303 {
			t.Errorf("%s: status %d %s", c.kind, w.Code, w.Body)
		}
		got := f.sent()[before:]
		if len(got) != 1 || !strings.Contains(got[0], c.kind) || !strings.Contains(got[0], "192.0.2.1") || !strings.Contains(got[0], c.detail) {
			t.Errorf("%s: alerts %v", c.kind, got)
		}
		rows, _ := f.audit.Recent(ctx, 1)
		if len(rows) != 1 || rows[0].Tool != "("+c.kind+")" || rows[0].Listener != "panel" || rows[0].SourceIP != "192.0.2.1" || rows[0].Args != c.detail || rows[0].UserID != f.Admin.ID || rows[0].Country != "US" {
			t.Errorf("%s: audit %+v", c.kind, rows)
		}
	}
}

func TestToken_NotMadeWithoutAuditRow(t *testing.T) {
	f := setup(t)
	db, err := sql.Open("sqlite", accounts.SharedPath(f.Options.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatal(err)
	}
	if w := f.post("/connect/token"); w.Code != 500 || f.User("1001").TokenHash != nil {
		t.Errorf("status %d", w.Code)
	}
}

func TestAuditPage_BansCanBeLifted(t *testing.T) {
	f := setup(t)
	ip := netip.MustParseAddr("198.51.100.7")
	if v, err := f.bans.Admit(ctx, ip, "NL"); v != security.NewlyBanned || err != nil {
		t.Fatal(v, err)
	}
	body := f.get("/audit").Body.String()
	for _, want := range []string{"198.51.100.7", "country NL", "/bans/remove"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if w := f.post("/bans/remove", "addr", "198.51.100.7"); w.Code != http.StatusSeeOther {
		t.Errorf("status %d", w.Code)
	}
	if v, _ := f.bans.Admit(ctx, ip, "US"); v != security.Admitted {
		t.Errorf("still banned: %v", v)
	}
}

func TestLogin_NoSessionNoPage(t *testing.T) {
	for _, local := range []bool{false, true} {
		f := setupPanel(t, local)
		for _, session := range []*http.Cookie{nil, {Name: f.srv.sessionCookie(), Value: "guess"}, {Name: f.srv.sessionCookie()}} {
			f.session = session
			for _, rt := range f.srv.routes() {
				if rt.anyone != nil {
					continue
				}
				method, path, _ := strings.Cut(rt.pattern, " ")
				path = strings.NewReplacer("{$}", "", "{id}", f.A.ID).Replace(path)
				if w := f.do(newRequest(method, path, nil)); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
					t.Errorf("local %v: %s: %d", local, rt.pattern, w.Code)
				}
			}
			if w := f.get("/nope"); w.Code != http.StatusSeeOther {
				t.Errorf("/nope: %d", w.Code)
			}
			for _, p := range []string{"/login", "/static/style.css"} {
				if w := f.get(p); w.Code != 200 {
					t.Errorf("%s: %d", p, w.Code)
				}
			}
		}
		// Looking around is not a failed sign-in.
		if bans, _ := f.bans.List(ctx); len(bans) != 0 {
			t.Errorf("bans %+v", bans)
		}
	}
}

func cookieNamed(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if strings.Contains(c.Name, name) && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

func (f *fixture) discordLogin(state string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := newRequest("GET", "/login/callback?code=c&state="+url.QueryEscape(state), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return f.do(r)
}

func (f *fixture) startLogin() (string, *http.Cookie) {
	f.t.Helper()
	w := f.post("/login")
	loc, _ := url.Parse(w.Header().Get("Location"))
	c := cookieNamed(w, "login")
	if w.Code != http.StatusSeeOther || loc.Host != "discord.com" || c == nil {
		f.t.Fatalf("%d %v", w.Code, w.Header())
	}
	return loc.Query().Get("state"), c
}

func TestLogin_UserGetsASession(t *testing.T) {
	for _, local := range []bool{false, true} {
		f := setupPanel(t, local)
		f.session = nil
		state, c := f.startLogin()
		w := f.discordLogin(state, c)
		s := cookieNamed(w, "session")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || s == nil {
			t.Fatalf("local %v: %d %v", local, w.Code, w.Header())
		}
		// The local door is plain HTTP, where a Secure cookie would not work.
		if !s.HttpOnly || s.Secure == local || c.Secure == local || s.SameSite != http.SameSiteLaxMode || strings.HasPrefix(s.Name, "__Host-") == local {
			t.Errorf("local %v: cookies %+v %+v", local, s, c)
		}
		for _, r := range f.discord.redirects {
			if r != origin+"/login/callback" {
				t.Errorf("redirect %q", r)
			}
		}
		if got := f.sent(); len(got) != 1 || !strings.Contains(got[0], "panel_login") || !strings.Contains(got[0], "Admin") {
			t.Errorf("alerts %v", got)
		}
		f.session = s
		if w := f.get("/"); w.Code != 200 {
			t.Errorf("with the session: %d", w.Code)
		}
		if w := f.post("/logout"); w.Code != http.StatusSeeOther {
			t.Errorf("logout: %d", w.Code)
		}
		if w := f.get("/"); w.Code != http.StatusSeeOther {
			t.Errorf("session outlived the logout: %d", w.Code)
		}
	}
}

func TestLogin_Refused(t *testing.T) {
	f := setup(t)
	f.session = nil
	state, c := f.startLogin()
	for name, try := range map[string]func() *httptest.ResponseRecorder{
		"wrong state": func() *httptest.ResponseRecorder { return f.discordLogin("other", c) },
		"no cookie":   func() *httptest.ResponseRecorder { return f.discordLogin(state, nil) },
		"no state":    func() *httptest.ResponseRecorder { return f.discordLogin("", &http.Cookie{Name: c.Name}) },
	} {
		if w := try(); w.Code != 400 || cookieNamed(w, "session") != nil {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// Only a stranger or a made-up code counts towards a ban.
func TestLogin_WhoIsRefused(t *testing.T) {
	anna := discord.User{ID: "1002", MFA: true}
	for _, c := range []struct {
		name    string
		prepare func(f *fixture) error
		user    discord.User
		err     error
		code    int
		text    string
		outcome string
		counts  bool
	}{
		{"unknown", nil, discord.User{ID: "111111111111111111", MFA: true}, nil, 403, "This Discord account may not use the panel.", "denied_discord", true},
		{"rejected code", nil, discord.User{}, discord.ErrRejected, 403, "Discord did not accept", "denied_discord_code", true},
		{"outage", nil, discord.User{}, errors.New("discord is down"), 502, "Discord sign-in failed", "", false},
		{"no 2FA", nil, discord.User{ID: "1002"}, nil, 403, "Turn on two-factor authentication in Discord, then sign in again.", "denied_no_2fa", false},
		{"admin without 2FA", nil, discord.User{ID: "1001"}, nil, 403, "Turn on two-factor", "denied_no_2fa", false},
		{"suspended", func(f *fixture) error { return f.Suspend(ctx, f.A.ID) }, anna, nil, 403, "This account is suspended.", "denied_stopped", false},
		{"cut off", func(f *fixture) error { return f.CutOff(ctx, true) }, anna, nil, 403, "Access is paused", "denied_stopped", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			f.session = nil
			if c.prepare != nil {
				if err := c.prepare(f); err != nil {
					t.Fatal(err)
				}
			}
			f.discord.user, f.discord.err = c.user, c.err
			state, cookie := f.startLogin()
			for range 5 {
				w := f.discordLogin(state, cookie)
				if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) || cookieNamed(w, "session") != nil {
					t.Fatalf("%d %q", w.Code, w.Body)
				}
			}
			bans, _ := f.bans.List(ctx)
			if (len(bans) == 1) != c.counts {
				t.Errorf("bans %+v", bans)
			}
			rows, _ := f.audit.Recent(ctx, 10)
			if c.outcome == "" && len(rows) != 0 || c.outcome != "" && (len(rows) != 5 || rows[0].Outcome != c.outcome) {
				t.Errorf("audit %+v", rows)
			}
			if got := strings.Join(f.sent(), ""); strings.Contains(got, "panel_login_denied") != c.counts {
				t.Errorf("alerts %v", got)
			}
		})
	}
}

func TestSessions_Expire(t *testing.T) {
	now := time.Now()
	s := newSessions(func() time.Time { return now })
	valid := func(v string) bool { _, ok := s.get(v); return ok }
	v := s.start(accounts.User{ID: "x"})
	if !valid(v) || valid("") || valid(v+"x") {
		t.Error("validity")
	}
	now = now.Add(sessionLifetime)
	if valid(v) {
		t.Error("never expires")
	}
}

// The local door is plain HTTP on the LAN: nothing secret goes through it.
func TestLocalDoor_Limits(t *testing.T) {
	f := setupPanel(t, true)
	f.Character(f.Admin, 7, "Zed")
	bert := "/admin/users/" + f.B.ID
	for _, p := range []string{"/connect/token", "/characters/add", "/admin/users", bert + "/edit", bert + "/remove"} {
		w := f.post(p, "confirm", "Bert", "name", "New", "discord_id", "1009", "client_id", "n.access")
		if w.Code != 404 && w.Code != 405 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := f.get("/callback"); w.Code != 404 {
		t.Errorf("/callback: %d", w.Code)
	}
	if l, _ := f.List(ctx); len(l) != 3 || f.User("1003").Name != "Bert" || f.User("1001").TokenHash != nil {
		t.Errorf("changed: %+v", l)
	}
	for _, p := range []string{"/", "/connect", "/admin"} {
		b := f.get(p).Body.String()
		for _, action := range []string{"/connect/token", "/characters/add", `action="/admin/users"`, "/edit", "/admin/users/" + f.B.ID + "/remove"} {
			if strings.Contains(b, action) {
				t.Errorf("%s offers %s, which does not work", p, action)
			}
		}
	}
	for _, p := range []string{bert + "/suspend", bert + "/restore", "/admin/cut-off", "/admin/let-in"} {
		if w := f.post(p); w.Code != http.StatusSeeOther {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if rows, _ := f.audit.Recent(ctx, 1); rows[0].Listener != "local" || rows[0].SourceIP != "192.168.1.20" {
		t.Errorf("audit %+v", rows)
	}
	for name, edit := range map[string]func(*http.Request){
		"internet address": func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1" },
		"forwarded":        func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1"; r.Header.Set("X-Forwarded-For", "192.168.1.20") },
		"junk address":     func(r *http.Request) { r.RemoteAddr = "@" },
		"via cloudflare":   func(r *http.Request) { r.Header.Set("Cf-Ray", "x") },
	} {
		r := newRequest("GET", "/", nil)
		edit(r)
		if w := f.do(r); w.Code != 403 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}
