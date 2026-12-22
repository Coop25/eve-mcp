package web

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/discord"
	"github.com/Coop25/eve-mcp/internal/security"
)

func TestAdmin_AddEditSuspendRemove(t *testing.T) {
	f := setup(t)
	ok := func(path string, kv ...string) {
		t.Helper()
		if w := f.post(path, kv...); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin" {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	ok("/admin/users", "name", "Cleo <b>", "discord_id", "1004")
	page := f.get("/admin").Body.String()
	for _, want := range []string{"Anna", "Bert", "Cleo &lt;b&gt;", "1004", "Cut off everyone"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	cleo := f.User("1004")
	path := "/admin/users/" + cleo.ID
	ok(path+"/edit", "name", "Cleo", "discord_id", "1005")
	// Else the admin could put in an account of their own, sign in with it and
	// see everything Cleo has.
	if _, found, _ := f.ByDiscord(ctx, "1005"); found || f.User("1004").Name != "Cleo" {
		t.Error("a member was given another Discord account, or no new name")
	}
	ok(path + "/suspend")
	if !f.User("1004").Suspended || !strings.Contains(f.get("/admin").Body.String(), "</span>Suspended</span>") {
		t.Error("not suspended")
	}
	ok(path + "/restore")
	if f.User("1004").Suspended {
		t.Error("not restored")
	}

	f.Character(f.User("1004"), 9, "Charlie")
	for _, confirm := range []string{"", "cleo", "Bert"} {
		if w := f.post(path+"/remove", "confirm", confirm); w.Code != 400 || f.User("1004").ID == "" {
			t.Errorf("removed after typing %q: %d", confirm, w.Code)
		}
	}
	ok(path+"/remove", "confirm", "Cleo")
	if _, found, _ := f.ByDiscord(ctx, "1004"); found || !slices.Equal(f.Revoked(), []string{"refresh-Charlie"}) {
		t.Errorf("found %v, revoked %v", found, f.Revoked())
	}
	if w := f.post(path + "/suspend"); w.Code != 404 {
		t.Errorf("unknown user: %d", w.Code)
	}

	ok("/admin/cut-off")
	if cut, _ := f.Shared().CutOff(ctx); !cut || !strings.Contains(f.get("/admin").Body.String(), "Let everyone back in") {
		t.Error("not cut off")
	}
	ok("/admin/let-in")
	if cut, _ := f.Shared().CutOff(ctx); cut {
		t.Error("still cut off")
	}
}

func TestAdmin_InputErrors(t *testing.T) {
	f := setup(t)
	before := f.everythingOf(f.A) + f.everythingOf(f.B) + f.everythingOf(f.Admin)
	for name, form := range map[string][]string{
		"no name":           {"name", " ", "discord_id", "1004"},
		"discord name":      {"name", "Cleo", "discord_id", "cleo#1"},
		"Bert's Discord ID": {"name", "Cleo", "discord_id", "1003"},
		"the admin's ID":    {"name", "Cleo", "discord_id", "1001"},
	} {
		for _, path := range []string{"/admin/users", "/admin/users/" + f.A.ID + "/edit"} {
			if path != "/admin/users" && form[1] != " " { // only the name can be edited
				continue
			}
			if w := f.post(path, form...); w.Code != 400 || !strings.Contains(w.Body.String(), `class="problem"`) {
				t.Errorf("%s on %s: %d", name, path, w.Code)
			}
		}
	}
	for _, action := range []string{"edit", "suspend", "remove"} {
		w := f.post("/admin/users/"+f.Admin.ID+"/"+action, "confirm", "Admin", "name", "X", "discord_id", "1004")
		if w.Code != 400 || !strings.Contains(w.Body.String(), `class="problem"`) {
			t.Errorf("%s the admin: %d", action, w.Code)
		}
	}
	if l, _ := f.List(ctx); len(l) != 3 || f.everythingOf(f.A)+f.everythingOf(f.B)+f.everythingOf(f.Admin) != before {
		t.Errorf("changed: %+v", l)
	}
}

func TestAudit_HidesMembersArguments(t *testing.T) {
	f := setup(t)
	for user, args := range map[string]string{f.Admin.ID: "admin args", f.A.ID: "anna args", "": "stranger args", strings.Repeat("0", 32): "gone args"} {
		if err := f.audit.Record(ctx, security.AuditEntry{At: time.Now(), UserID: user, Tool: "can_fly", Outcome: "ok", Args: args}); err != nil {
			t.Fatal(err)
		}
	}
	body := f.get("/admin/security").Body.String()
	for text, want := range map[string]bool{"admin args": true, "stranger args": true, "anna args": false, "gone args": false, "Anna": true, "removed user": true, "not shown</i>": true} {
		if strings.Contains(body, text) != want {
			t.Errorf("%q on the page: %v", text, !want)
		}
	}
}

func TestAdmin_NotToldOfMembersCharacters(t *testing.T) {
	f := setup(t)
	f.Character(f.A, 8, "Old Pilot")
	f.as(f.A)
	f.callback(f.signIn())
	f.post("/characters/8/remove")
	got := strings.Join(f.sent(), "")
	for text, want := range map[string]bool{"character_added": false, "character_removed": false, "Pilot": false} {
		if strings.Contains(got, text) != want {
			t.Errorf("%q in the alerts: %v\n%s", text, !want, got)
		}
	}
	f.as(f.Admin)
	pages := f.get("/admin/security").Body.String() + f.get("/admin/security?kind=actions").Body.String() + f.get("/admin").Body.String()
	for _, text := range []string{"Pilot", "a character<"} { // nor how many they have
		if strings.Contains(pages, text) {
			t.Errorf("the admin sees %q", text)
		}
	}
	f.post("/characters/add")
	f.callback(f.signIn())
	if !strings.Contains(f.get("/admin/security").Body.String(), "Added or authorized a character") {
		t.Error("the admin's own characters are missing")
	}
}

// Only the panel lifts bans, so one must not keep a signed-in admin out.
func TestBannedAddress_AdminSessionPasses(t *testing.T) {
	f := setup(t)
	f.session = nil
	f.discord.user = discord.User{ID: "111"}
	state, cookie := f.startLogin()
	for range 5 {
		f.discordLogin(state, cookie)
	}
	rows := func() int { r, _ := f.audit.Recent(ctx, 100); return len(r) }
	n := rows()
	for _, p := range everyPath {
		if w := f.get(p); w.Code != 403 {
			t.Errorf("%s from a banned address: %d", p, w.Code)
		}
	}
	f.as(f.A)
	if w := f.get("/"); w.Code != 403 {
		t.Errorf("a member from a banned address: %d", w.Code)
	}
	if rows() != n {
		t.Error("a banned address can fill the log")
	}
	f.as(f.Admin)
	r := newRequest("GET", "/", nil)
	r.Header.Set("Cf-Ipcountry", "NL")
	r.Header.Set("Cf-Connecting-Ip", "198.51.100.1")
	if w := f.do(r); w.Code != 403 {
		t.Errorf("the admin from abroad: %d", w.Code)
	}
	if w := f.post("/bans/remove", "addr", "192.0.2.1"); w.Code != http.StatusSeeOther {
		t.Errorf("the admin from a banned address: %d", w.Code)
	}
	f.as(f.A)
	if w := f.get("/"); w.Code != 200 {
		t.Errorf("after lifting the ban: %d", w.Code)
	}
}

func TestLocalDoor_AdminOnly(t *testing.T) {
	f := setupPanel(t, true)
	f.session = nil
	f.discord.user = discord.User{ID: f.A.DiscordID}
	state, cookie := f.startLogin()
	if w := f.discordLogin(state, cookie); w.Code != 403 || cookieNamed(w, "session") != nil {
		t.Errorf("a member signed in: %d", w.Code)
	}
	f.as(f.A) // even with a session
	if w := f.get("/"); w.Code != http.StatusSeeOther {
		t.Errorf("a member's session: %d", w.Code)
	}
	f.discord.user = discord.User{ID: "111"}
	for range 6 {
		f.discordLogin(state, cookie)
	}
	if bans, _, _ := f.bans.List(ctx); len(bans) != 0 {
		t.Errorf("bans from the LAN: %+v", bans)
	}
}

// The admin's own data being unreadable must not take the controls away.
func TestAdmin_WorksWithoutTheirOwnFile(t *testing.T) {
	f := setup(t)
	f.Close()
	if err := os.WriteFile(filepath.Join(f.Options.Dir, "users", f.Admin.ID+".db"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"-journal"} {
		_ = os.Remove(filepath.Join(f.Options.Dir, "users", f.Admin.ID+".db"+x))
	}
	f.Reopen()
	f.build()
	f.as(f.Admin)
	if w := f.get("/"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin" {
		t.Errorf("/: %d", w.Code)
	}
	for _, p := range []string{"/admin", "/admin/security", "/admin/server"} {
		if w := f.get(p); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/admin/users/" + f.A.ID + "/suspend", "/admin/cut-off", "/admin/let-in", "/bans/remove"} {
		if w := f.post(p); w.Code != http.StatusSeeOther {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	f.as(f.B)
	if w := f.get("/"); w.Code != 200 {
		t.Errorf("a member: %d", w.Code)
	}
}
