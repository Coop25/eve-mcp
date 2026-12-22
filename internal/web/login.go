package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	sessionLifetime = 12 * time.Hour
	loginCookie     = "eve_login"
	loginPath       = "/login/callback"
	nextCookie      = "eve_next" // where to go after the login
	maxNext         = 3 << 10    // so that it fits in a cookie

	suspendedText = "This account is suspended."
)

// Discord is the part of discord.Client the panel uses.
type Discord interface {
	AuthorizeURL(state, redirect string) string
	Identify(ctx context.Context, code, redirect string) (discord.User, error)
}

type session struct {
	userID  string
	epoch   int64 // the user's when it began; it ends when theirs moves on
	expires time.Time
}

// sessions are the browsers signed in through Discord. They live in memory:
// a restart, or closing the local door, signs everybody out.
type sessions struct {
	now func() time.Time

	mu sync.Mutex
	m  map[[sha256.Size]byte]session // by hash of the cookie's value
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, m: map[[sha256.Size]byte]session{}}
}

func (s *sessions) start(u accounts.User) (value string) {
	value = randomState()
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.m {
		if !now.Before(v.expires) {
			delete(s.m, k)
		}
	}
	s.m[sha256.Sum256([]byte(value))] = session{userID: u.ID, epoch: u.Epoch, expires: now.Add(sessionLifetime)}
	return value
}

func (s *sessions) get(value string) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[sha256.Sum256([]byte(value))]
	return v, ok && s.now().Before(v.expires)
}

func (s *sessions) end(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, sha256.Sum256([]byte(value)))
}

// sessionCookie names the cookie. Browsers keep a __Host- cookie from being
// set by anything but this host over HTTPS; the local door has no HTTPS.
func (s *view) sessionCookie() string {
	if s.local {
		return "eve_local_session"
	}
	return "__Host-eve_session"
}

func (s *view) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: !s.local, SameSite: http.SameSiteLaxMode})
}

// identify finds out whose session a request belongs to. The user is read
// again each time, so whoever was suspended, edited, cut off or removed is
// signed out by then (SEC-08).
func (s *server) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(s.sessionCookie()); err == nil {
			if u, ok := s.userOf(r.Context(), c.Value); ok {
				r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, signedIn{user: u, session: c.Value}))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) userOf(ctx context.Context, value string) (accounts.User, bool) {
	v, ok := s.sessions.get(value)
	if !ok {
		return accounts.User{}, false
	}
	u, ok, err := s.Users.Get(ctx, v.userID)
	if err == nil && ok {
		if ok = u.Epoch == v.epoch && s.mayEnter(u); ok {
			ok, err = s.Users.MayUsePanel(ctx, u)
		}
	}
	if err != nil { // the session may be fine; this request is not
		s.log.Error("panel: session not checked", "err", err)
		return accounts.User{}, false
	}
	if !ok {
		s.sessions.end(value)
		return accounts.User{}, false
	}
	return u, true
}

// mayEnter keeps the local door to the admin.
func (s *server) mayEnter(u accounts.User) bool { return !s.Local || u.Admin }

// requireLAN is what the local door has instead of requireServedAddress: it
// serves addresses of the local network only, and nothing that was forwarded.
func (s *server) requireLAN(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		ip := peer.Addr().Unmap()
		forwarded := len(r.Header.Values("Cf-Ray"))+len(r.Header.Values("Cf-Connecting-Ip"))+len(r.Header.Values("X-Forwarded-For")) > 0
		if err != nil || forwarded || !(ip.IsPrivate() || ip.IsLoopback()) {
			s.log.Warn("local door: refused", "source_ip", ip.String(), "forwarded", forwarded)
			s.alerts.Notify("local_door_denied", map[string]string{"source_ip": ip.String()})
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, withCaller(r, caller{ip: ip.String()}))
	})
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	if !isNext(next) {
		next = ""
	}
	s.render(w, r, "login", "Sign in", struct{ Next string }{next})
}

// isNext reports whether a login may lead to v: only to where MCP clients are
// connected, which is on this host.
func isNext(v string) bool {
	return strings.HasPrefix(v, oauth.AuthorizePath+"?") && len(v) <= maxNext
}

func (s *server) startLogin(w http.ResponseWriter, r *http.Request) {
	state := randomState()
	s.setCookie(w, loginCookie, state, loginPath, int(stateLifetime/time.Second))
	if next := r.PostFormValue("next"); isNext(next) && !s.Local {
		s.setCookie(w, nextCookie, base64.RawURLEncoding.EncodeToString([]byte(next)), loginPath, int(stateLifetime/time.Second))
	} else {
		s.setCookie(w, nextCookie, "", loginPath, -1)
	}
	http.Redirect(w, r, s.Discord.AuthorizeURL(state, s.PublicURL+loginPath), http.StatusSeeOther)
}

func (s *server) finishLogin(w http.ResponseWriter, r *http.Request) {
	s.setCookie(w, loginCookie, "", loginPath, -1) // a state works once
	q := r.URL.Query()
	if !stateMatches(r, loginCookie, q) || q.Get("code") == "" {
		s.message(w, r, http.StatusBadRequest, "You are not signed in", "This sign-in did not complete or has expired. Start again.")
		return
	}
	id, err := s.Discord.Identify(r.Context(), q.Get("code"), s.PublicURL+loginPath)
	if errors.Is(err, discord.ErrRejected) {
		s.loginFailed(r, "denied_discord_code", "")
		s.message(w, r, http.StatusForbidden, "You are not signed in", "Discord did not accept this sign-in. Start again.")
		return
	}
	if err != nil {
		s.log.Error("panel: Discord sign-in failed", "err", err)
		s.message(w, r, http.StatusBadGateway, "You are not signed in", "Discord sign-in failed. Try again in a few minutes.")
		return
	}
	u, ok, err := s.Users.ByDiscord(r.Context(), id.ID)
	if err != nil {
		s.fail(w, "find the user", err)
		return
	}
	if !ok {
		s.loginFailed(r, "denied_discord", id.ID)
		s.message(w, r, http.StatusForbidden, "No access", "This Discord account may not use the panel. Only people the admin has added can sign in.")
		return
	}
	// From here on it is a user, so a refusal is not a failed sign-in.
	may, err := s.Users.MayUsePanel(r.Context(), u)
	if err != nil {
		s.fail(w, "check the user", err)
		return
	}
	refusal, outcome := "", ""
	switch {
	case u.Suspended:
		refusal, outcome = suspendedText, "denied_stopped"
	case !may:
		refusal, outcome = "Access is paused for everybody. Ask the admin.", "denied_stopped"
	case !s.mayEnter(u):
		refusal, outcome = "Only the admin can use the local door.", "denied_local"
	}
	if refusal != "" {
		s.note(r, security.AuditEntry{UserID: u.ID, Tool: "(panel_login)", Outcome: outcome})
		s.message(w, r, http.StatusForbidden, "No access", refusal)
		return
	}
	if !s.sensitiveBy(w, r, u, "panel_login", "") {
		return
	}
	if ip, _ := security.Source(r); !s.Local {
		s.Bans.Succeeded(ip)
	}
	s.setCookie(w, s.sessionCookie(), s.sessions.start(u), "/", int(sessionLifetime/time.Second))
	to := "/"
	if c, err := r.Cookie(nextCookie); err == nil {
		s.setCookie(w, nextCookie, "", loginPath, -1)
		if next, err := base64.RawURLEncoding.DecodeString(c.Value); err == nil && isNext(string(next)) {
			to = string(next)
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// loginFailed records a sign-in by nobody we know.
func (s *server) loginFailed(r *http.Request, outcome, discordID string) {
	c := callerOf(r)
	s.log.Warn("panel: sign-in refused", "outcome", outcome, "discord_user", discordID, "source_ip", c.ip)
	s.alerts.Notify("panel_login_denied", map[string]string{"discord_user": discordID, "source_ip": c.ip, "country": c.country})
	s.refused(r, outcome, discordID)
}

// refused records a failure that, on the public panel, counts towards a ban
// (SEC-17).
func (s *server) refused(r *http.Request, outcome, detail string) {
	s.note(r, security.AuditEntry{Outcome: outcome, Args: detail})
	if s.Local {
		return
	}
	ip, country := security.Source(r)
	if _, err := s.Bans.Fail(r.Context(), ip, country); err != nil {
		s.log.Error("ban not stored", "err", err)
	}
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
