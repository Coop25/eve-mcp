package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// answers serves bodies by path, 404 for others, and notes what was asked.
func (f *fixture) answers(bodies map[string]string) *[]string {
	asked := &[]string{}
	f.api(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		*asked = append(*asked, r.URL.Path)
		body, ok := bodies[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(body))
	})
	f.w.endpoints = characterEndpoints
	return asked
}

func (f *fixture) sync(endpoint string) {
	f.t.Helper()
	if err := f.w.EnsureFresh(ctx, f.sp, 7, endpoint); err != nil {
		f.t.Fatalf("%s: %v", endpoint, err)
	}
}

func document[T any](f *fixture, endpoint string) (v T) {
	f.t.Helper()
	if _, err := f.st.Document(ctx, 7, endpoint, &v); err != nil {
		f.t.Fatalf("%s: %v", endpoint, err)
	}
	return v
}

func TestCharacterEndpoints_Decode(t *testing.T) {
	f := setup(t)
	f.answers(map[string]string{
		"/characters/7":                                         `{"name":"Zed","birthday":"2015-01-01T00:00:00Z","corporation_id":1,"security_status":-1.5}`,
		"/characters/7/corporationhistory":                      `[{"record_id":2,"corporation_id":98000001,"start_date":"2020-01-01T00:00:00Z","is_deleted":true}]`,
		"/characters/7/attributes":                              `{"charisma":17,"bonus_remaps":2,"accrued_remap_cooldown_date":"2027-01-01T00:00:00Z"}`,
		"/characters/7/clones":                                  `{"home_location":{"location_id":60003760,"location_type":"station"},"jump_clones":[{"jump_clone_id":5,"location_id":1030000000001,"location_type":"structure","name":"Null","implants":[9899]}],"last_clone_jump_date":"2026-12-20T00:00:00Z"}`,
		"/characters/7/implants":                                `[9899,9941]`,
		"/characters/7/fatigue":                                 `{}`,
		"/characters/7/fittings":                                `[{"fitting_id":9,"name":"Logi","description":"","ship_type_id":11987,"items":[{"flag":"HiSlot0","quantity":1,"type_id":26914}]}]`,
		"/characters/7/loyalty/points":                          `[{"corporation_id":1000125,"loyalty_points":5000}]`,
		"/characters/7/standings":                               `[{"from_id":500003,"from_type":"faction","standing":5.5}]`,
		"/characters/7/medals":                                  `[{"medal_id":3,"title":"Brave","description":"d","reason":"r","corporation_id":98000001,"issuer_id":8,"date":"2024-01-01T00:00:00Z","status":"public","graphics":[]}]`,
		"/characters/7/titles":                                  `[{"name":"<b>Boss</b>","title_id":1}]`,
		"/characters/7/agents_research":                         `[{"agent_id":3008416,"points_per_day":50.5,"remainder_points":10,"skill_type_id":11450,"started_at":"2026-12-01T00:00:00Z"}]`,
		"/characters/7/fw/stats":                                `{"kills":{"last_week":1,"total":20,"yesterday":0},"victory_points":{"last_week":0,"total":5,"yesterday":0},"faction_id":500003,"current_rank":4}`,
		"/characters/7/freelance-jobs":                          `{"freelance_jobs":[{"id":"aaaa","last_modified":"2026-12-01T00:00:00Z","name":"Mine","progress":{"current":5,"desired":10},"state":"Active","reward":{"initial":100.5,"remaining":50}},{"id":"bbbb","name":"Gone","progress":{"current":0,"desired":1},"state":"Closed"}]}`,
		"/characters/7/freelance-jobs/aaaa/participation":       `{"contributed":3,"last_modified":"2026-12-01T00:00:00Z","state":"Committed"}`,
		"/characters/7/structures/mercenary-dens":               `{"mercenary_dens":[{"id":1040000000001,"planet_id":40009080}]}`,
		"/characters/7/structures/mercenary-dens/1040000000001": `{"id":1040000000001,"state":"Running","evolution":{"anarchy":{"amount":10,"level":"Level1"},"development":{"amount":0,"level":"Level0"}},"infomorphs":{"amount":77},"skyhook":{"corporation_id":98000001,"id":1,"planet_id":40009080},"type_id":85230}`,
		"/universe/planets/40009080":                            `{"name":"Jita III","planet_id":40009080}`,
		"/characters/7/mercenary-tactical-operations":           `{"operations":[{"id":"op-1","mercenary_den_id":1040000000001},{"id":"op-2","mercenary_den_id":1040000000001}]}`,
		"/characters/7/mercenary-tactical-operations/op-1":      `{"id":"op-1","mercenary_den_id":1040000000001,"state":"Available","expires":"2026-12-23T00:00:00Z","dungeon_type_id":1}`,
		"/characters/7/access-lists":                            `{"access_lists":[{"id":1},{"id":2}]}`,
		"/characters/7/access-lists/2":                          `{"id":2,"name":"Friends","description":"","membership":{"allow_everyone":false,"alliances":[],"characters":[{"access":"Admin","character_id":7}],"corporations":[]}}`,
		"/characters/7/military-campaigns/objectives":           `{"objectives":[{"campaign_id":"c1","contributed":5,"id":"o1","is_committed":true,"last_modified":"2026-12-20T00:00:00Z"}]}`,
		"/military-campaigns/c1/objectives/o1":                  `{"id":"o1","state":"Active","progress":43,"participants":{"committed":1,"contributors":2,"total":3}}`,
		"/characters/7/cosmetics/skinr":                         `{"licenses":[{"activated":true,"skinr_id":"s1","unactivated":2}]}`,
		"/characters/7/paragon-hub/skinr":                       `{"listings":[{"id":"l1","skinr_id":"s1","state":"listed","quantity":3,"seller_id":7,"created":"2026-12-01T00:00:00Z","expires":"2027-01-01T00:00:00Z","price":{"plex":50},"target":{"public":true}}]}`,
		"/cosmetics/skinr/s1":                                   `{"id":"s1","name":"Red","ship_type_id":587,"creator_id":1}`,
		"/characters/7/killmails/recent":                        `[]`,
	})
	for _, ep := range characterEndpoints {
		if ep.Every < 30*time.Minute || ep.Option != "" || ep.Scope != "" && !slices.Contains(perms.Core, ep.Scope) {
			t.Errorf("%s: every %v, option %q, scope %q", ep.Name, ep.Every, ep.Option, ep.Scope)
		}
		f.sync(ep.Name)
	}
	if p := document[esidata.Profile](f, "profile"); p.SecurityStatus == nil || *p.SecurityStatus != -1.5 || p.Birthday.Year() != 2015 {
		t.Errorf("profile %+v", p)
	}
	if h := document[[]esidata.CorporationStay](f, "corporation_history"); len(h) != 1 || !h[0].Deleted {
		t.Errorf("history %+v", h)
	}
	if r := document[esidata.Remaps](f, "remaps"); r.Bonus != 2 || r.Last != nil || r.NextFree == nil {
		t.Errorf("remaps %+v", r)
	}
	if c := document[esidata.Clones](f, "clones"); c.Home.LocationID != 60003760 || c.JumpClones[0].LocationID != 1030000000001 || c.JumpClones[0].Implants[0] != 9899 || c.LastJump == nil {
		t.Errorf("clones %+v", c)
	}
	if l := document[[]esidata.Fitting](f, "fittings"); l[0].Items[0].Flag != "HiSlot0" || l[0].ShipTypeID != 11987 {
		t.Errorf("fittings %+v", l)
	}
	if j := document[[]esidata.FreelanceJob](f, "freelance_jobs"); len(j) != 2 || j[0].Part == nil || j[0].Part.Contributed != 3 || j[0].Reward.Remaining != 50 || j[1].Part != nil || j[1].Reward != nil {
		t.Errorf("freelance jobs %+v", j)
	}
	if d := document[[]esidata.MercenaryDen](f, "mercenary_dens"); d[0].Planet != "Jita III" || d[0].Evolution.Anarchy.Level != "Level1" || d[0].Infomorphs.Amount != 77 {
		t.Errorf("dens %+v", d)
	}
	if o := document[[]esidata.MercenaryOperation](f, "mercenary_operations"); len(o) != 1 || o[0].State != "Available" {
		t.Errorf("operations %+v", o)
	}
	if a := document[[]esidata.AccessList](f, "access_lists"); len(a) != 1 || a[0].Name != "Friends" || a[0].Membership.Characters[0].Access != "Admin" {
		t.Errorf("access lists %+v", a)
	}
	if c := document[[]esidata.CampaignObjective](f, "campaigns"); len(c) != 1 || c[0].Status == nil || c[0].Status.Progress != 43 {
		t.Errorf("campaigns %+v", c)
	}
	if s := document[[]esidata.Skin](f, "skins"); s[0].Name != "Red" || s[0].ShipTypeID != 587 || s[0].Unactivated != 2 {
		t.Errorf("skins %+v", s)
	}
	if s := document[[]esidata.SkinListing](f, "skin_sales"); s[0].Name != "Red" || s[0].Price.PLEX != 50 {
		t.Errorf("sales %+v", s)
	}
}

func TestKills_OnceEachNewestFirst(t *testing.T) {
	f := setup(t)
	bodies := map[string]string{}
	var refs []string
	for id := 1; id <= newDetails+5; id++ {
		refs = append(refs, fmt.Sprintf(`{"killmail_id":%d,"killmail_hash":"h%d"}`, id, id))
		bodies[fmt.Sprintf("/killmails/%d/h%d", id, id)] = fmt.Sprintf(`{"killmail_id":%d,"killmail_time":"2026-12-%02dT00:00:00Z","solar_system_id":30000142,"victim":{"ship_type_id":587,"damage_taken":1},"attackers":[]}`, id, 1+id/3)
	}
	bodies["/characters/7/killmails/recent"] = "[" + strings.Join(refs, ",") + "]"
	delete(bodies, "/killmails/55/h55") // EVE does not give this one
	asked := f.answers(bodies)
	stored := func() []store.Record {
		l, err := f.st.Records(ctx, 7, killmailKind, time.Time{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	f.sync("kills")
	if l := stored(); len(l) != newDetails-1 || l[0].ID != 54 || len(*asked) != newDetails+1 {
		t.Fatalf("%d stored, %d asked", len(l), len(*asked))
	}
	*asked = nil
	f.advance(time.Hour)
	f.sync("kills")
	if l := stored(); len(l) != newDetails+4 || len(*asked) != 1+1+5 {
		t.Errorf("%d stored, asked %v", len(l), *asked)
	}
	var k esidata.Killmail
	if err := json.Unmarshal(stored()[0].Body, &k); err != nil || k.SystemID != 30000142 || k.Victim.ShipTypeID != 587 {
		t.Errorf("%+v %v", k, err)
	}
}

func TestKills_StopWhenEVELimits(t *testing.T) {
	f := setup(t)
	n := 0
	f.api(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/recent") {
			_, _ = w.Write([]byte(`[{"killmail_id":1,"killmail_hash":"a"},{"killmail_id":2,"killmail_hash":"b"},{"killmail_id":3,"killmail_hash":"c"}]`))
			return
		}
		if n++; n == 2 {
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte(`{"killmail_id":3,"killmail_time":"2026-12-20T00:00:00Z"}`))
	})
	f.w.endpoints = characterEndpoints
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "kills"); err == nil {
		t.Error("no error")
	}
	if l, _ := f.st.Records(ctx, 7, killmailKind, time.Time{}, 0); n != 2 || len(l) != 1 || l[0].ID != 3 {
		t.Errorf("%d requests, stored %v", n, l)
	}
}

func TestSkins_DesignsAskedForOnce(t *testing.T) {
	f := setup(t)
	asked := f.answers(map[string]string{
		"/characters/7/cosmetics/skinr": `{"licenses":[{"activated":true,"skinr_id":"s1","unactivated":0},{"activated":false,"skinr_id":"s2","unactivated":1}]}`,
		"/cosmetics/skinr/s1":           `{"id":"s1","name":"Red","ship_type_id":587}`,
	})
	f.sync("skins")
	*asked = nil
	f.advance(time.Hour)
	f.sync("skins")
	if want := []string{"/characters/7/cosmetics/skinr", "/cosmetics/skinr/s2"}; !slices.Equal(*asked, want) {
		t.Errorf("asked %v", *asked)
	}
	if s := document[[]esidata.Skin](f, "skins"); len(s) != 2 || s[0].Name != "Red" || s[1].Name != "" {
		t.Errorf("%+v", s)
	}
}

func TestNewest_FollowsTheCursor(t *testing.T) {
	f := setup(t)
	var cursors []string
	f.api(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/military-campaigns") {
			w.WriteHeader(404)
			return
		}
		c := r.URL.Query().Get("before")
		cursors = append(cursors, c)
		switch c {
		case "0":
			_, _ = w.Write([]byte(`{"cursor":{"before":"a+b","after":"z"},"objectives":[{"id":"new","campaign_id":"c","last_modified":"2026-12-02T00:00:00Z"}]}`))
		case "a+b":
			_, _ = w.Write([]byte(`{"cursor":{"before":"end"},"objectives":[{"id":"old","campaign_id":"c","last_modified":"2026-12-01T00:00:00Z"}]}`))
		default:
			_, _ = w.Write([]byte(`{"objectives":[]}`))
		}
	})
	f.w.endpoints = characterEndpoints
	f.sync("campaigns")
	if want := []string{"0", "a+b", "end"}; !slices.Equal(cursors, want) {
		t.Errorf("cursors %v", cursors)
	}
	if c := document[[]esidata.CampaignObjective](f, "campaigns"); len(c) != 2 || c[0].ID != "new" || c[0].Status != nil {
		t.Errorf("%+v", c)
	}
}

// Where a character is, its ship and its fleet are asked for live only.
func TestEndpoints_NoneAboutLocation(t *testing.T) {
	for _, ep := range Endpoints {
		if ep.Option == perms.Location || slices.Contains(perms.Of(perms.Location), ep.Scope) {
			t.Errorf("%s stores where a character is", ep.Name)
		}
	}
}

func TestCharacterEndpoints_NothingYet(t *testing.T) {
	f := setup(t)
	f.answers(map[string]string{"/characters/7/cosmetics/skinr": `{"licenses":[]}`})
	f.sync("skins")
	if s := document[[]esidata.Skin](f, "skins"); len(s) != 0 {
		t.Errorf("%+v", s)
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "clones"); err == nil {
		t.Error("no error for a 404")
	}
	var c esidata.Clones
	if _, err := f.st.Document(ctx, 7, "clones", &c); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("%v", err)
	}
}
