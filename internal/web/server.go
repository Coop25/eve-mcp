// Package web is the admin panel, for its owner alone.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/jwtverify"
	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	auditRows    = 1000
	maxFormBytes = 64 << 10
)

//go:embed templates static
var files embed.FS

// SSO is the part of sso.Client the panel uses.
type SSO interface {
	AuthorizeURL(state string) string
	Exchange(ctx context.Context, code string) (sso.Tokens, error)
	Verify(ctx context.Context, accessToken string) (sso.Identity, error)
	Revoke(ctx context.Context, refreshToken string) error
}

// Deps are what the panel needs.
type Deps struct {
	Store   *store.Store
	Box     *secret.Box
	Access  *security.AccessVerifier // accepts the owner only; not used by the local door
	Discord Discord
	SSO     SSO
	Audit   *security.Audit
	Lockout *security.Lockout // of the public listener
	Bans    *security.Bans    // of the public listener
	Alerts  *security.Alerter
	Log     *slog.Logger
	Now     func() time.Time
	Forget  func(charID int64)
	SyncNow func(ctx context.Context, charID int64) error

	PanelHost    string
	PublicURL    string // the panel's origin, that of EVE_CALLBACK_URL
	PublicMCPURL string
	DiscordOwner string // the only Discord user ID that may sign in

	// Local makes this the local door: reached over the LAN instead of
	// through Cloudflare, over plain HTTP, so without anything secret.
	Local bool
}

type server struct {
	Deps
	pages    map[string]*template.Template
	sessions *sessions
}

// NewServer builds the panel. Every response carries the security headers;
// every request must be for the panel's host name (SEC-04), carry the owner's
// Access login (SEC-06) or come from the LAN on the local door (SEC-09), and
// belong to a browser signed in through Discord (SEC-08).
func NewServer(d Deps) http.Handler { return newServer(d).handler() }

func newServer(d Deps) *server {
	s := &server{Deps: d, pages: map[string]*template.Template{}, sessions: newSessions(d.Now)}
	for _, p := range []string{"characters", "connect", "audit", "login"} {
		s.pages[p] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/"+p+".html"))
	}
	return s
}

func (s *server) handler() http.Handler {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.characters)
	mux.HandleFunc("GET /connect", s.connect)
	mux.HandleFunc("GET /audit", s.audit)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("POST /characters/{id}/remove", s.removeCharacter)
	mux.HandleFunc("POST /characters/{id}/sync", s.syncCharacter)
	mux.HandleFunc("POST /characters/{id}/label", s.labelCharacter)
	mux.HandleFunc("POST /connect/rotate", s.rotate)
	mux.HandleFunc("POST /lockout/clear", s.clearLockout)
	mux.HandleFunc("POST /bans/remove", s.removeBan)

	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.startLogin)
	mux.HandleFunc("GET "+loginPath, s.finishLogin)
	mux.HandleFunc("POST /logout", s.logout)
	door := s.requireLAN
	if !s.Local {
		door = s.requireOwner
		// Not on the local door: the token would cross the LAN in clear, and
		// EVE only sends a sign-in back to the panel's public address.
		mux.HandleFunc("POST /connect/reveal", s.reveal)
		mux.HandleFunc("POST /characters/add", s.addCharacter)
		mux.HandleFunc("GET /callback", s.callback)
	}
	return securityHeaders(s.requireHost(door(s.requireOrigin(s.requireLogin(mux)))))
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

type callerKey struct{}

// caller is who sent a request, as the audit log stores it.
type caller struct{ name, ip, country string }

func withCaller(r *http.Request, c caller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
}

func callerOf(r *http.Request) caller {
	c, _ := r.Context().Value(callerKey{}).(caller)
	return c
}

func (s *server) listener() string {
	if s.Local {
		return security.ListenerLocal
	}
	return security.ListenerPanel
}

// requireOwner lets in the owner, signed in at Cloudflare Access, from the US
// (SEC-06, SEC-18). Cloudflare turns everybody else away before they get
// here, so whoever fails is worth an alert, and five times a ban (SEC-17). A
// ban does not apply to the owner, who could not lift it otherwise.
func (s *server) requireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, country := security.Source(r)
		id, err := s.Access.Verify(r.Context(), r)
		if err == nil && security.Served(ip, country) {
			next.ServeHTTP(w, withCaller(r, caller{name: id.Name, ip: ip.String(), country: country}))
			return
		}
		s.refuse(w, r, ip, country, err)
	})
}

// refuse answers a request requireOwner did not let in; err is what was wrong
// with its login.
func (s *server) refuse(w http.ResponseWriter, r *http.Request, ip netip.Addr, country string, err error) {
	verdict, banErr := s.Bans.Admit(r.Context(), ip, country)
	if banErr != nil {
		s.fail(w, "check bans", banErr)
		return
	}
	outcome := "denied_access"
	switch {
	case verdict == security.NewlyBanned:
		outcome = "banned_country"
	case verdict == security.Refused: // no audit row, or it could fill the log
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case errors.Is(err, jwtverify.ErrKeysUnavailable): // nobody was found out
		s.Log.Error("panel login not checked", "err", err)
		http.Error(w, "Cloudflare's signing keys are unavailable. Try again shortly.", http.StatusServiceUnavailable)
		return
	default:
		s.Log.Warn("panel request without the owner's login", "source_ip", ip.String(), "err", err)
		s.Alerts.Notify("panel_denied", map[string]string{"source_ip": ip.String(), "country": country})
		if _, err := s.Bans.Fail(r.Context(), ip, country); err != nil {
			s.Log.Error("ban not stored", "err", err)
		}
	}
	e := security.AuditEntry{At: s.Now(), Listener: security.ListenerPanel, SourceIP: ip.String(), Country: country, Outcome: outcome}
	if err := s.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
		s.Log.Error("audit log write failed", "err", err)
	}
	http.Error(w, "forbidden", http.StatusForbidden)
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
// own pages.
func (s *server) requireOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != s.PublicURL {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// page is what every template gets.
type page struct {
	Title       string
	Local       bool
	Login       bool      // the login page, which has no menu
	LockedUntil time.Time // zero unless the public listener is locked
	Data        any
}

func (s *server) render(w http.ResponseWriter, name, title string, data any) {
	p := page{Title: title, Local: s.Local, Login: name == "login", Data: data}
	if locked, until := s.Lockout.Locked(); locked && !p.Login {
		p.LockedUntil = until
	}
	var b bytes.Buffer
	if err := s.pages[name].Execute(&b, p); err != nil {
		s.fail(w, "render "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = b.WriteTo(w)
}

// fail logs err and answers 500 without details.
func (s *server) fail(w http.ResponseWriter, what string, err error) {
	s.Log.Error("panel: "+what+" failed", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *server) audit(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Audit.Recent(r.Context(), auditRows)
	if err != nil {
		s.fail(w, "read audit log", err)
		return
	}
	bans, err := s.Bans.List(r.Context())
	if err != nil {
		s.fail(w, "read bans", err)
		return
	}
	s.render(w, "audit", "Audit", auditData{Bans: bans, Rows: rows})
}

type auditData struct {
	Bans []security.Ban
	Rows []security.AuditEntry
}

// sensitive puts an action on record and tells the owner before it happens:
// if it is not the owner acting, this is how they find out. false means it
// could not be recorded, so it must not happen; the answer is already sent.
func (s *server) sensitive(w http.ResponseWriter, r *http.Request, action, detail string) bool {
	c := callerOf(r)
	err := s.Audit.Record(r.Context(), security.AuditEntry{At: s.Now(), Listener: s.listener(), AccessName: c.name, SourceIP: c.ip, Country: c.country,
		Tool: "(" + action + ")", Outcome: "requested", Args: detail})
	if err != nil {
		s.fail(w, "audit "+action, err)
		return false
	}
	fields := map[string]string{"source_ip": c.ip}
	if detail != "" {
		fields["detail"] = detail
	}
	s.Log.Info("panel action", "action", action, "source_ip", c.ip)
	s.Alerts.Send(r.Context(), action, fields)
	return true
}

func (s *server) removeBan(w http.ResponseWriter, r *http.Request) {
	addr := security.Sanitize(r.PostFormValue("addr"))
	if !s.sensitive(w, r, "ip_unbanned", addr) {
		return
	}
	if err := s.Bans.Remove(r.Context(), addr); err != nil {
		s.fail(w, "remove ban", err)
		return
	}
	http.Redirect(w, r, "/audit", http.StatusSeeOther)
}

func (s *server) clearLockout(w http.ResponseWriter, r *http.Request) {
	if !s.sensitive(w, r, "lockout_cleared", "") {
		return
	}
	s.Lockout.Clear()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var funcs = template.FuncMap{
	"commas": commas,
	"utc": func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return t.UTC().Format("2006-01-02 15:04") + " UTC"
	},
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// randomState is 32 random bytes, base64url (SEC-05).
func randomState() string { return base64.RawURLEncoding.EncodeToString(randomBytes()) }

func randomToken() string { return hex.EncodeToString(randomBytes()) }

func randomBytes() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails; crypto/rand aborts the program instead
	return b
}
