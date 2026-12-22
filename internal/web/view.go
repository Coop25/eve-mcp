package web

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/security"
)

// recorder is the audit log for those who may write to it but not read it.
type recorder interface {
	Record(ctx context.Context, e security.AuditEntry) error
}

// view is what every page has: rendering, and putting actions on record.
type view struct {
	local        bool
	now          func() time.Time
	log          *slog.Logger
	alerts       *security.Alerter
	record       recorder
	lockout      *security.Lockout
	userLockouts *security.UserLockouts
	pages        map[string]*template.Template
}

type (
	callerKey  struct{}
	sessionKey struct{}
)

// caller is where a request came from.
type caller struct{ ip, country string }

func withCaller(r *http.Request, c caller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
}

func callerOf(r *http.Request) caller {
	c, _ := r.Context().Value(callerKey{}).(caller)
	return c
}

// signedIn is the user behind a request and their session cookie's value.
type signedIn struct {
	user    accounts.User
	session string
}

func signedInOf(r *http.Request) signedIn {
	s, _ := r.Context().Value(sessionKey{}).(signedIn)
	return s
}

// who is the signed-in user, the zero User when there is none.
func who(r *http.Request) accounts.User { return signedInOf(r).user }

func sessionOf(r *http.Request) string { return signedInOf(r).session }

func (s *view) listener() string {
	if s.local {
		return security.ListenerLocal
	}
	return security.ListenerPanel
}

// page is what every template gets.
type page struct {
	Title          string
	Local          bool
	SignedIn       bool // false on the login page, which has no menu
	Admin          bool
	User           string
	LockedUntil    time.Time // zero unless MCP is locked for this user
	AllLockedUntil time.Time // zero unless it is for everybody; admin only
	Data           any
}

func (s *view) render(w http.ResponseWriter, r *http.Request, name, title string, data any) {
	s.renderStatus(w, r, http.StatusOK, name, title, data)
}

func (s *view) renderStatus(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	u := who(r)
	p := page{Title: title, Local: s.local, SignedIn: u.ID != "", Admin: u.Admin, User: u.Name, Data: data}
	if u.ID != "" {
		if locked, until := s.userLockouts.Locked(u.ID); locked {
			p.LockedUntil = until
		}
	}
	if u.Admin {
		if locked, until := s.lockout.Locked(); locked {
			p.AllLockedUntil = until
		}
	}
	var b bytes.Buffer
	if err := s.pages[name].Execute(&b, p); err != nil {
		s.fail(w, "render "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = b.WriteTo(w)
}

// fail logs err and answers 500 without details.
func (s *view) fail(w http.ResponseWriter, what string, err error) {
	s.log.Error("panel: "+what+" failed", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// note puts something on record that does not depend on it.
func (s *view) note(r *http.Request, e security.AuditEntry) {
	c := callerOf(r)
	e.At, e.Listener, e.SourceIP, e.Country = s.now(), s.listener(), c.ip, c.country
	if err := s.record.Record(context.WithoutCancel(r.Context()), e); err != nil {
		s.log.Error("audit log write failed", "err", err)
	}
}

// sensitive is sensitiveBy for the signed-in user.
func (s *view) sensitive(w http.ResponseWriter, r *http.Request, action, detail string) bool {
	return s.sensitiveBy(w, r, who(r), action, detail)
}

// sensitiveBy puts an action on record and tells the admin before it happens:
// if it is not the user acting, this is how they find out. false means it
// could not be recorded, so it must not happen; the answer is already sent.
// What members did it to, such as a character, is not told.
func (s *view) sensitiveBy(w http.ResponseWriter, r *http.Request, u accounts.User, action, detail string) bool {
	c := callerOf(r)
	err := s.record.Record(r.Context(), security.AuditEntry{At: s.now(), UserID: u.ID, Listener: s.listener(), SourceIP: c.ip, Country: c.country,
		Tool: "(" + action + ")", Outcome: "requested", Args: detail})
	if err != nil {
		s.fail(w, "audit "+action, err)
		return false
	}
	fields := map[string]string{"user": u.Name, "source_ip": c.ip}
	if detail != "" && u.Admin {
		fields["detail"] = detail
	}
	s.log.Info("panel action", "action", action, "user", u.ID, "source_ip", c.ip)
	s.alerts.Send(r.Context(), action, fields)
	return true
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
