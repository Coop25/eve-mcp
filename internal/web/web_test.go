package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/netguard"
	"github.com/Coop25/eve-mcp/internal/secret"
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

type fixture struct {
	t       *testing.T
	st      *store.Store
	box     *secret.Box
	sso     *fakeSSO
	h       http.Handler
	lockout *security.Lockout
	audit   *security.Audit
	alerts  *[]string
	synced  chan int64
	forgot  []int64
	logs    *bytes.Buffer
}

func setup(t *testing.T) *fixture {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var key [32]byte
	_, _ = rand.Read(key[:])
	box, _ := secret.New(key)
	f := &fixture{t: t, st: st, box: box, synced: make(chan int64, 10), logs: &bytes.Buffer{}, alerts: &[]string{}}
	f.sso = &fakeSSO{id: sso.Identity{CharacterID: 7, Name: "Test Pilot", Scopes: sso.Scopes}}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		*f.alerts = append(*f.alerts, b.String())
	}))
	t.Cleanup(hook.Close)
	log := security.NewLogger(f.logs, 0)
	alerts := security.NewAlerter(hook.URL, nil, log)
	f.audit = security.NewAudit(st, alerts)
	f.lockout = security.NewLockout(time.Now, nil)
	f.h = NewServer(Deps{
		Store: st, Box: box, SSO: f.sso, Log: log, Alerts: alerts, Audit: f.audit, Lockout: f.lockout, Now: time.Now,
		Guard:     netguard.New([]netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil, func(string, ...any) {}),
		Forget:    func(id int64) { f.forgot = append(f.forgot, id) },
		SyncNow:   func(_ context.Context, id int64) error { f.synced <- id; return nil },
		PanelHost: panelHost, PublicURL: origin, PublicMCPURL: "https://eve-mcp.example.com/mcp",
		MCP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("mcp")) }),
	})
	return f
}

func newRequest(method, target string, form url.Values) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	r.Host = panelHost
	r.RemoteAddr = "192.0.2.1:1234"
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
	}
	return r
}

func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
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
		for _, path := range []string{"/characters/add", "/characters/7/remove", "/connect/rotate", "/connect/reveal", "/lockout/clear"} {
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
	for _, want := range []string{"https://eve-mcp.example.com/mcp", origin + "/mcp", "EVE_MCP_TOKEN", "EVE_CF_ID", "EVE_CF_SECRET"} {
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

var everyPath = []string{"/", "/connect", "/audit", "/mcp", "/callback", "/static/style.css", "/nope"}

func TestGuardWrapsEverything(t *testing.T) {
	f := setup(t)
	for _, p := range everyPath {
		r := newRequest("GET", p, nil)
		r.RemoteAddr = "192.0.2.99:1"
		if w := f.do(r); w.Code != 403 || w.Body.String() != "forbidden\n" {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
	if w := f.get("/mcp"); w.Body.String() != "mcp" {
		t.Errorf("/mcp not mounted: %d", w.Code)
	}
}

func TestPanel_RejectsCloudflareHeaders(t *testing.T) {
	f := setup(t)
	for _, h := range []string{"Cf-Ray", "CF-Connecting-IP"} {
		for _, p := range everyPath {
			r := newRequest("GET", p, nil)
			r.Header.Set(h, "x")
			if w := f.do(r); w.Code != 403 {
				t.Errorf("%s on %s: %d", h, p, w.Code)
			}
		}
	}
	r := newRequest("GET", "/", nil)
	r.Header["Cf-Ray"] = []string{""}
	if w := f.do(r); w.Code != 403 {
		t.Errorf("empty Cf-Ray: %d", w.Code)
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
