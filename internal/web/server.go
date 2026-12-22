// Package web is the LAN-only admin panel.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/netguard"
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
	Guard   *netguard.Guard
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
	MCP          http.Handler // the full tool set, served at /mcp
}

type server struct {
	Deps
	pages map[string]*template.Template
}

// NewServer builds the panel. Every response carries the security headers;
// every request must come without Cloudflare headers (SEC-03), for the
// panel's host name (SEC-04) and from an allowlisted address (SEC-06).
func NewServer(d Deps) http.Handler {
	s := &server{Deps: d, pages: map[string]*template.Template{}}
	for _, p := range []string{"characters", "connect", "audit"} {
		s.pages[p] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/"+p+".html"))
	}
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.characters)
	mux.HandleFunc("GET /callback", s.callback)
	mux.HandleFunc("GET /connect", s.connect)
	mux.HandleFunc("GET /audit", s.audit)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("POST /characters/add", s.addCharacter)
	mux.HandleFunc("POST /characters/{id}/remove", s.removeCharacter)
	mux.HandleFunc("POST /characters/{id}/sync", s.syncCharacter)
	mux.HandleFunc("POST /characters/{id}/label", s.labelCharacter)
	mux.HandleFunc("POST /connect/reveal", s.reveal)
	mux.HandleFunc("POST /connect/rotate", s.rotate)
	mux.HandleFunc("POST /lockout/clear", s.clearLockout)
	mux.HandleFunc("POST /bans/remove", s.removeBan)

	// /mcp has its own request checks: it refuses any Origin header, where
	// the panel's forms require one.
	root := http.NewServeMux()
	root.Handle("/mcp", d.MCP)
	root.Handle("/", s.requireOrigin(mux))

	return securityHeaders(s.rejectCloudflare(s.requireHost(d.Guard.Middleware(root))))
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

// rejectCloudflare refuses, and reports, what can only mean that the panel is
// reachable through Cloudflare.
func (s *server) rejectCloudflare(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Cf-Ray")) > 0 || len(r.Header.Values("Cf-Connecting-Ip")) > 0 {
			s.Log.Warn("panel request came through Cloudflare")
			s.Alerts.Notify("panel_via_cloudflare", map[string]string{"source_ip": r.Header.Get("Cf-Connecting-Ip")})
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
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
	LockedUntil time.Time // zero unless the public listener is locked
	Data        any
}

func (s *server) render(w http.ResponseWriter, name, title string, data any) {
	p := page{Title: title, Data: data}
	if locked, until := s.Lockout.Locked(); locked {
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
	ip, _ := netguard.FromContext(r.Context())
	err := s.Audit.Record(r.Context(), security.AuditEntry{At: s.Now(), Listener: security.ListenerPanel, SourceIP: ip.String(),
		Tool: "(" + action + ")", Outcome: "requested", Args: detail})
	if err != nil {
		s.fail(w, "audit "+action, err)
		return false
	}
	fields := map[string]string{"source_ip": ip.String()}
	if detail != "" {
		fields["detail"] = detail
	}
	s.Log.Info("panel action", "action", action, "source_ip", ip.String())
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
