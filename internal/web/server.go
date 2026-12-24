// Package web is the panel: each user's own pages, and the admin's.
package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	maxFormBytes = 64 << 10
)

//go:embed templates static
var files embed.FS

// SSO is the part of sso.Client the panel uses.
type SSO interface {
	AuthorizeURL(state string, scopes []string) string
	Exchange(ctx context.Context, code string) (sso.Tokens, error)
	Verify(ctx context.Context, accessToken string) (sso.Identity, error)
	Revoke(ctx context.Context, refreshToken string) error
}

// Deps are what the panel needs.
type Deps struct {
	Users   *accounts.Registry
	Discord Discord
	SSO     SSO
	Audit   *security.Audit
	Bans    *security.Bans // of both listeners
	Alerts  *security.Alerter
	Log     *slog.Logger
	Now     func() time.Time
	Forget  func(userID string, charID int64)
	SyncNow func(ctx context.Context, sp *accounts.Space, charID int64) error
	// Call sends an approved action to EVE.
	Call func(ctx context.Context, sp *accounts.Space, charID int64, r syncer.Call) (esi.Meta, error)

	Dashboards Dashboards

	// About the server, for the admin's pages only.
	Ref      *store.Ref
	Version  string
	AlertsOn bool // ALERT_DISCORD_WEBHOOK is set

	PanelHost    string
	PublicURL    string // the panel's origin, that of EVE_CALLBACK_URL
	PublicMCPURL string

	// Local makes this the local door: for the admin, reached over the LAN
	// instead of through Cloudflare, over plain HTTP, so without anything
	// secret.
	Local bool
}

// userPages are a user's own pages. Their handlers are given the user's space
// and have nothing here that leads to another's.
type userPages struct {
	*view
	sso     SSO
	forget  func(userID string, charID int64)
	syncNow func(ctx context.Context, sp *accounts.Space, charID int64) error
	call    func(ctx context.Context, sp *accounts.Space, charID int64, r syncer.Call) (esi.Meta, error)
	boards  Dashboards
	told    routesTold
	mcpURL  string
	oauth   connector
	// endpoints are the kinds of data to show; tests have their own.
	endpoints []syncer.Endpoint
}

// connector is the part of oauth.Server a user needs to connect a client. The
// whole of it leads to other users.
type connector interface {
	Parse(q url.Values) (oauth.Request, error)
	Grant(u accounts.User, r oauth.Request) string
	Deny(r oauth.Request) string
}

type server struct {
	*view
	Deps
	sessions *sessions
	oauth    *oauth.Server
	user     *userPages
	admin    *adminPages
}

// NewServer builds the panel. Every response carries the security headers;
// every request must be for the panel's host name (SEC-04) and come from an
// address that is served (SEC-17, SEC-18), or from the LAN on the local door
// (SEC-09); every page but the login needs a session from a Discord login by
// a user (SEC-08).
func NewServer(d Deps) http.Handler { return newServer(d).handler() }

func newServer(d Deps) *server {
	v := &view{local: d.Local, now: d.Now, log: d.Log, alerts: d.Alerts, record: d.Audit,
		pages: map[string]*template.Template{}}
	for _, p := range []string{"overview", "dashboard", "options", "approvals", "connect", "activity", "people", "security", "server", "login", "consent", "message"} {
		v.pages[p] = template.Must(template.New("layout.html").Funcs(funcs(d.Now)).ParseFS(files, "templates/layout.html", "templates/shared.html", "templates/"+p+".html"))
	}
	o := &oauth.Server{Users: d.Users, Issuer: d.PublicURL, Resource: d.PublicMCPURL, Now: d.Now, Log: d.Log}
	s := &server{view: v, Deps: d, sessions: newSessions(d.Now), oauth: o,
		user: &userPages{view: v, sso: d.SSO, forget: d.Forget, syncNow: d.SyncNow, call: d.Call, boards: d.Dashboards, mcpURL: d.PublicMCPURL, oauth: o, endpoints: syncer.Endpoints},
		admin: &adminPages{view: v, users: d.Users, state: d.Users.Shared(), audit: d.Audit, bans: d.Bans,
			items: d.Ref, version: d.Version, alertsOn: d.AlertsOn}}
	o.Forged = func(r *http.Request) { s.refused(r, "denied_token", "") }
	return s
}

// route is one page or action. Exactly one of the handlers is set, which is
// also who may use it: anyone, a signed-in user, or the admin.
type route struct {
	pattern string
	secret  bool // not on the local door
	anyone  http.HandlerFunc
	user    func(http.ResponseWriter, *http.Request, *accounts.Space)
	admin   http.HandlerFunc
}

func (s *server) routes() []route {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	u, a := s.user, s.admin
	return []route{
		{pattern: "GET /static/", anyone: http.StripPrefix("/static/", http.FileServerFS(static)).ServeHTTP},
		{pattern: "GET /login", anyone: s.loginPage},
		{pattern: "POST /login", anyone: s.startLogin},
		{pattern: "GET " + loginPath, anyone: s.finishLogin},
		{pattern: "POST /logout", anyone: s.logout},

		{pattern: "GET /{$}", user: u.overview},
		{pattern: "GET /dashboard", user: u.dashboard},
		{pattern: "POST /characters/{id}/remove", user: u.removeCharacter},
		{pattern: "POST /characters/{id}/sync", user: u.syncCharacter},
		{pattern: "POST /characters/{id}/label", user: u.labelCharacter},
		{pattern: "GET /characters/{id}/options", user: u.options},
		{pattern: "POST /characters/{id}/options", user: u.saveOptions},
		{pattern: "GET /connect", user: u.connect},
		{pattern: "GET /activity", user: u.activity},
		{pattern: "POST /connections/{id}/disconnect", user: u.disconnect},

		// MCP clients log in here, with this page as the only one a person
		// sees. Tokens would cross the LAN in clear on the local door.
		{pattern: "GET " + oauth.MetadataPath, secret: true, anyone: s.oauth.Metadata},
		{pattern: "POST " + oauth.TokenPath, secret: true, anyone: s.oauth.Token},
		{pattern: "POST " + oauth.RevokePath, secret: true, anyone: s.oauth.Revoke},
		{pattern: "GET " + oauth.AuthorizePath, secret: true, user: u.consent},
		{pattern: "POST " + oauth.AuthorizePath, secret: true, user: u.decide},

		// What is approved or sent happens in the game, so not over plain HTTP, where
		// somebody on the LAN could take the session over.
		{pattern: "GET /approvals", secret: true, user: u.approvals},
		{pattern: "POST /approvals/{id}/approve", secret: true, user: u.approve},
		{pattern: "POST /approvals/{id}/reject", secret: true, user: u.reject},
		{pattern: "POST /dashboard/route", secret: true, user: u.setRoute},

		// EVE only sends a sign-in back to the panel's public address.
		{pattern: "POST /characters/add", secret: true, user: u.addCharacter},
		{pattern: "POST /characters/{id}/authorize", secret: true, user: u.authorizeCharacter},
		{pattern: "GET /callback", secret: true, user: u.callback},

		{pattern: "GET /admin", admin: a.people},
		{pattern: "GET /admin/security", admin: a.security},
		{pattern: "GET /admin/server", admin: a.server},
		{pattern: "POST /bans/remove", admin: a.removeBan},
		{pattern: "POST /admin/cut-off", admin: a.cutOff},
		{pattern: "POST /admin/let-in", admin: a.letIn},
		{pattern: "POST /admin/disconnect", admin: a.disconnectAll},
		{pattern: "POST /admin/users/{id}/disconnect", admin: a.disconnectUser},
		{pattern: "POST /admin/users/{id}/suspend", admin: a.suspendUser},
		{pattern: "POST /admin/users/{id}/restore", admin: a.restoreUser},
		{pattern: "POST /admin/users", secret: true, admin: a.addUser},
		{pattern: "POST /admin/users/{id}/edit", secret: true, admin: a.editUser},
		{pattern: "POST /admin/users/{id}/remove", secret: true, admin: a.removeUser},
	}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.signedIn(http.NotFound))
	for _, rt := range s.routes() {
		switch {
		case rt.secret && s.Local:
		case rt.anyone != nil:
			mux.HandleFunc(rt.pattern, rt.anyone)
		case rt.user != nil:
			mux.HandleFunc(rt.pattern, s.forUser(rt.user))
		default:
			// Without opening the admin's own data: if that is damaged, they
			// still need the controls.
			mux.HandleFunc(rt.pattern, s.signedIn(func(w http.ResponseWriter, r *http.Request) {
				if !who(r).Admin { // as if there were no such page
					http.NotFound(w, r)
					return
				}
				rt.admin(w, r)
			}))
		}
	}
	from := s.requireServedAddress
	if s.Local {
		from = s.requireLAN
	}
	return securityHeaders(s.requireHost(s.identify(from(s.requireOrigin(mux)))))
}

// signedIn sends whoever is not signed in to the login page, and back here
// afterwards if they are connecting an MCP client.
func (s *server) signedIn(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if who(r).ID == "" {
			to := "/login"
			if next := r.URL.RequestURI(); r.Method == http.MethodGet && isNext(next) && !s.Local {
				to += "?next=" + url.QueryEscape(next)
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		h(w, r)
	}
}

// forUser serves a signed-in user from their space.
func (s *server) forUser(h func(http.ResponseWriter, *http.Request, *accounts.Space)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		sp, err := s.Users.Space(r.Context(), who(r).ID)
		if err != nil && who(r).Admin && r.URL.Path == "/" {
			s.log.Error("panel: the admin's database cannot be opened", "err", err)
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		if err != nil {
			s.fail(w, "open the user's database", err)
			return
		}
		h(w, s.withWaiting(r, sp), sp)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://images.evetech.net; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// requireServedAddress refuses banned addresses and other countries. The
// admin, once signed in, is let through from a banned address, to lift the
// ban; before the login nobody can tell it is them.
func (s *server) requireServedAddress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, country := security.Source(r)
		r = withCaller(r, caller{ip: ip.String(), country: country})
		if who(r).Admin && security.Served(ip, country) {
			next.ServeHTTP(w, r)
			return
		}
		admit := s.Bans.Admit
		if forPrograms(r.URL.Path) {
			admit = s.Bans.AdmitProgram
		}
		verdict, err := admit(r.Context(), ip, country)
		if err != nil {
			s.fail(w, "check bans", err)
			return
		}
		if verdict == security.Admitted {
			next.ServeHTTP(w, r)
			return
		}
		if verdict == security.NewlyBanned { // later requests leave no row, or they could fill the log
			s.note(r, security.AuditEntry{Outcome: "banned_country"})
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	})
}

// forPrograms reports whether only programs ask for path, not browsers.
func forPrograms(path string) bool {
	return path == oauth.TokenPath || path == oauth.RevokePath || strings.HasPrefix(path, "/.well-known/")
}

func (s *server) requireHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, s.PanelHost) {
			http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireOrigin lets a state-changing request through only from the panel's
// own pages. MCP clients are no browsers and send no Origin; the endpoints made
// for them refuse one.
func (s *server) requireOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forClients := !s.Local && (r.URL.Path == oauth.TokenPath || r.URL.Path == oauth.RevokePath)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !forClients {
			if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != s.PublicURL {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// randomState is 32 random bytes, base64url (SEC-05).
func randomState() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails; crypto/rand aborts the program instead
	return base64.RawURLEncoding.EncodeToString(b)
}
