package web

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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
	local  bool
	now    func() time.Time
	log    *slog.Logger
	alerts *security.Alerter
	record recorder
	pages  map[string]*template.Template
}

// notes are what a page can say about the action that led to it. The browser
// carries only the key, so nobody can make a page say something else.
var notes = map[string]string{
	"synced":          "Whatever was due has been fetched. EVE has new data only at the times shown.",
	"syncing":         "Still fetching. Reload this page in a moment.",
	"sync_failed":     "Not everything could be fetched. It is tried again by itself.",
	"removed_char":    "The character and its data were removed.",
	"labeled":         "The label was saved.",
	"options":         "The options were saved.",
	"action_done":     "Approved, and EVE did it.",
	"action_failed":   "Approved, but EVE did not do it. See below why.",
	"action_unknown":  "Approved, but EVE gave no clear answer. Look in the game whether it happened.",
	"action_rejected": "Rejected. Nothing was sent.",
	"action_decided":  "Nothing was done just now: this was decided before, or is void. See below.",
	"action_blocked":  "Not approved. See below why.",

	"route_nobody":  "Nothing was sent: tick at least one character.",
	"route_nowhere": "Nothing was sent: write or choose where to go.",
	"route_which":   "Nothing was sent: more than one place was given. Clear all but one.",
	"route_choose":  "Nothing was sent yet: no place is called exactly that. Choose one of those that have it in their name.",
	"find_short":    "Write at least three letters of the name to find places.",

	"disconnected": "Disconnected. That program has to log in again.",

	"user_added":     "Added. They can sign in with Discord now.",
	"user_edited":    "Saved. They have to sign in again.",
	"user_suspended": "Suspended. Nothing works for them until you restore them.",
	"user_restored":  "Restored. They can sign in again.",
	"user_removed":   "Removed, with all their data.",
	"mcp_ended":      "Disconnected. Their programs have to log in again.",
	"mcp_ended_all":  "Everyone's programs are disconnected and have to log in again.",
	"cut_off":        "Everyone is cut off.",
	"let_in":         "Everyone can sign in again.",
	"unbanned":       "The ban was lifted.",
	"not_banned":     "That address is not banned.",
}

const noteCookie = "eve_note"

// back leads to a page after an action and has it say so.
func (s *view) back(w http.ResponseWriter, r *http.Request, to, note string) {
	s.setCookie(w, noteCookie, note, "/", 60)
	http.Redirect(w, r, to, http.StatusSeeOther)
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
	Title    string
	Path     string
	Local    bool
	SignedIn bool // false on the login page
	Menu     bool
	Admin    bool
	User     string
	Note     string
	Waiting  int // actions to decide on; not known on the admin's pages
	Data     any
}

func (s *view) render(w http.ResponseWriter, r *http.Request, name, title string, data any) {
	s.renderStatus(w, r, http.StatusOK, name, title, data)
}

func (s *view) renderStatus(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	u := who(r)
	p := page{Title: title, Path: r.URL.Path, Local: s.local, SignedIn: u.ID != "", Menu: u.ID != "" && name != "consent", Admin: u.Admin, User: u.Name, Waiting: waitingOf(r), Data: data}
	if c, err := r.Cookie(noteCookie); err == nil && p.SignedIn {
		p.Note = notes[c.Value]
		s.setCookie(w, noteCookie, "", "/", -1)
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

// message shows why something did not work, and the way back.
func (s *view) message(w http.ResponseWriter, r *http.Request, status int, title, text string) {
	s.renderStatus(w, r, status, "message", title, struct {
		Title, Text string
		SignedIn    bool
	}{title, text, who(r).ID != ""})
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
	if !u.Admin && strings.HasPrefix(action, "character_") {
		return true // which and how many they have is not the admin's business (SEC-73)
	}
	fields := map[string]string{"user": u.Name, "source_ip": c.ip}
	if detail != "" && u.Admin {
		fields["detail"] = detail
	}
	s.log.Info("panel action", "action", action, "user", u.ID, "source_ip", c.ip)
	s.alerts.Send(r.Context(), action, fields)
	return true
}

func funcs(now func() time.Time) template.FuncMap {
	return template.FuncMap{
		"commas":  commas,
		"isk":     iskTag,
		"iskText": isk,
		"at":      func(t time.Time) template.HTML { return timeTag(t, utc(t), "data-local") },
		"ago": func(t time.Time) template.HTML {
			text := "just now"
			if d := duration(now().Sub(t)); d != "" {
				text = d + " ago"
			}
			return timeTag(t, text, "")
		},
		// in is for what happens at t, or should have by now.
		"in": func(t time.Time) template.HTML {
			text := "in a moment"
			if d := duration(t.Sub(now())); d != "" {
				text = "in " + d
			}
			return timeTag(t, text, "")
		},
		"link": func(path, to, text string) any {
			return struct {
				To, Text string
				Here     bool
			}{to, text, path == to}
		},
		"tone": itemState.tone,
		// option adds whether a row can't be turned on, on the local door.
		"option": func(o optionRow, local bool) any {
			return struct {
				optionRow
				Off bool
			}{o, local && !o.On && o.Lacks}
		},
		"counted": func(text string, n int) string {
			if n == 0 {
				return text
			}
			return fmt.Sprintf("%s (%d)", text, n)
		},
		"ban":     banReason,
		"deed":    deed,
		"outcome": outcome,
		"asked":   asked,
	}
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") + " UTC" }

// timeTag shows a time as text and, on hovering, exactly. The script turns UTC
// into the reader's own time, in the text as well where local is "data-local".
func timeTag(t time.Time, text, local string) template.HTML {
	if t.IsZero() {
		return "Never"
	}
	return template.HTML(fmt.Sprintf(`<time datetime="%s" title="%s" %s>%s</time>`, t.UTC().Format(time.RFC3339), utc(t), local, text))
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
