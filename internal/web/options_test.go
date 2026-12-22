package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// granted gives u's character these permissions, as a sign-in at EVE does.
func (f *fixture) granted(u accounts.User, id int64, scopes []string) {
	f.t.Helper()
	c, err := f.Of(u).Store.GetCharacter(ctx, id)
	if err == nil {
		c.Scopes = scopes
		err = f.Of(u).Store.UpsertCharacter(ctx, c)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) optionsOf(u accounts.User, id int64) []string {
	f.t.Helper()
	c, err := f.Of(u).Store.GetCharacter(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return c.Options
}

// choose saves the options page with only these ticked.
func (f *fixture) choose(id int64, options ...string) *httptest.ResponseRecorder {
	return f.do(newRequest("POST", fmt.Sprintf("/characters/%d/options", id), url.Values{"form": {"options"}, "option": options}))
}

func toEVE(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusSeeOther && strings.HasPrefix(w.Header().Get("Location"), "https://login.eveonline.com/")
}

func TestOptions_EachIsExplained(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed <b>")
	body := f.get("/characters/7/options").Body.String()
	for _, o := range perms.Options {
		text := optionTexts[o]
		if text.Opens == "" || text.Risk == "" || !strings.Contains(body, `value="`+o+`"`) || !strings.Contains(body, perms.Name(o)) {
			t.Errorf("%s is not explained", o)
		}
	}
	has(t, "options", body, "Zed &lt;b&gt;", "deletes what was stored", "! checked", "! disabled", "until you approve")
}

func TestOptions_OnGoesOnToEVEAndComesBack(t *testing.T) {
	f := setup(t)
	f.Character(f.A, 7, "Zed")
	f.granted(f.A, 7, perms.Core)
	f.as(f.A)
	w := f.choose(7, perms.ActUI, perms.Social) // saved in a fixed order
	if !toEVE(w) || !slices.Equal(f.optionsOf(f.A, 7), []string{perms.Social, perms.ActUI}) {
		t.Fatalf("%d %v, options %v", w.Code, w.Header(), f.optionsOf(f.A, 7))
	}
	if want := perms.Scopes([]string{perms.Social, perms.ActUI}); !slices.Equal(f.sso.scopes, want) {
		t.Errorf("asked for %v", f.sso.scopes)
	}
	has(t, "not allowed yet", f.get("/characters/7/options").Body.String(), "EVE still needs your permission", `action="/characters/7/authorize"`)

	f.sso.id.Scopes = f.sso.scopes
	loc, _ := url.Parse(w.Header().Get("Location"))
	if back := f.callback(loc.Query().Get("state"), w.Result().Cookies()[0]); back.Code != http.StatusSeeOther {
		t.Fatalf("%d %s", back.Code, back.Body)
	}
	c, _ := f.Of(f.A).Store.GetCharacter(ctx, 7)
	if len(perms.Missing(c)) != 0 || c.TokenStatus != store.TokenOK || !slices.Equal(c.Options, []string{perms.Social, perms.ActUI}) {
		t.Errorf("%+v", c)
	}
	has(t, "allowed", f.get("/characters/7/options").Body.String(), "!EVE still needs")

	if w := f.choose(7, perms.Social); toEVE(w) || w.Code != http.StatusSeeOther {
		t.Errorf("turning one off led to %d %v", w.Code, w.Header())
	}
}

// Turned on or off while the browser is at EVE: the sign-in changes neither.
func TestCallback_KeepsOptions(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	state, cookie := f.signIn()
	f.choose(7, perms.Corporation)
	if w := f.callback(state, cookie); !toEVE(w) { // for the permissions of the option
		t.Fatal(w.Code, w.Header())
	}
	c, _ := f.Of(f.Admin).Store.GetCharacter(ctx, 7)
	if !slices.Equal(c.Options, []string{perms.Corporation}) || c.TokenStatus != store.TokenMissingScopes {
		t.Errorf("%+v", c)
	}
}

func TestOptions_OffDeletesTheData(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	f.granted(f.Admin, 7, perms.Scopes(perms.Options))
	if w := f.choose(7, perms.Corporation); toEVE(w) || w.Code != http.StatusSeeOther {
		t.Fatalf("went to EVE without a need: %d", w.Code)
	}
	st := f.Of(f.Admin).Store
	if err := st.PutDocument(ctx, 7, perms.Corporation, "roles", syncer.Roles{Roles: []string{"Director"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := f.choose(7); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	var r syncer.Roles
	if _, err := st.Document(ctx, 7, "roles", &r); !errors.Is(err, store.ErrNotFound) || len(f.optionsOf(f.Admin, 7)) != 0 {
		t.Errorf("still there: %v %v", r, err)
	}
}

func TestOptions_Refused(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	f.Character(f.B, 8, "Bravo")
	f.granted(f.Admin, 7, perms.Scopes(perms.Options))
	f.choose(7, perms.Location)
	before := f.everythingOf(f.B)
	for name, c := range map[string]struct {
		w    *httptest.ResponseRecorder
		code int
	}{
		"unknown option":   {f.choose(7, perms.Social, "act_everything"), 400},
		"no option":        {f.choose(7, ""), 400},
		"not the form":     {f.post("/characters/7/options"), 400},
		"cut short":        {f.do(newRequest("POST", "/characters/7/options", url.Values{"form": {"options"}, "x": {strings.Repeat("x", maxFormBytes)}})), 400},
		"somebody else's":  {f.choose(8, perms.Social), 404},
		"their page":       {f.get("/characters/8/options"), 404},
		"their permission": {f.post("/characters/8/authorize"), 404},
		"not a number":     {f.get("/characters/x/options"), 404},
	} {
		if c.w.Code != c.code {
			t.Errorf("%s: %d", name, c.w.Code)
		}
	}
	if f.everythingOf(f.B) != before {
		t.Error("Bert's character changed")
	}

	if err := f.DropAuditLog(); err != nil {
		t.Fatal(err)
	}
	if w := f.choose(7); w.Code != 500 || !slices.Equal(f.optionsOf(f.Admin, 7), []string{perms.Location}) {
		t.Errorf("changed without an audit row: %d %v", w.Code, f.optionsOf(f.Admin, 7))
	}
}

func TestOptions_LocalDoor(t *testing.T) {
	f := setupPanel(t, true)
	f.Character(f.Admin, 7, "Zed")
	f.granted(f.Admin, 7, slices.Concat(perms.Core[:4], perms.Of(perms.Location))) // from before an update
	has(t, "page", f.get("/characters/7/options").Body.String(), `value="social" disabled`, `value="location" aria`, "!/authorize")
	if w := f.choose(7, perms.Location, perms.Social); w.Code != http.StatusConflict || len(f.optionsOf(f.Admin, 7)) != 0 {
		t.Errorf("on without permission: %d %v", w.Code, f.optionsOf(f.Admin, 7))
	}
	if w := f.choose(7, perms.Location); toEVE(w) || w.Code != http.StatusSeeOther || len(f.optionsOf(f.Admin, 7)) != 1 {
		t.Errorf("on with permission: %d", w.Code)
	}
	if w := f.choose(7); w.Code != http.StatusSeeOther || len(f.optionsOf(f.Admin, 7)) != 0 {
		t.Errorf("off: %d", w.Code)
	}
	if f.sso.scopes != nil {
		t.Error("asked EVE")
	}
}

func TestAuthorize_OnlyThatCharacter(t *testing.T) {
	f := setup(t)
	f.Character(f.Admin, 7, "Zed")
	f.Character(f.Admin, 8, "Abe")
	f.granted(f.Admin, 7, perms.Scopes(perms.Options))
	f.choose(7, perms.Social)
	start := func() (string, *http.Cookie) {
		w := f.post("/characters/7/authorize")
		loc, _ := url.Parse(w.Header().Get("Location"))
		if !toEVE(w) || !slices.Equal(f.sso.scopes, perms.Scopes([]string{perms.Social})) {
			t.Fatalf("%d, asked for %v", w.Code, f.sso.scopes)
		}
		return loc.Query().Get("state"), w.Result().Cookies()[0]
	}
	before := f.everythingOf(f.Admin)

	state, cookie := start()
	f.sso.id.CharacterID, f.sso.id.Name = 8, "Abe"
	w := f.callback(state, cookie)
	has(t, "another character", w.Body.String(), "At EVE you chose Abe", "Nothing was changed")
	if w.Code != http.StatusConflict || f.everythingOf(f.Admin) != before {
		t.Errorf("%d, or something changed", w.Code)
	}
	// Nor can the browser say that the sign-in was for another one.
	forged := strings.Replace(state, ".7.", ".8.", 1)
	cookie.Value = forged
	if w := f.callback(forged, cookie); w.Code != 400 {
		t.Errorf("forged: %d", w.Code)
	}

	state, cookie = start()
	f.sso.id.CharacterID, f.sso.id.Name = 7, "Zed"
	f.post("/characters/7/remove")
	if w := f.callback(state, cookie); w.Code != http.StatusConflict || len(f.characters(f.Admin)) != 1 {
		t.Errorf("a character removed meanwhile came back: %d", w.Code)
	}
}

func TestCallback_ApplicationLacksPermissions(t *testing.T) {
	f := setup(t)
	for query, want := range map[string]string{
		"error=invalid_scope": "The admin has to add them at developers.eveonline.com",
		"error=invalid_request&error_description=The+scope+is+unknown": "The admin has to add them",
		"error=access_denied": "If you didn&#39;t cancel this yourself",
	} {
		state, cookie := f.signIn()
		r := newRequest("GET", "/callback?"+query+"&state="+url.QueryEscape(state), nil)
		r.AddCookie(cookie)
		has(t, query, f.do(r).Body.String(), want, "No character was added")
	}
}

// A member's options are not the admin's business.
func TestAdmin_NotToldOfMembersOptions(t *testing.T) {
	f := setup(t)
	f.Character(f.A, 8, "Old Pilot")
	f.as(f.A)
	f.choose(8, perms.Location)
	f.as(f.Admin)
	seen := strings.Join(f.sent(), "") + f.get("/admin/security").Body.String()
	has(t, "admin", seen, "!Pilot", "!character_options", "!Changed what is on")
	if rows, err := f.audit.Recent(ctx, 1); err != nil || rows[0].Tool != "(character_options)" || rows[0].Args != "Old Pilot; on: Location" {
		t.Errorf("not on record: %+v %v", rows, err)
	}
}

// madeUp is about as many kinds of data as a character has.
func madeUp() (out []syncer.Endpoint) {
	fetch := func(context.Context, *syncer.Fetch) (esi.Meta, error) { return esi.Meta{}, nil }
	add := func(group, option, scope string, roles []string, labels ...string) {
		for _, l := range labels {
			out = append(out, syncer.Endpoint{Name: strings.ToLower(strings.ReplaceAll(l, " ", "_")), Label: l, Group: group, Option: option,
				Scope: scope, Roles: roles, Every: 30 * time.Minute, Fetch: fetch})
		}
	}
	add(syncer.GroupCharacter, "", "esi-skills.read_skills.v1", nil, "Skills", "Attributes")
	add(syncer.GroupCharacter, "", "esi-skills.read_skillqueue.v1", nil, "Skill queue")
	add(syncer.GroupCharacter, "", "", nil, "Corporation")
	add(syncer.GroupWealth, "", "esi-assets.read_assets.v1", nil, "Assets")
	add(syncer.GroupWealth, "", "esi-wallet.read_character_wallet.v1", nil, "Wallet", "Wallet journal", "Market transactions")
	add(syncer.GroupWealth, "", "esi-markets.read_character_orders.v1", nil, "Market orders", "Order history")
	add(syncer.GroupWealth, "", "esi-contracts.read_character_contracts.v1", nil, "Contracts")
	add(syncer.GroupIndustry, "", "esi-industry.read_character_jobs.v1", nil, "Industry jobs")
	add(syncer.GroupIndustry, "", "esi-characters.read_blueprints.v1", nil, "Blueprints")
	add(syncer.GroupIndustry, "", "esi-planets.manage_planets.v1", nil, "Planets")
	add(syncer.GroupIndustry, "", "esi-industry.read_character_mining.v1", nil, "Mining")
	add(syncer.GroupCharacter, "", "esi-clones.read_clones.v1", nil, "Clones")
	add(syncer.GroupCharacter, "", "esi-clones.read_implants.v1", nil, "Implants")
	add(syncer.GroupCharacter, "", "esi-fittings.read_fittings.v1", nil, "Fittings")
	add(syncer.GroupCharacter, "", "esi-characters.read_loyalty.v1", nil, "Loyalty points")
	add(syncer.GroupCharacter, "", "esi-killmails.read_killmails.v1", nil, "Kills and losses")
	add(syncer.GroupCharacter, "", "esi-characters.read_medals.v1", nil, "Medals")
	add(syncer.GroupSocial, perms.Social, "esi-mail.read_mail.v1", nil, "Mail", "Mail labels")
	add(syncer.GroupSocial, perms.Social, "esi-characters.read_contacts.v1", nil, "Contacts")
	add(syncer.GroupCorporation, perms.Corporation, "esi-characters.read_corporation_roles.v1", nil, "Roles")
	add(syncer.GroupCorporation, perms.Corporation, "esi-wallet.read_corporation_wallets.v1", []string{"Accountant"}, "Corporation wallets", "Corporation journal")
	add(syncer.GroupCorporation, perms.Corporation, "esi-corporations.read_structures.v1", []string{"Station_Manager"}, "Structures")
	add(syncer.GroupCorporation, perms.Corporation, "esi-corporations.read_medals.v1", nil, "Corporation medals")
	return out
}

// syncedAll makes all of a character's made-up data that it may fetch fresh.
func (f *fixture) syncedAll(u accounts.User, id int64) {
	f.t.Helper()
	c, err := f.Of(u).Store.GetCharacter(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, ep := range f.srv.user.endpoints {
		if ep.Scope == "" || slices.Contains(c.Scopes, ep.Scope) {
			f.state(u, store.SyncState{CharacterID: id, Endpoint: ep.Name, LastOK: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Minute)})
		}
	}
}

// v1Scopes are what characters were asked for before version 0.2.
var v1Scopes = []string{"esi-skills.read_skills.v1", "esi-skills.read_skillqueue.v1", "esi-clones.read_clones.v1",
	"esi-clones.read_implants.v1", "esi-assets.read_assets.v1", "esi-universe.read_structures.v1",
	"esi-wallet.read_character_wallet.v1", "esi-markets.read_character_orders.v1", "esi-industry.read_character_jobs.v1",
	"esi-characters.read_blueprints.v1", "esi-planets.manage_planets.v1", "esi-location.read_location.v1",
	"esi-location.read_ship_type.v1", "esi-location.read_online.v1", "esi-fittings.read_fittings.v1", "esi-characters.read_loyalty.v1"}

func TestOverview_AfterAnUpgrade(t *testing.T) {
	f := setup(t)
	f.srv.user.endpoints = madeUp()
	f.Character(f.A, 7, "Zed")
	f.granted(f.A, 7, v1Scopes)
	f.syncedAll(f.A, 7)
	f.Login(f.A)
	f.as(f.A)
	body := f.get("/").Body.String()
	has(t, "upgraded", body, "Your data is up to date, and more can be added", "Zed needs your permission for more", "Contracts, Mining and 2 more",
		"Not allowed yet", "4 kinds of data", `action="/characters/7/authorize"`, "!out of date", "!has to be authorized", "!Structures", "!Mail")
	if n := strings.Count(body, "needs your permission for more"); n != 1 {
		t.Errorf("said %d times", n)
	}
	if n := strings.Count(body, "<li class="); n != 17 {
		t.Errorf("%d kinds listed", n)
	}

	f.post("/characters/7/authorize")
	if !slices.Equal(f.sso.scopes, perms.Core) {
		t.Errorf("asked for %v", f.sso.scopes)
	}
	f.granted(f.A, 7, perms.Core)
	has(t, "just authorized", f.get("/").Body.String(), "being fetched for the first time", "!Needs attention", "!Late")
	f.syncedAll(f.A, 7)
	has(t, "authorized", f.get("/").Body.String(), "Your data is up to date</h1>", "!Needs attention", "!Not allowed yet")
}

func TestOverview_CorporationByRole(t *testing.T) {
	f := setup(t)
	f.srv.user.endpoints = madeUp()
	f.Character(f.A, 7, "Zed")
	f.granted(f.A, 7, perms.Scopes(perms.Options))
	f.as(f.A)
	f.choose(7, perms.Corporation)
	st := f.Of(f.A).Store
	if err := errors.Join(st.SetAffiliation(ctx, 7, 98_000_001, 0, "Corp", ""),
		st.PutDocument(ctx, 7, perms.Corporation, "roles", syncer.Roles{Roles: []string{"Accountant"}}, time.Now())); err != nil {
		t.Fatal(err)
	}
	f.syncedAll(f.A, 7)
	has(t, "accountant", f.get("/").Body.String(), "Corporation wallets", "Corporation journal", "Corporation medals", "!Structures", "!Mail labels")
}
