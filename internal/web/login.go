package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	sessionLifetime = 12 * time.Hour
	loginCookie     = "eve_login"
	loginPath       = "/login/callback"
)

// Discord is the part of discord.Client the panel uses.
type Discord interface {
	AuthorizeURL(state, redirect string) string
	UserID(ctx context.Context, code, redirect string) (string, error)
}

// sessions are the browsers signed in through Discord. They live in memory:
// a restart, or closing the local door, signs everybody out.
type sessions struct {
	now func() time.Time

	mu      sync.Mutex
	expires map[[sha256.Size]byte]time.Time // by hash of the cookie's value
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, expires: map[[sha256.Size]byte]time.Time{}}
}

func (s *sessions) start() (value string) {
	value = randomToken()
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, t := range s.expires {
		if !now.Before(t) {
			delete(s.expires, k)
		}
	}
	s.expires[sha256.Sum256([]byte(value))] = now.Add(sessionLifetime)
	return value
}

func (s *sessions) valid(value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().Before(s.expires[sha256.Sum256([]byte(value))])
}

func (s *sessions) end(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.expires, sha256.Sum256([]byte(value)))
}

// sessionCookie names the cookie. Browsers keep a __Host- cookie from being
// set by anything but this host over HTTPS; the local door has no HTTPS.
func (s *server) sessionCookie() string {
	if s.Local {
		return "eve_local_session"
	}
	return "__Host-eve_session"
}

func (s *server) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: !s.Local, SameSite: http.SameSiteLaxMode})
}

func (s *server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(s.sessionCookie())
	return err == nil && s.sessions.valid(c.Value)
}

// requireLogin sends everybody without a session to the login page (SEC-08).
func (s *server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open := r.URL.Path == "/login" || r.URL.Path == loginPath || strings.HasPrefix(r.URL.Path, "/static/")
		if !open && !s.signedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireLAN is what the local door has instead of requireOwner: it serves
// addresses of the local network only, and nothing that was forwarded.
func (s *server) requireLAN(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		ip := peer.Addr().Unmap()
		forwarded := len(r.Header.Values("Cf-Ray"))+len(r.Header.Values("Cf-Connecting-Ip"))+len(r.Header.Values("X-Forwarded-For")) > 0
		if err != nil || forwarded || !(ip.IsPrivate() || ip.IsLoopback()) {
			s.Log.Warn("local door: refused", "source_ip", ip.String(), "forwarded", forwarded)
			s.Alerts.Notify("local_door_denied", map[string]string{"source_ip": ip.String()})
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, withCaller(r, caller{ip: ip.String()}))
	})
}

func (s *server) loginPage(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "login", "Sign in", nil)
}

func (s *server) startLogin(w http.ResponseWriter, r *http.Request) {
	state := randomState()
	s.setCookie(w, loginCookie, state, loginPath, int(stateLifetime/time.Second))
	http.Redirect(w, r, s.Discord.AuthorizeURL(state, s.PublicURL+loginPath), http.StatusSeeOther)
}

func (s *server) finishLogin(w http.ResponseWriter, r *http.Request) {
	s.setCookie(w, loginCookie, "", loginPath, -1) // a state works once
	q := r.URL.Query()
	if !stateMatches(r, loginCookie, q) || q.Get("code") == "" {
		http.Error(w, "This sign-in did not complete or has expired. Start again at /login.", http.StatusBadRequest)
		return
	}
	id, err := s.Discord.UserID(r.Context(), q.Get("code"), s.PublicURL+loginPath)
	if err != nil {
		s.Log.Error("panel: Discord sign-in failed", "err", err)
		http.Error(w, "Discord sign-in failed. Start again at /login.", http.StatusBadGateway)
		return
	}
	if id != s.DiscordOwner {
		c := callerOf(r)
		s.Log.Warn("panel: somebody else signed in through Discord", "discord_user", id, "source_ip", c.ip)
		s.Alerts.Notify("panel_login_denied", map[string]string{"discord_user": id, "source_ip": c.ip, "country": c.country})
		e := security.AuditEntry{At: s.Now(), Listener: s.listener(), AccessName: c.name, SourceIP: c.ip, Country: c.country, Outcome: "denied_discord", Args: id}
		if err := s.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
			s.Log.Error("audit log write failed", "err", err)
		}
		http.Error(w, "This Discord account may not use the panel.", http.StatusForbidden)
		return
	}
	if !s.sensitive(w, r, "panel_login", "") {
		return
	}
	s.setCookie(w, s.sessionCookie(), s.sessions.start(), "/", int(sessionLifetime/time.Second))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.sessionCookie()); err == nil {
		s.sessions.end(c.Value)
	}
	s.setCookie(w, s.sessionCookie(), "", "/", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// stateMatches compares the OAuth state a provider sent back with the one in
// the browser's cookie.
func stateMatches(r *http.Request, cookie string, q url.Values) bool {
	c, err := r.Cookie(cookie)
	return err == nil && c.Value != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(q.Get("state"))) == 1
}
