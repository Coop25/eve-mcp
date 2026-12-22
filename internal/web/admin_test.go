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
	ok("/admin/users", "name", "Cleo <b>", "discord_id", "1004", "client_id", "c.access")
	page := f.get("/admin").Body.String()
	for _, want := range []string{"Anna", "Bert", "Cleo &lt;b&gt;", "1004", "c.access", "Cut off everyone"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	cleo := f.User("1004")
	path := "/admin/users/" + cleo.ID
	ok(path+"/edit", "name", "Cleo", "discord_id", "1005", "client_id", "c2.access")
	if u := f.User("1005"); u.ID != cleo.ID || u.Name != "Cleo" || u.ClientID != "c2.access" {
		t.Errorf("%+v", u)
	}
	ok(path + "/suspend")
	if !f.User("1005").Suspended || !strings.Contains(f.get("/admin").Body.String(), "suspended") {
		t.Error("not suspended")
	}
	ok(path + "/restore")
	if f.User("1005").Suspended {
		t.Error("not restored")
	}

	f.Character(f.User("1005"), 9, "Charlie")
	for _, confirm := range []string{"", "cleo", "Bert"} {
		if w := f.post(path+"/remove", "confirm", confirm); w.Code != 400 || f.User("1005").ID == "" {
			t.Errorf("removed after typing %q: %d", confirm, w.Code)
		}
	}
	ok(path+"/remove", "confirm", "Cleo")
	if _, found, _ := f.ByDiscord(ctx, "1005"); found || !slices.Equal(f.Revoked(), []string{"refresh-Charlie"}) {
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
		"no name":            {"name", " ", "discord_id", "1004", "client_id", "c.access"},
		"discord name":       {"name", "Cleo", "discord_id", "cleo#1", "client_id", "c.access"},
		"no client ID":       {"name", "Cleo", "discord_id", "1004", "client_id", ""},
		"Bert's Discord ID":  {"name", "Cleo", "discord_id", "1003", "client_id", "c.access"},
		"the admin's client": {"name", "Cleo", "discord_id", "1004", "client_id", "admin.access"},
	} {
		for _, path := range []string{"/admin/users", "/admin/users/" + f.A.ID + "/edit"} {
			if w := f.post(path, form...); w.Code != 400 || !strings.Contains(w.Body.String(), `class="problem"`) {
				t.Errorf("%s on %s: %d", name, path, w.Code)
			}
		}
	}
	for _, action := range []string{"edit", "suspend", "remove"} {
		w := f.post("/admin/users/"+f.Admin.ID+"/"+action, "confirm", "Admin", "name", "X", "discord_id", "1004", "client_id", "c.access")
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
	body := f.get("/audit").Body.String()
	for text, want := range map[string]bool{"admin args": true, "stranger args": true, "anna args": false, "gone args": false, "Anna": true, "removed user": true, "not shown</i>": true} {
		if strings.Contains(body, text) != want {
			t.Errorf("%q on the page: %v", text, !want)
		}
	}
}

func TestAlerts_MembersWithoutCharacterNames(t *testing.T) {
	f := setup(t)
	f.Character(f.A, 8, "Old Pilot")
	f.as(f.A)
	f.callback(f.signIn())
	f.post("/characters/8/remove")
	got := strings.Join(f.sent(), "")
	for text, want := range map[string]bool{"character_added": true, "character_removed": true, "Anna": true, "Pilot": false} {
		if strings.Contains(got, text) != want {
			t.Errorf("%q in the alerts: %v\n%s", text, !want, got)
		}
	}
	f.as(f.Admin)
	if strings.Contains(f.get("/audit").Body.String()+f.get("/admin").Body.String(), "Pilot") {
		t.Error("the admin sees a member's character")
	}
}

func TestLockout_MembersClearOnlyTheirOwn(t *testing.T) {
	f := setup(t)
	for range 5 {
		f.lockout.Fail()
		f.userLockouts.Fail(f.A.ID)
	}
	f.as(f.A)
	if b := f.get("/").Body.String(); !strings.Contains(b, "locked for you") || strings.Contains(b, "locked for everybody") {
		t.Error("wrong banner for a member")
	}
	f.post("/lockout/clear")
	if own, _ := f.userLockouts.Locked(f.A.ID); own {
		t.Error("own lockout not cleared")
	}
	if all, _ := f.lockout.Locked(); !all {
		t.Error("a member cleared the lockout for all")
	}
}

// Only the panel lifts bans, so one must not keep a signed-in admin out.
func TestBannedAddress_AdminSessionPasses(t *testing.T) {
	f := setup(t)
	f.session = nil
	f.discord.user = discord.User{ID: "111", MFA: true}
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
	f.discord.user = discord.User{ID: f.A.DiscordID, MFA: true}
	state, cookie := f.startLogin()
	if w := f.discordLogin(state, cookie); w.Code != 403 || cookieNamed(w, "session") != nil {
		t.Errorf("a member signed in: %d", w.Code)
	}
	f.as(f.A) // even with a session
	if w := f.get("/"); w.Code != http.StatusSeeOther {
		t.Errorf("a member's session: %d", w.Code)
	}
	f.discord.user = discord.User{ID: "111", MFA: true}
	for range 6 {
		f.discordLogin(state, cookie)
	}
	if bans, _ := f.bans.List(ctx); len(bans) != 0 {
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
	for _, x := range []string{"-wal", "-shm"} {
		_ = os.Remove(filepath.Join(f.Options.Dir, "users", f.Admin.ID+".db"+x))
	}
	f.Reopen()
	f.build()
	f.as(f.Admin)
	if w := f.get("/"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin" {
		t.Errorf("/: %d", w.Code)
	}
	for _, p := range []string{"/admin", "/audit"} {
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
