package web

import (
	"cmp"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	pageRows  = 100
	maxPage   = 10_000
	bansShown = 10 // the rest is folded away
	// backupLate allows one daily backup to be missed.
	backupLate = 48 * time.Hour
)

// pager is one page of a long list, by the address's query.
type pager struct {
	Page  int
	More  bool
	path  string
	query url.Values
}

func pageOf(r *http.Request) pager {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	return pager{Page: min(max(n, 1), maxPage), path: r.URL.Path, query: url.Values{}}
}

func (p pager) skip() int { return (p.Page - 1) * pageRows }

// cut takes off the one row more that was read to see whether there are more.
func (p *pager) cut(rows *[]store.AuditEntry) []store.AuditEntry {
	if p.More = len(*rows) > pageRows; p.More {
		*rows = (*rows)[:pageRows]
	}
	return *rows
}

func (p pager) link(n int) string {
	q := url.Values{"page": {strconv.Itoa(n)}}
	for k, v := range p.query {
		q[k] = v
	}
	return p.path + "?" + q.Encode()
}

// Newer and Older are the addresses of the pages next to this one.
func (p pager) Newer() string { return p.link(p.Page - 1) }
func (p pager) Older() string { return p.link(p.Page + 1) }

// choice is an option of a filter.
type choice struct {
	Value, Text string
	Chosen      bool
}

var (
	kindChoices = []choice{{Text: "Everything"}, {Value: store.AuditCalls, Text: "MCP calls"}, {Value: store.AuditActions, Text: "Actions on this website"},
		{Value: store.AuditRefused, Text: "Refused"}, {Value: store.AuditFailed, Text: "Failed"}}
	periodChoices = []choice{{Text: "All 90 days"}, {Value: "1", Text: "Last 24 hours"}, {Value: "7", Text: "Last 7 days"}, {Value: "30", Text: "Last 30 days"}}
)

// choose marks the chosen option; an unknown value chooses the first, all.
func choose(all []choice, value string) (list []choice, chosen string) {
	for _, c := range all {
		if c.Value == value {
			chosen = value
		}
	}
	for _, c := range all {
		c.Chosen = c.Value == chosen
		list = append(list, c)
	}
	return list, chosen
}

type auditRow struct {
	security.AuditEntry
	User   string
	Hidden bool // something was asked that is not the admin's business
}

type securityData struct {
	Bans, MoreBans         []security.Ban
	Unlisted               bool // there are bans beyond those
	People, Kinds, Periods []choice
	Source                 string
	Filtered               bool
	Rows                   []auditRow
	pager
}

// security shows bans, and everybody's entries in the audit log. What members
// asked for is theirs: it is left out with the size of the answer, which would
// tell how much they have.
func (s *adminPages) security(w http.ResponseWriter, r *http.Request) {
	users, err := s.users.List(r.Context())
	if err != nil {
		s.fail(w, "list users", err)
		return
	}
	names := map[string]string{}
	people := []choice{{Text: "Everyone"}}
	for _, u := range users {
		names[u.ID] = u.Name
		people = append(people, choice{Value: u.ID, Text: u.Name})
	}
	people = append(people, choice{Value: store.AuditNobody, Text: "Not signed in"}, choice{Value: store.AuditRemoved, Text: "Removed people"})

	q, d := r.URL.Query(), securityData{pager: pageOf(r)}
	var f store.AuditFilter
	var person, period string
	d.People, person = choose(people, q.Get("person"))
	d.Kinds, f.Kind = choose(kindChoices, q.Get("kind"))
	d.Periods, period = choose(periodChoices, q.Get("period"))
	d.Source = strings.TrimSpace(security.Sanitize(q.Get("address")))
	f.Source = d.Source
	if person == store.AuditNobody || person == store.AuditRemoved {
		f.Who = person
	} else {
		f.UserID = person
	}
	if days, err := strconv.Atoi(period); err == nil {
		f.Since = s.now().Add(-time.Duration(days) * 24 * time.Hour)
	}
	for k, v := range map[string]string{"person": person, "kind": f.Kind, "period": period, "address": f.Source} {
		if v != "" {
			d.query.Set(k, v)
		}
	}
	d.Filtered = len(d.query) > 0

	entries, err := s.audit.Find(r.Context(), f, pageRows+1, d.skip())
	if err != nil {
		s.fail(w, "read audit log", err)
		return
	}
	for _, e := range d.cut(&entries) {
		row := auditRow{AuditEntry: e}
		if e.UserID != "" {
			row.User = cmp.Or(names[e.UserID], "removed user")
		}
		if e.UserID != "" && e.UserID != who(r).ID {
			row.Hidden, row.Args, row.ResponseBytes = e.Args != "", "", 0
		}
		d.Rows = append(d.Rows, row)
	}
	if d.Bans, d.Unlisted, err = s.bans.List(r.Context()); err != nil {
		s.fail(w, "read bans", err)
		return
	}
	if len(d.Bans) > bansShown {
		d.Bans, d.MoreBans = d.Bans[:bansShown], d.Bans[bansShown:]
	}
	s.render(w, r, "security", "Security", d)
}

func (s *adminPages) removeBan(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimSpace(security.Sanitize(r.PostFormValue("addr")))
	if !s.sensitive(w, r, "ip_unbanned", addr) {
		return
	}
	lifted, err := s.bans.Remove(r.Context(), addr)
	if err != nil {
		s.fail(w, "remove ban", err)
		return
	}
	note := "unbanned"
	if !lifted {
		note = "not_banned"
	}
	s.back(w, r, "/admin/security", note)
}

// check is one line about the state of the server.
type check struct {
	verdict
	Name, Detail string
	At           time.Time
}

func backupCheck(last, now time.Time) check {
	c := check{Name: "Last backup", At: last}
	switch {
	case last.IsZero():
		c.verdict, c.Detail = verdict{"bad", "Never"}, "If this server's disk is lost, everybody's data and settings are gone. The README says how to set up backups."
	case now.Sub(last) > backupLate:
		c.verdict, c.Detail = verdict{"warn", "Too long ago"}, "Backups should run every day. Check the task that makes them."
	default:
		c.verdict = verdict{"good", "Recent"}
	}
	return c
}

func (s *adminPages) server(w http.ResponseWriter, r *http.Request) {
	cut, err := s.state.CutOff(r.Context())
	if err != nil {
		s.fail(w, "read cut-off", err)
		return
	}
	build, err := s.items.RefBuild(r.Context())
	if err != nil {
		s.fail(w, "read the item list's build", err)
		return
	}
	last, err := s.state.LastBackup(r.Context())
	if err != nil {
		s.fail(w, "read the last backup", err)
		return
	}
	access := check{verdict{"good", "Open"}, "Access", "People can sign in, and their data is kept up to date.", time.Time{}}
	if cut {
		access = check{verdict{"warn", "Everyone is cut off"}, "Access", "Let them back in on the People page.", time.Time{}}
	}
	items := check{verdict{"good", "Loaded"}, "Item list", "EVE's items and skills, build " + security.Sanitize(build) + ".", time.Time{}}
	if build == "" {
		items = check{verdict{"warn", "Not loaded yet"}, "Item list", "Skill names and ship checks don't work without it. It is tried again every 10 minutes.", time.Time{}}
	}
	alerts := check{verdict{"good", "On"}, "Alerts", "Sign-ins, bans and other sensitive actions are sent to your Discord channel.", time.Time{}}
	if !s.alertsOn {
		alerts = check{verdict{"warn", "Off"}, "Alerts", "Nobody hears about an intrusion. Set ALERT_DISCORD_WEBHOOK and restart the server.", time.Time{}}
	}
	s.render(w, r, "server", "Server", struct {
		Checks  []check
		Version string
	}{[]check{access, backupCheck(last, s.now()), alerts, items}, s.version})
}
