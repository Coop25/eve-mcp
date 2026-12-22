package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

const testCorp = 98000009

// corp makes the fixture's character a director of testCorp, for whom EVE has
// these answers, by path with query. An answer that is a number is a status.
func (f *fixture) corp(answers map[string]string) (asked *[]string) {
	f.t.Helper()
	asked = &[]string{}
	f.api(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.RequestURI()
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			path += " " + strings.TrimSpace(string(b))
		}
		*asked = append(*asked, path)
		a, ok := answers[path]
		if !ok {
			f.t.Errorf("unexpected request %s", path)
		}
		if pages, rest, ok := strings.Cut(a, "|"); ok {
			w.Header().Set("X-Pages", pages)
			a = rest
		}
		var status int
		if _, err := fmt.Sscanf(a, "%d", &status); err == nil {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(a))
	})
	f.w.endpoints = Endpoints
	c := store.Character{ID: 7, Name: "Zed", Scopes: perms.Scopes(perms.Options), TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}
	err := errors.Join(f.st.UpsertCharacter(ctx, c), f.st.SetAffiliation(ctx, 7, testCorp, 0, "Corp", ""))
	f.options(perms.Corporation)
	if err = errors.Join(err, f.st.PutDocument(ctx, 7, perms.Corporation, rolesDoc, Roles{Roles: []string{"Director"}}, t0)); err != nil {
		f.t.Fatal(err)
	}
	return asked
}

func (f *fixture) fetchOK(endpoint string) {
	f.t.Helper()
	if err := f.w.EnsureFresh(ctx, f.sp, 7, endpoint); err != nil {
		f.t.Fatalf("%s: %v", endpoint, err)
	}
}

func stored[T any](f *fixture, name string) (v T) {
	f.t.Helper()
	if _, err := f.st.Document(ctx, 7, name, &v); err != nil {
		f.t.Fatalf("%s: %v", name, err)
	}
	return v
}

func (f *fixture) records(kind string) []store.Record {
	f.t.Helper()
	l, err := f.st.Records(ctx, 7, kind, time.Time{}, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func TestCorporationEndpoints_AllBelongToTheOption(t *testing.T) {
	kinds := map[string]bool{}
	for _, ep := range corporationEndpoints {
		if ep.Option != perms.Corporation || ep.Group != GroupCorporation || ep.Name != rolesDoc && !strings.HasPrefix(ep.Name, "corp_") || ep.Every < 15*time.Minute {
			t.Errorf("%+v", ep)
		}
		if ep.Scope != "" && !slices.Contains(perms.Of(perms.Corporation), ep.Scope) {
			t.Errorf("%s: %s is not among the option's permissions", ep.Name, ep.Scope)
		}
		if ep.Roles != nil && !slices.Contains(ep.Roles, "Director") {
			t.Errorf("%s: a director may not see it", ep.Name)
		}
		for _, k := range ep.Kinds {
			if kinds[k] || !strings.HasPrefix(k, "corp_") {
				t.Errorf("%s: kind %s", ep.Name, k)
			}
			kinds[k] = true
		}
	}
}

// The character changes its corporation while EVE answers about the old one.
func TestCorporation_ChangeDuringFetch(t *testing.T) {
	other := func(f *fixture) {
		if err := f.st.SetAffiliation(ctx, 7, 98000010, 0, "Other", "", ofCorporation(f.w.endpoints)); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{"corp_wallets", "corp_order_history"} {
		f := setup(t)
		f.corp(nil)
		f.api(func(w http.ResponseWriter, r *http.Request) {
			other(f)
			w.Header().Set("ETag", `"x"`)
			_, _ = w.Write([]byte(`[{"division":1,"balance":5,"order_id":3,"issued":"2026-12-01T00:00:00Z"}]`))
		})
		if err := f.w.EnsureFresh(ctx, f.sp, 7, name); !errors.Is(err, store.ErrOtherCorporation) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := f.st.Document(ctx, 7, name, new(any)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: the old corporation's data is stored under the new one", name)
		}
		if l := f.records(name); len(l) != 0 {
			t.Errorf("%s: %d records", name, len(l))
		}
		if _, ok, _ := f.st.GetSyncState(ctx, 7, name); ok {
			t.Errorf("%s: counts as synced for the new corporation", name)
		}
	}
}

// What is deleted after it was stored, but before the fetch ends, must not
// count as synced: its ETag would keep it away for good.
func TestSyncState_GoesWithTheData(t *testing.T) {
	for name, gone := range map[string]func(f *fixture) error{
		"other corporation": func(f *fixture) error {
			return f.st.SetAffiliation(ctx, 7, 98000010, 0, "Other", "", ofCorporation(f.w.endpoints))
		},
		"option off": func(f *fixture) error { f.options(); return nil },
	} {
		f := setup(t)
		f.corp(nil)
		ep, _ := Find("corp_wallets")
		ep.Fetch = func(ctx context.Context, x *Fetch) (esi.Meta, error) {
			return esi.Meta{ETag: `"x"`}, errors.Join(x.Put(ctx, 1), gone(f))
		}
		f.w.endpoints = []Endpoint{ep}
		if err := f.w.EnsureFresh(ctx, f.sp, 7, ep.Name); err == nil {
			t.Errorf("%s: no error", name)
		}
		if _, ok, _ := f.st.GetSyncState(ctx, 7, ep.Name); ok {
			t.Errorf("%s: counts as synced", name)
		}
	}
}

func TestCorpJournal_DivisionsDoNotCollide(t *testing.T) {
	f := setup(t)
	answers := map[string]string{}
	for i := range 7 {
		answers[fmt.Sprintf("/corporations/98000009/wallets/%d/journal", i+1)] = `[]`
	}
	entry := `{"id":5,"date":"2026-12-20T00:00:00Z","ref_type":"corporation_account_withdrawal","amount":%s,"balance":10.5,"description":"d","first_party_id":98000009,"second_party_id":98000009,"new_field":1}`
	answers["/corporations/98000009/wallets/1/journal"] = `2|[` + fmt.Sprintf(entry, "-3") + `]`
	answers["/corporations/98000009/wallets/1/journal?page=2"] = `[{"id":4,"date":"2026-12-19T00:00:00Z","ref_type":"bounty_prizes","description":"no amount"}]`
	answers["/corporations/98000009/wallets/2/journal"] = `[` + fmt.Sprintf(entry, "3") + `]`
	answers["/corporations/98000009/wallets/3/journal"] = `403`
	asked := f.corp(answers)
	f.fetchOK("corp_journal")
	one, two := f.records("corp_journal_1"), f.records("corp_journal_2")
	if len(*asked) != 8 || len(one) != 2 || len(two) != 1 {
		t.Fatalf("asked %v, %d and %d entries", *asked, len(one), len(two))
	}
	var a, b esidata.CorpJournalEntry
	if err := errors.Join(json.Unmarshal(one[0].Body, &a), json.Unmarshal(two[0].Body, &b)); err != nil || a.Amount != -3 || b.Amount != 3 || a.FirstPartyID != testCorp {
		t.Errorf("%+v %+v %v", a, b, err)
	}
}

func TestCorpJournal_AllRefusedFails(t *testing.T) {
	f := setup(t)
	answers := map[string]string{}
	for i := range 7 {
		answers[fmt.Sprintf("/corporations/98000009/wallets/%d/journal", i+1)] = `403`
	}
	f.corp(answers)
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "corp_journal"); err == nil {
		t.Error("no error")
	}
	if f.status7() != store.TokenOK {
		t.Error("a missing role counts as a missing permission")
	}
}

func TestCorpTransactions_GoesBackToWhatIsKnown(t *testing.T) {
	f := setup(t)
	answers := map[string]string{}
	for i := range 7 {
		answers[fmt.Sprintf("/corporations/98000009/wallets/%d/transactions", i+1)] = `[]`
	}
	const row = `{"transaction_id":%d,"date":"2026-12-20T00:00:00Z","type_id":34,"quantity":2,"unit_price":1.5,"is_buy":true,"client_id":1,"location_id":60003760,"journal_ref_id":1}`
	const first = "/corporations/98000009/wallets/1/transactions"
	answers[first] = "[" + fmt.Sprintf(row, 9) + "," + fmt.Sprintf(row, 8) + "]"
	answers[first+"?from_id=8"] = "[" + fmt.Sprintf(row, 7) + "]"
	answers[first+"?from_id=7"] = "[]"
	asked := f.corp(answers)
	f.fetchOK("corp_transactions")
	if l := f.records("corp_transactions_1"); len(l) != 3 || len(*asked) != 9 {
		t.Fatalf("%d records, asked %v", len(l), *asked)
	}
	*asked = nil
	f.advance(2 * time.Hour)
	f.fetchOK("corp_transactions")
	if len(*asked) != 7 {
		t.Errorf("asked for what is known: %v", *asked)
	}
}

func TestCorpAssets_NamesOfWhatHoldsThings(t *testing.T) {
	f := setup(t)
	f.corp(map[string]string{
		"/corporations/98000009/assets": `[
			{"item_id":1,"type_id":27,"location_id":60003760,"location_flag":"OfficeFolder","location_type":"station","quantity":1,"is_singleton":true},
			{"item_id":2,"type_id":17366,"location_id":1,"location_flag":"CorpSAG2","location_type":"item","quantity":1,"is_singleton":true},
			{"item_id":3,"type_id":34,"location_id":2,"location_flag":"Unlocked","location_type":"item","quantity":500,"is_singleton":false},
			{"item_id":4,"type_id":587,"location_id":1,"location_flag":"CorpSAG1","location_type":"item","quantity":1,"is_singleton":true}]`,
		"/corporations/98000009/assets/names [2]": `[{"item_id":2,"name":"Ore box"}]`,
	})
	f.fetchOK("corp_assets")
	if v := stored[esidata.CorpAssets](f, "corp_assets"); len(v.Items) != 4 || v.Items[2].Quantity != 500 || len(v.Names) != 1 || v.Names[2] != "Ore box" {
		t.Errorf("%+v", v)
	}
}

func TestCorpContracts_ItemsOnce(t *testing.T) {
	f := setup(t)
	const row = `{"contract_id":%d,"type":%q,"status":%q,"issuer_id":1,"issuer_corporation_id":98000009,"assignee_id":0,"acceptor_id":0,"for_corporation":true,"availability":"public","date_issued":"2026-12-%02dT00:00:00Z","date_expired":"2027-01-01T00:00:00Z","price":5}`
	list := func(status string) string {
		return "[" + strings.Join([]string{fmt.Sprintf(row, 1, "item_exchange", status, 1), fmt.Sprintf(row, 2, "courier", "in_progress", 2),
			fmt.Sprintf(row, 3, "auction", "outstanding", 3), fmt.Sprintf(row, 4, "item_exchange", "outstanding", 4)}, ",") + "]"
	}
	const path = "/corporations/98000009/contracts"
	answers := map[string]string{path: list("outstanding"), path + "/1/items": `[{"record_id":1,"type_id":34,"quantity":7,"is_included":true,"is_singleton":false}]`,
		path + "/3/items": "404", path + "/4/items": "403"}
	asked := f.corp(answers)
	f.fetchOK("corp_contracts")
	if want := []string{path, path + "/4/items", path + "/3/items", path + "/1/items"}; !slices.Equal(*asked, want) {
		t.Errorf("asked %v, want %v", *asked, want)
	}
	if l := f.records("corp_contract_items"); len(l) != 2 {
		t.Errorf("%d contracts with items", len(l))
	}
	*asked, answers[path] = nil, list("finished")
	f.advance(time.Hour)
	f.fetchOK("corp_contracts")
	if want := []string{path, path + "/4/items"}; !slices.Equal(*asked, want) {
		t.Errorf("then asked %v, want %v", *asked, want)
	}
	r, err := f.st.Record(ctx, 7, "corp_contracts", 1)
	var c esidata.CorpContract
	if err = errors.Join(err, json.Unmarshal(r.Body, &c)); err != nil || c.Status != "finished" || len(f.records("corp_contracts")) != 4 {
		t.Errorf("%+v %v", c, err)
	}
}

func TestCorpJobs_FinishedToo(t *testing.T) {
	f := setup(t)
	const row = `[{"job_id":%d,"activity_id":1,"blueprint_type_id":2,"start_date":"2026-12-20T00:00:00Z","end_date":"2026-12-21T00:00:00Z","status":"delivered","runs":3,"installer_id":4,"facility_id":5}]`
	const path = "/corporations/98000009/industry/jobs?include_completed=true"
	f.corp(map[string]string{path: "2|" + fmt.Sprintf(row, 1), path + "&page=2": fmt.Sprintf(row, 2)})
	f.fetchOK("corp_jobs")
	if l := f.records("corp_jobs"); len(l) != 2 {
		t.Errorf("%d jobs", len(l))
	}
}

func TestCorpKills_NewestOnceAndTrimmed(t *testing.T) {
	f := setup(t)
	const recent = "/corporations/98000009/killmails/recent?page="
	var refs []string
	answers := map[string]string{}
	for i := range corpDetails + 3 {
		id := i + 1
		refs = append(refs, fmt.Sprintf(`{"killmail_id":%d,"killmail_hash":"h%d"}`, id, id))
		answers[fmt.Sprintf("/killmails/%d/h%d", id, id)] = `{"killmail_id":1,"killmail_time":"2026-12-20T00:00:00Z","solar_system_id":30000142,
			"victim":{"character_id":5,"corporation_id":6,"damage_taken":9,"ship_type_id":587,"items":[{"flag":5,"item_type_id":34,"quantity_dropped":4,"singleton":0}]},
			"attackers":[{"character_id":10,"corporation_id":98000009,"damage_done":1,"final_blow":false,"security_status":0},
				{"character_id":11,"corporation_id":77,"damage_done":1,"final_blow":true,"security_status":0},{"character_id":12,"corporation_id":77,"damage_done":1,"final_blow":false,"security_status":0}]}`
	}
	answers[recent+"1"] = "2|[" + strings.Join(refs[:10], ",") + "]"
	answers[recent+"2"] = "[" + strings.Join(refs[9:], ",") + "]"
	answers["/killmails/53/h53"] = "404"
	asked := f.corp(answers)
	f.fetchOK("corp_kills")
	if (*asked)[2] != "/killmails/53/h53" || len(*asked) != 2+corpDetails || len(f.records("corp_kills")) != corpDetails-1 {
		t.Fatalf("asked %d, first %s, stored %d", len(*asked), (*asked)[2], len(f.records("corp_kills")))
	}
	var k esidata.CorpKill
	if err := json.Unmarshal(f.records("corp_kills")[0].Body, &k); err != nil || k.AttackerCount != 3 || len(k.Attackers) != 2 || !k.Attackers[1].FinalBlow || k.Victim.Items[0].Dropped != 4 {
		t.Errorf("%+v %v", k, err)
	}
	*asked = nil
	f.advance(time.Hour)
	f.fetchOK("corp_kills")
	if len(*asked) != 2+4 { // the three oldest, and the one EVE did not have
		t.Errorf("then asked %v", *asked)
	}
}

// What is known of other people is only what tools show.
func TestCorpMembers_NotWhereTheyAre(t *testing.T) {
	f := setup(t)
	f.corp(map[string]string{"/corporations/98000009/membertracking": `[{"character_id":5,"location_id":30000142,"base_id":60003760,"ship_type_id":587,"logon_date":"2026-12-20T00:00:00Z","logoff_date":"2026-12-20T01:00:00Z"}]`})
	f.fetchOK("corp_member_tracking")
	b, _ := json.Marshal(stored[any](f, "corp_member_tracking"))
	if s := string(b); !strings.Contains(s, "2026-12-20T01:00:00Z") || strings.Contains(s, "30000142") || strings.Contains(s, "587") || strings.Contains(s, "60003760") {
		t.Errorf("stored %s", s)
	}
}

func TestCorpMining_AmountsGrow(t *testing.T) {
	f := setup(t)
	const path = "/corporation/98000009/mining/observers"
	const row = `{"character_id":5,"last_updated":"2026-12-21","quantity":%d,"recorded_corporation_id":98000009,"type_id":%d}`
	answers := map[string]string{
		path:        `[{"observer_id":1,"observer_type":"structure","last_updated":"2026-12-20"},{"observer_id":2,"observer_type":"structure","last_updated":"2026-12-21"},{"observer_id":3,"observer_type":"structure","last_updated":"2026-12-19"}]`,
		path + "/1": "[" + fmt.Sprintf(row, 10, 45490) + "," + fmt.Sprintf(row, 10, 45491) + "]",
		path + "/2": "[" + fmt.Sprintf(row, 10, 45490) + "]",
		path + "/3": "403",
	}
	asked := f.corp(answers)
	f.fetchOK("corp_mining")
	if len(f.records("corp_mining")) != 3 || (*asked)[1] != path+"/2" {
		t.Fatalf("%d records, asked %v", len(f.records("corp_mining")), *asked)
	}
	answers[path+"/2"] = "[" + fmt.Sprintf(row, 25, 45490) + "]"
	f.advance(4 * time.Hour)
	f.fetchOK("corp_mining")
	sum := int64(0)
	for _, r := range f.records("corp_mining") {
		var m esidata.CorpMined
		if err := json.Unmarshal(r.Body, &m); err != nil || m.ObserverID == 0 || !r.At.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%+v %v", m, err)
		}
		sum += m.Quantity
	}
	if sum != 45 || len(f.records("corp_mining")) != 3 {
		t.Errorf("%d mined in %d records", sum, len(f.records("corp_mining")))
	}
}

func TestCorpExtractions_MoonsAskedOnce(t *testing.T) {
	f := setup(t)
	const path = "/corporation/98000009/mining/extractions"
	asked := f.corp(map[string]string{
		path:                       `[{"structure_id":1,"moon_id":40000001,"extraction_start_time":"2026-12-20T00:00:00Z","chunk_arrival_time":"2026-12-25T00:00:00Z","natural_decay_time":"2026-12-25T03:00:00Z"}]`,
		"/universe/moons/40000001": `{"moon_id":40000001,"name":"Somewhere III - Moon 1","position":{"x":0,"y":0,"z":0},"system_id":30000001}`,
	})
	for range 2 {
		f.fetchOK("corp_extractions")
		f.advance(2 * time.Hour)
	}
	if v := stored[[]esidata.CorpExtraction](f, "corp_extractions"); len(v) != 1 || v[0].Moon != "Somewhere III - Moon 1" || len(*asked) != 3 {
		t.Errorf("%+v, asked %v", v, *asked)
	}
}

func TestCorpStructures_Details(t *testing.T) {
	f := setup(t)
	const path = "/corporations/98000009/"
	f.corp(map[string]string{
		path + "starbases":                      `[{"starbase_id":1,"system_id":30000001,"type_id":16213,"state":"online","moon_id":40000001},{"starbase_id":2,"system_id":30000001,"type_id":16213}]`,
		path + "starbases/1?system_id=30000001": `{"fuels":[{"type_id":4051,"quantity":900}],"allow_alliance_members":false}`,
		path + "starbases/2?system_id=30000001": `404`,
		"/universe/moons/40000001":              `404`,
		path + "structures/skyhooks":            `{"skyhooks":[{"id":5,"planet_id":40000002}]}`,
		path + "structures/skyhooks/5":          `{"id":5,"planet_id":40000002,"is_active":true,"state":"ShieldVulnerable","reagents":[{"type_id":81143,"secured_stock":5,"unsecured_stock":6,"last_cycle":"2026-12-20T00:00:00Z"}]}`,
		"/universe/planets/40000002":            `{"name":"Somewhere III","planet_id":40000002,"system_id":30000001,"type_id":11}`,
		path + "structures/sovereignty-hubs":    `{"sovereignty_hubs":[{"id":6,"solar_system_id":30000001}]}`,
		path + "structures/sovereignty-hubs/6":  `{"id":6,"solar_system_id":30000001,"reagent_bay":{"last_updated":"2026-12-22T00:00:00Z","reagents":[{"type_id":81143,"amount":480,"burning_per_hour":10}]},"upgrades":[]}`,
	})
	f.fetchOK("corp_starbases")
	f.fetchOK("corp_skyhooks")
	f.fetchOK("corp_sov_hubs")
	if v := stored[[]esidata.CorpStarbase](f, "corp_starbases"); len(v) != 2 || len(v[0].Fuels) != 1 || v[1].Fuels != nil || v[0].Moon != "" {
		t.Errorf("%+v", v)
	}
	if v := stored[[]esidata.CorpSkyhook](f, "corp_skyhooks"); len(v) != 1 || !v[0].Active || v[0].Planet != "Somewhere III" || v[0].Reagents[0].Unsecured != 6 {
		t.Errorf("%+v", v)
	}
	if v := stored[[]esidata.CorpSovHub](f, "corp_sov_hubs"); len(v) != 1 || v[0].ReagentBay.Reagents[0].PerHour != 10 {
		t.Errorf("%+v", v)
	}
}

func TestCorpProjects_FollowsTheCursor(t *testing.T) {
	f := setup(t)
	const path = "/corporations/98000009/projects?limit=100&before="
	const row = `{"id":"%s","last_modified":"2026-12-20T00:00:00Z","name":"P","progress":{"current":1,"desired":2},"state":"%s"}`
	f.corp(map[string]string{
		path + "0":     `{"cursor":{"before":"a+b","after":"z"},"projects":[` + fmt.Sprintf(row, "1", "Active") + `,` + fmt.Sprintf(row, "2", "Deleted") + `]}`,
		path + "a%2Bb": `{"cursor":{"before":"c"},"projects":[` + fmt.Sprintf(row, "1", "Active") + `,` + fmt.Sprintf(row, "3", "Active") + `]}`,
		path + "c":     `{"projects":[]}`,
	})
	f.fetchOK("corp_projects")
	if v := stored[[]esidata.CorpProject](f, "corp_projects"); len(v) != 2 || v[1].ID != "3" || v[0].Progress.Desired != 2 {
		t.Errorf("%+v", v)
	}
}
