package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

func (f *fixture) record(e security.AuditEntry) {
	f.t.Helper()
	if e.At.IsZero() {
		e.At = time.Now()
	}
	if err := f.audit.Record(ctx, e); err != nil {
		f.t.Fatal(err)
	}
}

// healthy gives u a character whose data is all fresh.
func (f *fixture) healthy(u accounts.User, id int64, name string) {
	f.t.Helper()
	f.Character(u, id, name)
	c, err := f.Of(u).Store.GetCharacter(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	c.Scopes = perms.Core
	if err := f.Of(u).Store.UpsertCharacter(ctx, c); err != nil {
		f.t.Fatal(err)
	}
	for _, ep := range syncer.Endpoints {
		f.state(u, store.SyncState{CharacterID: id, Endpoint: ep.Name, LastOK: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Minute)})
	}
}

func (f *fixture) state(u accounts.User, st store.SyncState) {
	f.t.Helper()
	if err := f.Of(u).Store.PutSyncState(ctx, st); err != nil {
		f.t.Fatal(err)
	}
}

// has checks a page for texts; one that starts with "!" must not be there.
func has(t *testing.T, name, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		not := strings.HasPrefix(text, "!")
		if strings.Contains(body, strings.TrimPrefix(text, "!")) == not {
			t.Errorf("%s: %s", name, text)
		}
	}
}

func TestOverview_SaysWhatToDo(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	has(t, "empty", f.get("/").Body.String(), "No characters yet", "Add character", "!Needs attention")

	f.healthy(f.A, 7, "Zed")
	has(t, "not connected", f.get("/").Body.String(), "Your data is up to date", "No program is connected", `href="/connect"`)
	f.Login(f.A)
	has(t, "healthy", f.get("/").Body.String(), "Your data is up to date", "!Needs attention", "not used yet")

	f.state(f.A, store.SyncState{CharacterID: 7, Endpoint: "skills", LastOK: time.Now().Add(-3 * time.Hour), ExpiresAt: time.Now().Add(-2 * time.Hour)})
	has(t, "late", f.get("/").Body.String(), "Some of your data is out of date", "Needs attention", "Zed is late", "Late: due", "2 hours ago")

	c, _ := f.Of(f.A).Store.GetCharacter(ctx, 7)
	if _, err := f.Of(f.A).Store.MarkRevoked(ctx, 7, c.RefreshTokenEnc); err != nil {
		t.Fatal(err)
	}
	has(t, "revoked", f.get("/").Body.String(), "Your data is out of date", "Zed has to be authorized again", "Updates have stopped")
}

func TestSync_SaysWhatHappened(t *testing.T) {
	f := setup(t)
	f.healthy(f.Admin, 7, "Zed")
	for note, err := range map[string]error{"has been fetched": nil, "Not everything could be fetched": errors.New("esi: HTTP 503")} {
		f.srv.user.syncNow = func(_ context.Context, _ *accounts.Space, _ int64) error { return err }
		c := cookieNamed(f.post("/characters/7/sync"), "note")
		if c == nil {
			t.Fatal("no note")
		}
		r := newRequest("GET", "/", nil)
		r.AddCookie(c)
		w := f.do(r)
		has(t, note, w.Body.String(), note, "!HTTP 503")
		if left := cookieNamed(w, "note"); left != nil {
			t.Error("the note stays")
		}
	}
	r := newRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: noteCookie, Value: "Send your ISK to Bert"})
	has(t, "made-up note", f.do(r).Body.String(), "!Bert", `!class="note"`)
}

func TestActivity_Pages(t *testing.T) {
	f := setup(t)
	for i := range pageRows + 3 {
		f.record(security.AuditEntry{UserID: f.A.ID, Listener: security.ListenerPublic, Tool: "get_skills", Outcome: "ok", Args: fmt.Sprintf(`{"character":"call-%d-"}`, i)})
		f.record(security.AuditEntry{UserID: f.B.ID, Listener: security.ListenerPublic, Tool: "get_skills", Outcome: "ok", Args: "bravo"})
	}
	f.as(f.A)
	has(t, "first page", f.get("/activity").Body.String(), "call-102-", "call-3-", "!call-2-", "!bravo", `href="/activity?page=2"`, "Read a character&#39;s skills")
	has(t, "second page", f.get("/activity?page=2").Body.String(), "!call-3-", "call-2-", "call-0-", "!bravo", "!Older")
	for _, p := range []string{"x", "-1", "0", "99999999999999999999"} {
		if w := f.get("/activity?page=" + p); w.Code != 200 {
			t.Errorf("page %s: %d", p, w.Code)
		}
	}
}

// What members have in EVE is on none of the admin's pages, nor how much.
func TestAdminPages_NothingOfMembersData(t *testing.T) {
	f := setup(t)
	f.healthy(f.A, 2012345678, "Alpha")
	f.healthy(f.A, 2012345679, "Alpine")
	f.state(f.A, store.SyncState{CharacterID: 2012345678, Endpoint: "skills", LastError: "Alpha trouble", Failures: 9})
	if err := f.Of(f.A).Store.ReplaceSkills(ctx, 2012345678, store.SkillSet{TotalSP: 87654321, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.record(security.AuditEntry{UserID: f.A.ID, Listener: security.ListenerPublic, Tool: "get_skills", Outcome: "ok", Args: "Alpha", ResponseBytes: 48151})
	pages := []string{"/admin", "/admin/server", "/admin/security", "/admin/security?person=" + f.A.ID, "/admin/security?kind=calls&address=Alpha"}
	read := func() (all string) {
		for _, p := range pages {
			w := f.get(p)
			if w.Code != 200 {
				t.Fatalf("%s: %d", p, w.Code)
			}
			all += w.Body.String()
		}
		return all
	}
	// The filter's own field says what was typed.
	all := strings.ReplaceAll(read(), `name="address" value="Alpha"`, "")
	has(t, "the admin's pages", all, "Anna", "Read a character", "!Alpha", "!Alpine", "!20123456", "!87654321", "!87,654,321", "!48151", "!up to date\"", "!out of date", "!trouble")

	// Were the data gone or unhealthy, People would be the same.
	before := f.get("/admin").Body.String()
	for _, id := range []int64{2012345678, 2012345679} {
		if err := f.Of(f.A).RemoveCharacter(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if f.get("/admin").Body.String() != before {
		t.Error("People tells whether a member has characters")
	}
}

func TestSecurity_Filters(t *testing.T) {
	f := setup(t)
	now := time.Now()
	for _, e := range []security.AuditEntry{
		{UserID: f.A.ID, Listener: "public", Tool: "get_skills", Outcome: "ok", SourceIP: "192.0.2.11", Args: "192.0.2.99", At: now},
		{UserID: f.B.ID, Listener: "public", Tool: "can_fly", Outcome: "timeout", SourceIP: "192.0.2.12", At: now.Add(-3 * 24 * time.Hour)},
		{UserID: f.Admin.ID, Listener: "panel", Tool: "(cut_off)", Outcome: "requested", SourceIP: "192.0.2.13", At: now.Add(-20 * 24 * time.Hour)},
		{Listener: "panel", Outcome: "denied_discord", SourceIP: "198.51.100.14", At: now.Add(-40 * 24 * time.Hour)},
		{UserID: "gone", Listener: "panel", Tool: "(panel_login)", Outcome: "requested", SourceIP: "198.51.100.15", At: now},
	} {
		f.record(e)
	}
	for q, want := range map[string]string{
		"":                               "11 12 13 14 15",
		"person=" + f.A.ID:               "11",
		"person=nobody":                  "14",
		"person=removed":                 "15",
		"kind=calls":                     "11 12",
		"kind=actions":                   "13 15",
		"kind=refused":                   "14",
		"kind=failed":                    "12",
		"address=198.51.100.":            "14 15",
		"address=+192.0.2.12+":           "12",
		"address=192.0.2.99":             "", // only in what Anna asked for
		"period=1":                       "11 15",
		"period=7":                       "11 12 15",
		"period=30&kind=actions":         "13 15",
		"args=192.0.2.99":                "11 12 13 14 15",
		"person=x&kind=args&period=1000": "11 12 13 14 15",
	} {
		body := f.get("/admin/security?" + q).Body.String()
		var got []string
		for n := 11; n <= 15; n++ {
			if regexp.MustCompile(fmt.Sprintf(`data-label="From"[^>]*>[0-9.]+\.%d `, n)).MatchString(body) {
				got = append(got, fmt.Sprint(n))
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%q: %s, want %s", q, s, want)
		}
	}
	has(t, "choices stay", f.get("/admin/security?person="+f.A.ID+"&kind=calls&address=192").Body.String(),
		`value="`+f.A.ID+`" selected`, `value="calls" selected`, `name="address" value="192"`, "Show all")
}

func TestSecurity_PagesKeepTheFilter(t *testing.T) {
	f := setup(t)
	for range pageRows + 1 {
		f.record(security.AuditEntry{UserID: f.A.ID, Listener: "public", Tool: "get_skills", Outcome: "ok", SourceIP: "192.0.2.11"})
	}
	q := url.Values{"person": {f.A.ID}, "page": {"2"}}.Encode()
	has(t, "first", f.get("/admin/security?person="+f.A.ID).Body.String(), `href="/admin/security?`+strings.ReplaceAll(q, "&", "&amp;")+`"`)
	has(t, "second", f.get("/admin/security?"+q).Body.String(), "Page 2", "Newer", "!Older")
}

func TestServerPage(t *testing.T) {
	f := setup(t)
	page := func() string { return f.get("/admin/server").Body.String() }
	has(t, "new", page(), "Version 1.2.3", "Not loaded yet", "Never", "</span>\n<h2>Alerts</h2>\n<div><strong>On", "!cut off")
	if err := f.ref.ReplaceRefData(ctx, "3142455", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Shared().SetLastBackup(ctx, time.Now().Add(-20*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := f.CutOff(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.srv.admin.alertsOn = false
	has(t, "later", page(), "build 3142455", "Recent", "20 hours ago", "ALERT_DISCORD_WEBHOOK", "Everyone is cut off")
}

func TestBackupCheck(t *testing.T) {
	for age, tone := range map[time.Duration]string{time.Hour: "good", 47 * time.Hour: "good", 49 * time.Hour: "warn"} {
		if c := backupCheck(noon.Add(-age), noon); c.Tone != tone {
			t.Errorf("%v: %+v", age, c)
		}
	}
	if c := backupCheck(time.Time{}, noon); c.Tone != "bad" {
		t.Errorf("never: %+v", c)
	}
}

func TestPeople_WhatWasTypedStays(t *testing.T) {
	f := setup(t)
	has(t, "add", f.post("/admin/users", "name", "Cleo", "discord_id", "cleo#1").Body.String(), `value="Cleo"`, `value="cleo#1"`, "!manage\" open")
	has(t, "edit", f.post("/admin/users/"+f.A.ID+"/edit", "name", strings.Repeat("Annabel", 9)).Body.String(), `value="AnnabelAnnabel`, `value="Bert"`, "manage\" open")
	has(t, "remove", f.post("/admin/users/"+f.A.ID+"/remove", "confirm", "x").Body.String(), `value="Anna"`, "manage\" open")
}

// The policy allows no inline style or script, so one would only not work.
func TestPages_NothingInline(t *testing.T) {
	inline := regexp.MustCompile(`(?i)<style|<script(?: [^>]*)?>[^<]|<script>|\sstyle=|\son[a-z]+=|(?:src|href|action)="(?:data|javascript|http:)`)
	for _, local := range []bool{false, true} {
		f := setupPanel(t, local)
		f.Character(f.Admin, 7, "Zed")
		f.Login(f.Admin)
		f.record(security.AuditEntry{UserID: f.Admin.ID, Listener: "public", Tool: "x", Outcome: "y", Args: "z"})
		pages := []string{"/", "/dashboard", "/dashboard?character=7&q=x", "/characters/7/options", "/connect", "/activity", "/admin", "/admin/security", "/admin/server", "/login"}
		if !local {
			f.ask(f.Admin, 7, mailTo("Kim", "Hi", "<b>x</b>"))
			pages = append(pages, "/approvals", authorize(nil), authorize(func(q url.Values) { q.Del("state"); q.Set("client_id", "x") }), "/callback")
		}
		for _, p := range pages {
			body := f.get(p).Body.String()
			if !strings.Contains(body, "</html>") || strings.Contains(body, "ZgotmplZ") {
				t.Errorf("%s is not whole", p)
			}
			if m := inline.FindString(body); m != "" {
				t.Errorf("%s has %q", p, m)
			}
			if n := strings.Count(body, "<h1>"); n != 1 {
				t.Errorf("%s has %d headings", p, n)
			}
			if !strings.Contains(body, `<meta name="referrer" content="same-origin">`) {
				t.Errorf("%s: forms would send no Origin", p)
			}
		}
	}
}

func TestAsked(t *testing.T) {
	for args, want := range map[string]string{
		"": "", "plain": "plain", "111222333444555666": "111222333444555666",
		`{"character_id":2012345678,"filter":"gun"}`: "character id: 2012345678\nfilter: gun",
		`{"characters":["A","B"],"x":{"y":1}}`:       "characters: A, B\nx: {\"y\":1}",
		`{"broken`:                                   `{"broken`,
	} {
		if got := asked(args); got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
}
