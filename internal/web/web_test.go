package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/testjwt"
)

const (
	panelHost = "eve.example.com"
	origin    = "https://" + panelHost

	ownerEmail = "me@example.com"
	assertion  = "Cf-Access-Jwt-Assertion"
)

var ctx = context.Background()

type fakeSSO struct {
	exchanged []string
	revoked   []string
	id        sso.Identity
	verifyErr error
	revokeErr error
}

func (f *fakeSSO) AuthorizeURL(state string) string {
	return "https://login.eveonline.com/v2/oauth/authorize?state=" + url.QueryEscape(state)
}
func (f *fakeSSO) Exchange(_ context.Context, code string) (sso.Tokens, error) {
	f.exchanged = append(f.exchanged, code)
	return sso.Tokens{AccessToken: "access", RefreshToken: "refresh-plain"}, nil
}
func (f *fakeSSO) Verify(context.Context, string) (sso.Identity, error) { return f.id, f.verifyErr }
func (f *fakeSSO) Revoke(_ context.Context, rt string) error {
	f.revoked = append(f.revoked, rt)
	return f.revokeErr
}

const discordOwner = "80351110224678912"

type fakeDiscord struct {
	user      string
	err       error
	redirects []string
}

func (f *fakeDiscord) AuthorizeURL(state, redirect string) string {
	f.redirects = append(f.redirects, redirect)
	return "https://discord.com/oauth2/authorize?state=" + url.QueryEscape(state)
}
func (f *fakeDiscord) UserID(_ context.Context, code, redirect string) (string, error) {
	f.redirects = append(f.redirects, redirect)
	return f.user, f.err
}

type fixture struct {
	discord *fakeDiscord
	local   bool
	session *http.Cookie // sent by do unless nil
	t       *testing.T
	st      *store.Store
	dbPath  string
	box     *secret.Box
	sso     *fakeSSO
	h       http.Handler
	lockout *security.Lockout
	audit   *security.Audit
	bans    *security.Bans
	alerter *security.Alerter
	alerts  *[]string
	synced  chan int64
	forgot  []int64
	logs    *bytes.Buffer
	iss     *testjwt.Issuer
}

type toIssuer string

func (u toIssuer) RoundTrip(r *http.Request) (*http.Response, error) {
	t, _ := url.Parse(string(u))
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.Scheme, t.Host
	return http.DefaultTransport.RoundTrip(r)
}

// login is the assertion Access adds for whoever signed in as email.
func (f *fixture) login(email string) string {
	return f.iss.Token(map[string]any{"iss": "https://team.cloudflareaccess.com", "aud": []string{"panel-aud"}, "email": email, "sub": "id", "exp": time.Now().Add(time.Minute).Unix()})
}

func setup(t *testing.T) *fixture { return setupPanel(t, false) }

func setupPanel(t *testing.T, local bool) *fixture {
	path := filepath.Join(t.TempDir(), "t.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var key [32]byte
	_, _ = rand.Read(key[:])
	box, _ := secret.New(key)
	f := &fixture{t: t, st: st, dbPath: path, box: box, synced: make(chan int64, 10), logs: &bytes.Buffer{}, alerts: &[]string{}}
	f.sso = &fakeSSO{id: sso.Identity{CharacterID: 7, Name: "Test Pilot", Scopes: sso.Scopes}}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		*f.alerts = append(*f.alerts, b.String())
	}))
	t.Cleanup(hook.Close)
	log := security.NewLogger(f.logs, 0)
	alerts := security.NewAlerter(hook.URL, nil, log)
	f.audit = security.NewAudit(st)
	f.bans = security.NewBans(st, alerts, time.Now)
	f.alerter = alerts
	f.lockout = security.NewLockout(time.Now, nil)
	f.iss = testjwt.New(t, "cf")
	f.local, f.discord = local, &fakeDiscord{user: discordOwner}
	srv := newServer(Deps{
		Discord: f.discord, DiscordOwner: discordOwner, Local: local,
		Store: st, Box: box, SSO: f.sso, Log: log, Alerts: alerts, Audit: f.audit, Lockout: f.lockout, Bans: f.bans, Now: time.Now,
		Access:    security.NewOwnerVerifier("team.cloudflareaccess.com", "panel-aud", ownerEmail, &http.Client{Transport: toIssuer(f.iss.Srv.URL)}, time.Now),
		Forget:    func(id int64) { f.forgot = append(f.forgot, id) },
		SyncNow:   func(_ context.Context, id int64) error { f.synced <- id; return nil },
		PanelHost: panelHost, PublicURL: origin, PublicMCPURL: "https://eve-mcp.example.com/mcp",
	})
	f.h = srv.handler()
	f.session = &http.Cookie{Name: srv.sessionCookie(), Value: srv.sessions.start()}
	return f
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

// do sends r as the signed-in owner unless it says otherwise.
func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
	if _, set := r.Header[assertion]; !set && !f.local {
		r.Header.Set(assertion, f.login(ownerEmail))
	}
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

func (f *fixture) addCharacter(id int64, name string) {
	f.t.Helper()
	enc, _ := f.box.Seal([]byte("rt-" + name))
	if err := f.st.UpsertCharacter(ctx, store.Character{ID: id, Name: name, Scopes: sso.Scopes, TokenStatus: store.TokenOK, RefreshTokenEnc: enc, AddedAt: time.Now()}); err != nil {
		f.t.Fatal(err)
	}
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
	if len(s1) != 43 || s1 == s2 {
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
	if l, _ := f.st.ListCharacters(ctx); len(l) != 0 || len(f.sso.exchanged) != 0 {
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
	c, err := f.st.GetCharacter(ctx, 7)
	if err != nil || c.Name != "Test Pilot" || c.TokenStatus != store.TokenOK || c.AddedAt.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	if bytes.Contains(c.RefreshTokenEnc, []byte("refresh-plain")) {
		t.Error("refresh token stored in clear")
	}
	if rt, err := f.box.Open(c.RefreshTokenEnc); err != nil || string(rt) != "refresh-plain" {
		t.Errorf("opened %q, %v", rt, err)
	}
	select {
	case id := <-f.synced:
		if id != 7 {
			t.Errorf("synced %d", id)
		}
	case <-time.After(5 * time.Second):
		t.Error("SyncNow not called")
	}
	if len(f.forgot) != 1 || f.sso.exchanged[0] != "the-code" {
		t.Errorf("forgot %v exchanged %v", f.forgot, f.sso.exchanged)
	}
}

func TestCallback_MissingScopeFlagged(t *testing.T) {
	f := setup(t)
	f.sso.id.Scopes = sso.Scopes[:15]
	f.callback(f.signIn())
	if c, err := f.st.GetCharacter(ctx, 7); err != nil || c.TokenStatus != store.TokenMissingScopes {
		t.Errorf("%+v %v", c, err)
	}
}

func TestCallback_UnverifiedTokenStoresNothing(t *testing.T) {
	f := setup(t)
	f.sso.verifyErr = errors.New("bad signature")
	if w := f.callback(f.signIn()); w.Code != http.StatusBadGateway {
		t.Errorf("status %d", w.Code)
	}
	if l, _ := f.st.ListCharacters(ctx); len(l) != 0 {
		t.Errorf("stored %v", l)
	}
}

func TestRemove_RevokesAndDeletes(t *testing.T) {
	f := setup(t)
	f.addCharacter(7, "Zed")
	f.addCharacter(8, "Abe")
	f.sso.revokeErr = errors.New("SSO down") // best effort: still removed
	if w := f.post("/characters/7/remove"); w.Code != http.StatusSeeOther {
		t.Fatalf("status %d", w.Code)
	}
	if len(f.sso.revoked) != 1 || f.sso.revoked[0] != "rt-Zed" {
		t.Errorf("revoked %v", f.sso.revoked)
	}
	if l, _ := f.st.ListCharacters(ctx); len(l) != 1 || l[0].ID != 8 {
		t.Errorf("left %v", l)
	}
	if len(f.forgot) != 1 || f.forgot[0] != 7 {
		t.Errorf("forgot %v", f.forgot)
	}
	if w := f.post("/characters/99/remove"); w.Code != 404 {
		t.Errorf("unknown character: %d", w.Code)
	}
}

func TestSyncAndLabel(t *testing.T) {
	f := setup(t)
	f.addCharacter(7, "Zed")
	if w := f.post("/characters/7/label", "label", "  Main\u200b  account "); w.Code != http.StatusSeeOther {
		t.Fatalf("label: %d", w.Code)
	}
	if c, _ := f.st.GetCharacter(ctx, 7); c.AccountLabel != "Main account" {
		t.Errorf("label %q", c.AccountLabel)
	}
	if w := f.post("/characters/7/sync"); w.Code != http.StatusSeeOther || len(f.synced) > 1 {
		t.Errorf("sync: %d", w.Code)
	}
	select {
	case <-f.synced:
	case <-time.After(5 * time.Second):
		t.Error("not synced")
	}
}

func TestPost_CrossOriginRejected(t *testing.T) {
	f := setup(t)
	f.addCharacter(7, "Zed")
	for _, bad := range []string{"https://evil.example", "null", "", "http://" + panelHost, origin + ".evil.example"} {
		for _, path := range []string{"/characters/add", "/characters/7/remove", "/connect/rotate", "/connect/reveal", "/lockout/clear", "/bans/remove"} {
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
	if _, err := f.st.GetCharacter(ctx, 7); err != nil {
		t.Error("character removed cross-origin")
	}
}

func TestCharactersPage_Renders(t *testing.T) {
	f := setup(t)
	f.addCharacter(7, "Zed <script>")
	finish := time.Now().Add(3 * time.Hour)
	c, err := f.st.GetCharacter(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		f.st.ReplaceSkills(ctx, 7, store.SkillSet{TotalSP: 12345678, UpdatedAt: time.Now()}),
		f.st.ReplaceQueue(ctx, 7, []store.QueueEntry{{SkillID: 1, FinishedLevel: 5, FinishDate: &finish}}, time.Now()),
		f.st.SetAffiliation(ctx, 7, 1, 2, "Some Corp", "Some Alliance"),
		f.st.ChangeTokenStatus(ctx, 7, c.RefreshTokenEnc, store.TokenOK, store.TokenRevoked),
		f.st.PutSyncState(ctx, store.SyncState{CharacterID: 7, Endpoint: "skillqueue", LastError: "esi: HTTP 503"}),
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

func TestConnect_RevealAndRotate(t *testing.T) {
	f := setup(t)
	token, err := EnsureMCPToken(ctx, f.st)
	if err != nil || len(token) != 64 {
		t.Fatalf("%q %v", token, err)
	}
	if again, _ := EnsureMCPToken(ctx, f.st); again != token {
		t.Error("EnsureMCPToken replaced the token")
	}
	page := f.get("/connect")
	if page.Code != 200 || strings.Contains(page.Body.String(), token) {
		t.Fatal("token shown without asking")
	}
	for _, want := range []string{"https://eve-mcp.example.com/mcp", "EVE_MCP_TOKEN", "EVE_CF_ID", "EVE_CF_SECRET"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	reveal := f.post("/connect/reveal")
	if !strings.Contains(reveal.Body.String(), token) || reveal.Header().Get("Cache-Control") != "no-store" {
		t.Error("token not revealed, or cacheable")
	}
}

func TestConnect_RotateChangesToken(t *testing.T) {
	f := setup(t)
	old, _ := EnsureMCPToken(ctx, f.st)
	if w := f.post("/connect/rotate"); w.Code != http.StatusSeeOther {
		t.Fatalf("status %d", w.Code)
	}
	fresh, _ := EnsureMCPToken(ctx, f.st)
	if fresh == old || len(fresh) != 64 {
		t.Errorf("token %q -> %q", old, fresh)
	}
	if len(*f.alerts) != 1 || !strings.Contains((*f.alerts)[0], "token_rotated") || strings.Contains((*f.alerts)[0], fresh) {
		t.Errorf("alerts %v", *f.alerts)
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

var everyPath = []string{"/", "/connect", "/audit", "/callback", "/static/style.css", "/nope"}

// The Access login is all that stands between the internet and the panel, so
// the app checks it itself, on every path (SEC-06).
func TestPanel_OnlyTheOwner(t *testing.T) {
	f := setup(t)
	bad := map[string][]string{
		"no login": {}, "junk": {"x.y.z"}, "two": {f.login(ownerEmail), f.login(ownerEmail)}, "somebody else": {f.login("you@example.com")},
		"MCP service token": {f.iss.Token(map[string]any{"iss": "https://team.cloudflareaccess.com", "aud": []string{"aud"}, "common_name": "abc.access", "exp": time.Now().Add(time.Minute).Unix()})},
	}
	n := 0
	for name, v := range bad {
		for _, p := range everyPath {
			n++ // a new address each time, or it is refused for being banned
			r := newRequest("GET", p, nil)
			r.Header[assertion] = v
			r.Header.Set("Cf-Connecting-Ip", netip.AddrFrom4([4]byte{198, 51, 100, byte(n)}).String())
			if w := f.do(r); w.Code != 403 || w.Body.String() != "forbidden\n" || len(w.Result().Cookies()) != 0 {
				t.Errorf("%s on %s: %d %q", name, p, w.Code, w.Body)
			}
		}
	}
	if w := f.get("/"); w.Code != 200 {
		t.Errorf("owner: %d", w.Code)
	}
	if w := f.get("/mcp"); w.Code != 404 {
		t.Errorf("/mcp on the panel: %d", w.Code)
	}
	f.alerter.Wait()
	if got := strings.Join(*f.alerts, ""); !strings.Contains(got, "panel_denied") || !strings.Contains(got, "198.51.100.") {
		t.Errorf("alerts %v", got)
	}
	rows, _ := f.audit.Recent(ctx, 100)
	if len(rows) != n || rows[0].Outcome != "denied_access" || rows[0].Listener != "panel" || rows[0].SourceIP == "" {
		t.Errorf("%d audit rows for %d refusals, latest %+v", len(rows), n, rows[0])
	}
}

func TestPanel_FiveFailuresBan(t *testing.T) {
	f := setup(t)
	stranger := func() *httptest.ResponseRecorder {
		r := newRequest("GET", "/", nil)
		r.Header[assertion] = nil
		return f.do(r)
	}
	for range 8 {
		if w := stranger(); w.Code != 403 {
			t.Fatalf("status %d", w.Code)
		}
	}
	if bans, _ := f.bans.List(ctx); len(bans) != 1 || bans[0].Addr != "192.0.2.1" {
		t.Errorf("bans %+v", bans)
	}
	if rows, _ := f.audit.Recent(ctx, 100); len(rows) != 5 {
		t.Errorf("%d audit rows: a banned address can fill the log", len(rows))
	}
	// Only the panel lifts bans, so one must not keep the owner out of it.
	if w := f.post("/bans/remove", "addr", "192.0.2.1"); w.Code != http.StatusSeeOther {
		t.Errorf("owner on a banned address: %d", w.Code)
	}
}

func TestPanel_OnlyFromTheUS(t *testing.T) {
	f := setup(t)
	for country, banned := range map[string]int{"": 0, "XX": 0, "NL": 1} {
		r := newRequest("GET", "/", nil)
		r.Header.Set("Cf-Ipcountry", country)
		if w := f.do(r); w.Code != 403 { // with the owner's own login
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

func TestPanel_KeyOutageBansNobody(t *testing.T) {
	f := setup(t)
	f.iss.SetDown(true)
	for range 6 {
		if w := f.get("/"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	}
	f.iss.SetDown(false)
	if w := f.get("/"); w.Code != 200 {
		t.Errorf("after the outage: %d", w.Code)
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

// Whoever is in the panel, the owner hears about it (SEC-14, SEC-16).
func TestPanelActions_AlertedAndAudited(t *testing.T) {
	f := setup(t)
	f.addCharacter(8, "Old Pilot")
	token, _ := EnsureMCPToken(ctx, f.st)
	state, cookie := f.signIn()
	for _, c := range []struct {
		kind, detail string
		do           func() *httptest.ResponseRecorder
	}{
		{"token_revealed", "", func() *httptest.ResponseRecorder { return f.post("/connect/reveal") }},
		{"token_rotated", "", func() *httptest.ResponseRecorder { return f.post("/connect/rotate") }},
		{"character_added", "Test Pilot", func() *httptest.ResponseRecorder {
			r := newRequest("GET", "/callback?code=c&state="+state, nil)
			r.AddCookie(cookie)
			return f.do(r)
		}},
		{"character_removed", "Old Pilot", func() *httptest.ResponseRecorder { return f.post("/characters/8/remove") }},
		{"lockout_cleared", "", func() *httptest.ResponseRecorder { return f.post("/lockout/clear") }},
		{"ip_unbanned", "203.0.113.9", func() *httptest.ResponseRecorder { return f.post("/bans/remove", "addr", "203.0.113.9") }},
	} {
		before := len(*f.alerts)
		if w := c.do(); w.Code != 200 && w.Code != 303 {
			t.Errorf("%s: status %d", c.kind, w.Code)
		}
		got := (*f.alerts)[before:]
		if len(got) != 1 || !strings.Contains(got[0], c.kind) || !strings.Contains(got[0], "192.0.2.1") || !strings.Contains(got[0], c.detail) || strings.Contains(got[0], token) {
			t.Errorf("%s: alerts %v", c.kind, got)
		}
		rows, _ := f.audit.Recent(ctx, 1)
		if len(rows) != 1 || rows[0].Tool != "("+c.kind+")" || rows[0].Listener != "panel" || rows[0].SourceIP != "192.0.2.1" || rows[0].Args != c.detail || rows[0].AccessName != ownerEmail || rows[0].Country != "US" {
			t.Errorf("%s: audit %+v", c.kind, rows)
		}
	}
}

func TestReveal_WithheldWithoutAuditRow(t *testing.T) {
	f := setup(t)
	token, _ := EnsureMCPToken(ctx, f.st)
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatal(err)
	}
	if w := f.post("/connect/reveal"); w.Code != 500 || strings.Contains(w.Body.String(), token) {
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

// Being let through by Access is not enough: Discord has to agree (SEC-08).
func TestLogin_EveryPageNeedsIt(t *testing.T) {
	for _, local := range []bool{false, true} {
		f := setupPanel(t, local)
		token, _ := EnsureMCPToken(ctx, f.st)
		f.session = nil
		for _, p := range []string{"/", "/connect", "/audit", "/callback", "/nope"} {
			if w := f.get(p); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
				t.Errorf("local %v: %s: %d", local, p, w.Code)
			}
		}
		for _, p := range []string{"/connect/reveal", "/connect/rotate", "/characters/add", "/bans/remove", "/lockout/clear"} {
			if w := f.post(p); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
				t.Errorf("local %v: POST %s: %d", local, p, w.Code)
			}
		}
		if now, _ := EnsureMCPToken(ctx, f.st); now != token {
			t.Error("token rotated without a login")
		}
		f.session = &http.Cookie{Name: "__Host-eve_session", Value: "guess"}
		if w := f.get("/"); w.Code != http.StatusSeeOther {
			t.Errorf("made-up session: %d", w.Code)
		}
		for _, p := range []string{"/login", "/static/style.css"} {
			if w := f.get(p); w.Code != 200 {
				t.Errorf("%s: %d", p, w.Code)
			}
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

func TestLogin_OwnerGetsASession(t *testing.T) {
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
		if len(*f.alerts) != 1 || !strings.Contains((*f.alerts)[0], "panel_login") {
			t.Errorf("alerts %v", *f.alerts)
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
	f.discord.user, f.discord.err = "", errors.New("discord is down")
	if w := f.discordLogin(state, c); w.Code != 502 || cookieNamed(w, "session") != nil {
		t.Errorf("discord down: %d", w.Code)
	}
	f.discord.user, f.discord.err = "111111111111111111", nil
	if w := f.discordLogin(state, c); w.Code != 403 || cookieNamed(w, "session") != nil {
		t.Errorf("somebody else: %d", w.Code)
	}
	f.alerter.Wait()
	if got := strings.Join(*f.alerts, ""); !strings.Contains(got, "panel_login_denied") || !strings.Contains(got, "111111111111111111") {
		t.Errorf("alerts %v", got)
	}
	if rows, _ := f.audit.Recent(ctx, 5); len(rows) != 1 || rows[0].Outcome != "denied_discord" {
		t.Errorf("audit %+v", rows)
	}
}

func TestSessions_Expire(t *testing.T) {
	now := time.Now()
	s := newSessions(func() time.Time { return now })
	v := s.start()
	if !s.valid(v) || s.valid("") || s.valid(v+"x") {
		t.Error("validity")
	}
	now = now.Add(sessionLifetime)
	if s.valid(v) {
		t.Error("never expires")
	}
}

// The local door is plain HTTP on the LAN: nothing secret goes through it.
func TestLocalDoor_Limits(t *testing.T) {
	f := setupPanel(t, true)
	token, _ := EnsureMCPToken(ctx, f.st)
	f.addCharacter(7, "Zed")
	for _, p := range []string{"/connect/reveal", "/characters/add"} {
		if w := f.post(p); w.Code == 200 || w.Code == 303 || strings.Contains(w.Body.String(), token) {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/", "/connect"} {
		if b := f.get(p).Body.String(); strings.Contains(b, "/connect/reveal") || strings.Contains(b, "/characters/add") {
			t.Errorf("%s offers what does not work", p)
		}
	}
	if w := f.post("/connect/rotate"); w.Code != http.StatusSeeOther {
		t.Errorf("rotate: %d", w.Code)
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
