package web

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// everythingOf is all a user has, to see whether anything changed.
func (f *fixture) everythingOf(u accounts.User) string {
	f.t.Helper()
	now, ok, err := f.Get(ctx, u.ID)
	if err != nil || !ok {
		f.t.Fatal(ok, err)
	}
	out := fmt.Sprintf("%+v\n", now)
	for _, c := range f.characters(u) {
		states, err := f.Of(u).Store.ListSyncState(ctx, c.ID)
		if err != nil {
			f.t.Fatal(err)
		}
		out += fmt.Sprintf("%+v %+v\n", c, states)
	}
	return out
}

// Every route there is, asked by Anna for what is Bert's: she learns nothing,
// not even that it exists, and changes nothing. New routes are covered by
// being in the table.
func TestIsolation_Routes(t *testing.T) {
	f := setup(t)
	const annas, berts, nobodys = 2001, 2002, 2999
	f.Character(f.A, annas, "Alpha")
	f.Character(f.B, berts, "Bravo")
	bertsToken := f.Token(f.B)
	_, bertsConn, err := f.Caller(ctx, bertsToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []accounts.User{f.A, f.B} {
		name := map[string]string{f.A.ID: "Alpha", f.B.ID: "Bravo"}[u.ID]
		if err := f.audit.Record(ctx, security.AuditEntry{At: time.Now(), UserID: u.ID, Listener: security.ListenerPublic, SourceIP: "192.0.2.77", Tool: "can_fly", Outcome: "ok", Args: name + " args"}); err != nil {
			t.Fatal(err)
		}
	}
	marks := []string{"Bravo", "Bert", bertsConn, f.B.ID, f.B.DiscordID}
	before := f.everythingOf(f.B)

	// The marks do show up where they belong, or the test would prove nothing.
	f.as(f.B)
	if home, act := f.get("/").Body.String(), f.get("/activity").Body.String(); !strings.Contains(home, "Bravo") || !strings.Contains(home, "Bert") || !strings.Contains(act, "Bravo args") {
		t.Fatal("Bert does not see his own data")
	}

	for _, rt := range f.srv.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		path = strings.ReplaceAll(path, "{$}", "")
		theirs, unknown := fmt.Sprint(berts), fmt.Sprint(nobodys)
		if strings.HasPrefix(path, "/admin/users/") {
			theirs, unknown = f.B.ID, strings.Repeat("0", 32)
		}
		if strings.HasPrefix(path, "/connections/") {
			theirs, unknown = bertsConn, strings.Repeat("0", 32)
		}
		ask := func(id string) string {
			f.as(f.A)
			r := newRequest(method, strings.ReplaceAll(path, "{id}", id), nil)
			r.URL.RawQuery = "user=" + f.B.ID + "&id=" + id + "&character_id=" + id
			w := f.do(r)
			answer := fmt.Sprint(w.Code, w.Header(), w.Body)
			for _, m := range marks {
				if strings.Contains(answer, m) {
					t.Errorf("%s with %s: Anna sees %q", rt.pattern, id, m)
				}
			}
			return fmt.Sprint(w.Code, w.Body)
		}
		if a, b := ask(theirs), ask(unknown); strings.Contains(path, "{id}") && (a != b || !strings.HasPrefix(a, "404")) {
			t.Errorf("%s: somebody else's gives %q, an unknown one %q", rt.pattern, a, b)
		}
	}
	if _, _, err := f.Caller(ctx, bertsToken); err != nil {
		t.Errorf("Bert was disconnected: %v", err)
	}
	if after := f.everythingOf(f.B); after != before {
		t.Errorf("Bert's data changed:\n%s\n%s", before, after)
	}
	for len(f.synced) > 0 {
		if s := <-f.synced; strings.HasPrefix(s, f.B.ID) {
			t.Errorf("synced %s", s)
		}
	}
}

// Handlers of user pages cannot reach other users: nothing they hold leads
// there.
func TestIsolation_UserPagesHoldNoRegistry(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[userPages](), reflect.TypeFor[view]()} {
		for i := range typ.NumField() {
			switch ft := typ.Field(i).Type; ft {
			case reflect.TypeFor[*accounts.Registry](), reflect.TypeFor[*store.Shared](), reflect.TypeFor[*security.Audit](), reflect.TypeFor[*security.Bans](), reflect.TypeFor[Deps]():
				t.Errorf("%s has a %s", typ, ft)
			}
		}
	}
}

// Nor do the admin's pages: nothing they hold leads to anybody's space.
func TestIsolation_AdminPagesHoldNoSpaces(t *testing.T) {
	typ := reflect.TypeFor[adminPages]()
	for i := range typ.NumField() {
		ft := typ.Field(i).Type
		for _, m := range []string{"Space", "Active", "Claims", "Shared", "Connections"} {
			if _, ok := ft.MethodByName(m); ok {
				t.Errorf("%s has %s", typ.Field(i).Name, m)
			}
		}
	}
}

func TestAdmin_MembersGet404(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	n := 0
	for _, rt := range f.srv.routes() {
		if rt.admin == nil {
			continue
		}
		n++
		method, path, _ := strings.Cut(rt.pattern, " ")
		if w := f.do(newRequest(method, strings.ReplaceAll(path, "{id}", f.A.ID), nil)); w.Code != 404 || w.Body.String() != f.get("/nope").Body.String() {
			t.Errorf("%s: %d %q", rt.pattern, w.Code, w.Body)
		}
	}
	if n < 13 {
		t.Errorf("%d admin routes", n)
	}
	if home := f.get("/").Body.String(); strings.Contains(home, `href="/admin`) {
		t.Error("a member's menu has the admin's pages")
	}
}

func TestSession_EndsWithTheUsersAccess(t *testing.T) {
	for name, stop := range map[string]func(f *fixture) error{
		"suspended": func(f *fixture) error { return f.Suspend(ctx, f.A.ID) },
		"suspended and restored": func(f *fixture) error {
			_ = f.Suspend(ctx, f.A.ID)
			return f.Restore(ctx, f.A.ID)
		},
		"edited": func(f *fixture) error {
			return f.Edit(ctx, f.A.ID, accounts.NewUser{Name: "Anna", DiscordID: "1009"})
		},
		"cut off": func(f *fixture) error { return f.CutOff(ctx, true) },
		"cut off and let in": func(f *fixture) error {
			_ = f.CutOff(ctx, true)
			return f.CutOff(ctx, false)
		},
		"removed": func(f *fixture) error { return f.Remove(ctx, f.A.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			admin, bert, anna := f.as(f.Admin), f.as(f.B), f.as(f.A)
			if w := f.get("/"); w.Code != 200 {
				t.Fatal(w.Code)
			}
			if err := stop(f); err != nil {
				t.Fatal(err)
			}
			for who, c := range map[string]struct {
				*http.Cookie
				code int
			}{"Anna": {anna, 303}, "the admin": {admin, 200}, "Bert": {bert, map[bool]int{true: 303, false: 200}[strings.HasPrefix(name, "cut off")]}} {
				f.session = c.Cookie
				if w := f.get("/"); w.Code != c.code {
					t.Errorf("%s: %d", who, w.Code)
				}
			}
		})
	}
}

// The user's state is checked as well, whatever their session says.
func TestSession_NoneWhileStopped(t *testing.T) {
	for name, stop := range map[string]func(f *fixture) error{
		"suspended": func(f *fixture) error { return f.Suspend(ctx, f.A.ID) },
		"cut off":   func(f *fixture) error { return f.CutOff(ctx, true) },
	} {
		f := setup(t)
		if err := stop(f); err != nil {
			t.Fatal(err)
		}
		f.as(f.A)
		if w := f.get("/"); w.Code != http.StatusSeeOther {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// Somebody who gets a user to open their sign-in link must not put their own
// character, or the user's, in the wrong place.
func TestCallback_OtherSession(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	state, cookie := f.signIn()
	for name, u := range map[string]accounts.User{"another user": f.B, "a new session": f.A} {
		f.as(u)
		if w := f.callback(state, cookie); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if len(f.sso.exchanged) != 0 || len(f.characters(f.A))+len(f.characters(f.B)) != 0 {
		t.Error("the sign-in went through")
	}
}

func TestCallback_Claimed(t *testing.T) {
	f := setup(t)
	f.Character(f.B, 7, "Test Pilot")
	before := f.everythingOf(f.B)
	f.as(f.A)
	w := f.callback(f.signIn())
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "<p>This character can&#39;t be added. Ask the admin.</p>") || strings.Contains(w.Body.String(), "Test Pilot") || strings.Contains(w.Body.String(), "Bert") {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	if len(f.characters(f.A)) != 0 || f.everythingOf(f.B) != before {
		t.Error("something was stored")
	}
	select {
	case s := <-f.synced:
		t.Errorf("synced %s", s)
	case <-time.After(50 * time.Millisecond):
	}
	if got := strings.Join(f.sent(), ""); !strings.Contains(got, "character_claimed") || !strings.Contains(got, "Anna") || strings.Contains(got, "Test Pilot") {
		t.Errorf("alerts %s", got)
	}
}

func TestCallback_SuspendedMeanwhile(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	state, cookie := f.signIn()
	if err := f.Suspend(ctx, f.A.ID); err != nil {
		t.Fatal(err)
	}
	if w := f.callback(state, cookie); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Errorf("%d", w.Code)
	}

	// Suspended while EVE answers, after the session was checked.
	f = setup(t)
	f.as(f.A)
	state, cookie = f.signIn()
	f.sso.onVerify = func() { _ = f.Suspend(ctx, f.A.ID) }
	if w := f.callback(state, cookie); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "This account is suspended.") {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	if l := f.characters(f.A); len(l) != 0 {
		t.Errorf("stored %+v", l)
	}
	f.sso.onVerify = nil
	f.as(f.B) // no claim stayed behind
	if w := f.callback(f.signIn()); w.Code != http.StatusSeeOther || len(f.characters(f.B)) != 1 {
		t.Errorf("Bert: %d %q", w.Code, w.Body)
	}
}
