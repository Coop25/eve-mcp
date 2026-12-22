package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/actions"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// fakeEVE notes what is sent to EVE.
type fakeEVE struct {
	mu   sync.Mutex
	sent []string // user/character method path body
	err  error
	slow time.Duration
}

func (e *fakeEVE) call(_ context.Context, sp *accounts.Space, id int64, r syncer.Call) (esi.Meta, error) {
	time.Sleep(e.slow)
	b, _ := json.Marshal(r.Body)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent = append(e.sent, fmt.Sprintf("%s/%d %s %s %s", sp.UserID(), id, r.Method, r.Path, b))
	return esi.Meta{}, e.err
}

func (e *fakeEVE) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sent
}

// actor gives u a character that may do everything.
func (f *fixture) actor(u accounts.User, id int64, name string) {
	f.t.Helper()
	f.Character(u, id, name)
	c, err := f.Of(u).Store.GetCharacter(ctx, id)
	if err == nil {
		c.Scopes = perms.Scopes(perms.Options)
		err = f.Of(u).Store.UpsertCharacter(ctx, c)
	}
	if err == nil {
		err = f.Of(u).Store.SetOptions(ctx, id, perms.Options, store.Synced{})
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func mailTo(name, subject, text string) *actions.SendMail {
	return &actions.SendMail{Mail: actions.Mail{To: []actions.Target{{ID: 11, Name: name, Type: actions.Character}}, Subject: subject, Text: text}}
}

// ask puts an action down, some time ago, and returns its ID.
func (f *fixture) askAgo(ago time.Duration, u accounts.User, id int64, b actions.Body) string {
	f.t.Helper()
	at, st := time.Now().Add(-ago), f.Of(u).Store
	if err := st.SetOptions(ctx, id, perms.Options, store.Synced{}); err != nil {
		f.t.Fatal(err)
	}
	have := map[string]bool{}
	before, _ := st.WaitingActions(ctx, at)
	for _, a := range before {
		have[a.ID] = true
	}
	if err := actions.Ask(ctx, st, id, b, at); err != nil {
		f.t.Fatal(err)
	}
	l, err := st.WaitingActions(ctx, at)
	for _, a := range l {
		if !have[a.ID] {
			return a.ID
		}
	}
	f.t.Fatal(l, err)
	return ""
}

func (f *fixture) ask(u accounts.User, id int64, b actions.Body) string { return f.askAgo(0, u, id, b) }

func (f *fixture) actionState(u accounts.User, id string) string {
	f.t.Helper()
	a, err := f.Of(u).Store.Action(ctx, id, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return a.State
}

func noteOf(w *httptest.ResponseRecorder) string {
	if c := cookieNamed(w, noteCookie); c != nil {
		return c.Value
	}
	return ""
}

func TestApprovals_ShowsEverythingAsItIsSent(t *testing.T) {
	f := setup(t)
	f.actor(f.A, 7, "Zed")
	text := "Hi <script>alert(1)</script> <a href=\"https://evil.example\">https://good.example</a>\n" + strings.Repeat("word ", 1900) + "THE-VERY-END"
	m := mailTo("Kim", "Subject <img src=x>", text)
	m.To = append(m.To, actions.Target{ID: 12, Name: "Kim", Type: actions.Corporation})
	id := f.ask(f.A, 7, m)
	f.as(f.A)
	body := f.get("/approvals").Body.String()
	has(t, "page", body, "Send a mail", "Zed", "Kim (character, EVE ID 11)\nKim (corporation, EVE ID 12)", "Subject &lt;img src=x&gt;",
		"&lt;script&gt;alert(1)&lt;/script&gt; &lt;a href=&#34;https://evil.example&#34;&gt;https://good.example&lt;/a&gt;", "THE-VERY-END", "formatting codes", "whole group", "CSPA",
		"/approvals/"+id+"/approve", "/approvals/"+id+"/reject", "!<script>alert", "!<img src=x", "!<a href=\"https://evil", "Approvals (1)")
	if strings.Index(body, "THE-VERY-END") > strings.Index(body, id+"/approve") {
		t.Error("the button is above the end of the text")
	}
	has(t, "overview", f.get("/").Body.String(), "1 action waits for your decision", "Approvals (1)")
	if len(f.eve.all()) != 0 {
		t.Errorf("looking sent %v", f.eve.all())
	}
	f.as(f.B)
	has(t, "Bert", f.get("/approvals").Body.String()+f.get("/").Body.String(), "Nothing waits for you", "!Kim", "!"+id, "!Approvals (1)")
}

func TestApprove_SendsWhatIsStored(t *testing.T) {
	f := setup(t)
	f.actor(f.A, 7, "Zed")
	f.actor(f.A, 8, "Abe")
	id := f.ask(f.A, 7, mailTo("Kim", "Hello", "secret plan"))
	f.as(f.A)
	alerts := len(f.sent())
	w := f.post("/approvals/"+id+"/approve?subject=y", "text", "something else", "subject", "x", "character_id", "8", "id", "z", "body", `{"to":[]}`)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/approvals" || noteOf(w) != "action_done" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	want := f.A.ID + `/7 POST /characters/7/mail {"approved_cost":0,"body":"secret plan","recipients":[{"recipient_id":11,"recipient_type":"character"}],"subject":"Hello"}`
	if s := f.eve.all(); len(s) != 1 || s[0] != want {
		t.Errorf("sent %q", s)
	}
	has(t, "afterwards", f.get("/approvals").Body.String(), "Nothing waits for you", "Done", "Mail to Kim", "!"+id)
	// On record, and the admin told, but not what it says or for whom.
	rows, _ := f.audit.Recent(ctx, 1)
	if len(rows) != 1 || rows[0].Tool != "(action_approved)" || rows[0].UserID != f.A.ID || rows[0].Args != "Send a mail" {
		t.Errorf("audit %+v", rows)
	}
	if got := f.sent()[alerts:]; len(got) != 1 || !strings.Contains(got[0], "action_approved") || strings.Contains(got[0], "Zed") || strings.Contains(got[0], "Kim") || strings.Contains(got[0], "plan") {
		t.Errorf("alerts %v", got)
	}
	f.as(f.Admin)
	has(t, "the admin's log", f.get("/admin/security").Body.String(), "Approved an action in the game", "!Send a mail", "!Kim", "!Zed")
	if strings.Contains(f.logs.String(), "plan") || strings.Contains(f.logs.String(), "Kim") {
		t.Error("the log has what was sent")
	}
}

func TestApprove_OnceInParallel(t *testing.T) {
	f := setup(t)
	f.actor(f.A, 7, "Zed")
	id := f.ask(f.A, 7, mailTo("Kim", "Hello", "x"))
	f.eve.slow = 50 * time.Millisecond
	f.as(f.A)
	var g sync.WaitGroup
	var mu sync.Mutex
	notes := map[string]int{}
	for range 12 {
		g.Go(func() {
			w := f.post("/approvals/" + id + "/approve")
			mu.Lock()
			defer mu.Unlock()
			notes[noteOf(w)]++
		})
	}
	g.Wait()
	if notes["action_done"] != 1 || notes["action_decided"] != 11 || len(f.eve.all()) != 1 {
		t.Errorf("%v, sent %d times", notes, len(f.eve.all()))
	}
	n := 0
	rows, _ := f.audit.Recent(ctx, 50)
	for _, r := range rows {
		if r.Tool == "(action_approved)" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d approvals on record", n)
	}
	if w := f.post("/approvals/" + id + "/reject"); noteOf(w) != "action_decided" || f.actionState(f.A, id) != store.ActionDone {
		t.Error("rejected after it was done")
	}
}

func TestApprove_NotSent(t *testing.T) {
	change := func(f *fixture, edit func(c *store.Character)) {
		c, err := f.Of(f.A).Store.GetCharacter(ctx, 7)
		if err != nil {
			t.Fatal(err)
		}
		edit(&c)
		if err := f.Of(f.A).Store.UpsertCharacter(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	mail := mailTo("Kim", "Hello", "x")
	for name, c := range map[string]struct {
		ago    time.Duration
		before func(f *fixture, id string)
		code   int
		note   string
		shows  string
	}{
		"an hour old":       {ago: time.Hour, code: 303, note: "action_decided", shows: "Void"},
		"rejected":          {before: func(f *fixture, id string) { f.post("/approvals/" + id + "/reject") }, code: 303, note: "action_decided", shows: "Rejected"},
		"option turned off": {before: func(f *fixture, _ string) { setOptions(f, perms.Social, perms.ActUI) }, code: 404, shows: "Nothing waits"},
		"permission gone":   {before: func(f *fixture, _ string) { change(f, func(c *store.Character) { c.Scopes = perms.Core }) }, code: 303, note: "action_blocked", shows: "has to be authorized again"},
		"login revoked":     {before: func(f *fixture, _ string) { change(f, func(c *store.Character) { c.TokenStatus = store.TokenRevoked }) }, code: 303, note: "action_blocked", shows: "has to be authorized again"},
		"character removed": {before: func(f *fixture, _ string) { _ = f.Of(f.A).RemoveCharacter(ctx, 7) }, code: 404, shows: "Nothing waits"},
		"somebody else's":   {before: func(f *fixture, _ string) { f.as(f.B) }, code: 404, shows: "Nothing waits"},
		"cut short by a crash": {before: func(f *fixture, id string) {
			if _, err := f.Of(f.A).Store.ClaimAction(ctx, id, time.Now().Add(-5*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}, ago: 10 * time.Minute, code: 303, note: "action_decided", shows: "Unknown whether it was sent"},
		"no audit log": {before: func(f *fixture, _ string) {
			if err := f.DropAuditLog(); err != nil {
				t.Fatal(err)
			}
		}, code: 500, shows: "could not be recorded"},
		"user suspended": {before: func(f *fixture, _ string) { _ = f.Suspend(ctx, f.A.ID) }, code: 303},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.actor(f.A, 7, "Zed")
			f.actor(f.B, 8, "Bravo")
			id := f.askAgo(c.ago, f.A, 7, mail)
			f.as(f.A)
			if c.before != nil {
				c.before(f, id)
			}
			for range 2 {
				w := f.post("/approvals/" + id + "/approve")
				if len(f.eve.all()) != 0 {
					t.Fatalf("sent %v", f.eve.all())
				}
				if c.code == 500 { // the second time it is over
					c.code, c.note = 303, "action_decided"
					if w.Code != 500 {
						t.Errorf("%d", w.Code)
					}
					continue
				}
				if w.Code != c.code || noteOf(w) != c.note {
					t.Errorf("%d %q", w.Code, noteOf(w))
				}
			}
			if c.shows != "" {
				has(t, "page", f.get("/approvals").Body.String(), c.shows, "!/approve\"")
			}
		})
	}
}

func setOptions(f *fixture, options ...string) {
	c, err := f.Of(f.A).Store.GetCharacter(ctx, 7)
	if err == nil {
		err = syncer.SetOptions(ctx, f.Of(f.A), c, options)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// Whose action it is and whether there is one look the same.
func TestDecide_ForeignLooksUnknown(t *testing.T) {
	f := setup(t)
	f.actor(f.B, 8, "Bravo")
	id := f.ask(f.B, 8, mailTo("Kim", "Hello", "x"))
	f.as(f.A)
	for _, what := range []string{"approve", "reject"} {
		a, b := f.post("/approvals/"+id+"/"+what), f.post("/approvals/"+strings.Repeat("0", 32)+"/"+what)
		if a.Code != 404 || b.Code != 404 || a.Body.String() != b.Body.String() {
			t.Errorf("%s: %d %d", what, a.Code, b.Code)
		}
	}
	if f.actionState(f.B, id) != store.ActionWaiting {
		t.Error("Bert's action was decided by Anna")
	}
}

// Only this website's own form, with a session, decides.
func TestDecide_OnlyFromThePage(t *testing.T) {
	f := setup(t)
	f.actor(f.A, 7, "Zed")
	id := f.ask(f.A, 7, mailTo("Kim", "Hello", "x"))
	f.as(f.A)
	path := "/approvals/" + id + "/approve"
	for _, bad := range []string{"", "null", "https://evil.example"} {
		r := newRequest("POST", path, nil)
		r.Header.Del("Origin")
		if bad != "" {
			r.Header.Set("Origin", bad)
		}
		if w := f.do(r); w.Code != 403 {
			t.Errorf("Origin %q: %d", bad, w.Code)
		}
	}
	if w := f.get(path); w.Code != 404 && w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	f.session = nil
	r := newRequest("POST", path, nil)
	r.Header.Set("Authorization", "Bearer "+f.Token(f.A)) // of an MCP client
	if w := f.do(r); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Errorf("MCP token: %d", w.Code)
	}
	if len(f.eve.all()) != 0 || f.actionState(f.A, id) != store.ActionWaiting {
		t.Error("it was decided")
	}
}

func TestApprove_NotOnTheLocalDoor(t *testing.T) {
	f := setupPanel(t, true)
	f.actor(f.Admin, 7, "Zed")
	id := f.ask(f.Admin, 7, mailTo("Kim", "Hello", "x"))
	for _, p := range []string{"approve", "reject"} {
		if w := f.post("/approvals/" + id + "/" + p); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := f.get("/approvals"); w.Code != 404 {
		t.Errorf("page: %d", w.Code)
	}
	has(t, "overview", f.get("/").Body.String(), "!/approvals", "!your decision")
	if len(f.eve.all()) != 0 || f.actionState(f.Admin, id) != store.ActionWaiting {
		t.Error("it was decided")
	}
}

func TestApprove_WhatEVESaid(t *testing.T) {
	for note, err := range map[string]error{"action_failed": &esi.StatusError{Status: 403}, "action_unknown": errors.New("connection reset")} {
		f := setup(t)
		f.actor(f.A, 7, "Zed")
		id := f.ask(f.A, 7, mailTo("Kim", "Hello", "x"))
		f.eve.err = err
		f.as(f.A)
		if w := f.post("/approvals/" + id + "/approve"); noteOf(w) != note {
			t.Errorf("%s: %q", note, noteOf(w))
		}
		f.eve.err = nil
		if w := f.post("/approvals/" + id + "/approve"); noteOf(w) != "action_decided" || len(f.eve.all()) != 1 {
			t.Errorf("%s: tried again", note)
		}
		has(t, note, f.get("/approvals").Body.String(), map[string]string{"action_failed": "EVE refused it (HTTP 403)", "action_unknown": "nobody knows whether this happened"}[note], "!connection reset")
	}
}

func TestReject_OnRecord(t *testing.T) {
	f := setup(t)
	f.actor(f.A, 7, "Zed")
	id := f.ask(f.A, 7, mailTo("Kim", "Hello", "x"))
	f.as(f.A)
	if w := f.post("/approvals/" + id + "/reject"); noteOf(w) != "action_rejected" || f.actionState(f.A, id) != store.ActionRejected {
		t.Errorf("%d %q", w.Code, noteOf(w))
	}
	if rows, _ := f.audit.Recent(ctx, 1); rows[0].Tool != "(action_rejected)" || rows[0].UserID != f.A.ID || rows[0].Args != "Send a mail" {
		t.Errorf("%+v", rows)
	}
}
