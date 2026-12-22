package syncer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
)

func TestIndustryEndpoints_AreAskedFor(t *testing.T) {
	for _, ep := range industryEndpoints {
		if ep.Option != "" || !slices.Contains(perms.Core, ep.Scope) || ep.Group != GroupIndustry || ep.Label == "" || ep.Every < 15*time.Minute {
			t.Errorf("%+v", ep)
		}
	}
}

func TestIndustryJobs_FinishedOnesAreKept(t *testing.T) {
	f := setup(t)
	job := func(id int, status, more string) string {
		return fmt.Sprintf(`{"job_id":%d,"activity_id":1,"blueprint_id":1000000000001,"blueprint_type_id":691,"product_type_id":587,"facility_id":60003760,"station_id":60003760,
			"installer_id":7,"runs":10,"status":%q,"duration":60,"start_date":"2026-12-20T00:00:00Z","end_date":"2026-12-21T00:00:00Z"%s}`, id, status, more)
	}
	answer := "[" + job(1, "active", "") + "," + job(2, "delivered", `,"completed_date":"2026-12-21T05:00:00Z","successful_runs":0`) + "," + job(3, "cancelled", "") + "]"
	f.api(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != "/characters/7/industry/jobs?include_completed=true" {
			t.Errorf("asked %s", r.URL)
		}
		_, _ = w.Write([]byte(answer))
	})
	f.w.endpoints = industryEndpoints
	for range 2 {
		if err := f.w.EnsureFresh(ctx, f.sp, 7, "industry_jobs"); err != nil {
			t.Fatal(err)
		}
		answer = "[" + job(4, "active", "") + "]" // EVE has forgotten the rest
		f.advance(time.Hour)
	}
	var now []esidata.IndustryJob
	if _, err := f.st.Document(ctx, 7, "industry_jobs", &now); err != nil || len(now) != 1 || now[0].ID != 4 || now[0].ProductTypeID != 587 {
		t.Errorf("%+v %v", now, err)
	}
	l, err := f.st.Records(ctx, 7, "industry_jobs", time.Time{}, 0)
	if err != nil || len(l) != 2 || l[0].ID != 2 || !l[0].At.Equal(time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)) || l[1].ID != 3 {
		t.Fatalf("%+v %v", l, err)
	}
	var j esidata.IndustryJob
	if err := json.Unmarshal(l[0].Body, &j); err != nil || j.SuccessfulRuns == nil || *j.SuccessfulRuns != 0 || j.Runs != 10 {
		t.Errorf("%+v %v", j, err)
	}
}

func TestPlanets_LayoutsAndFailures(t *testing.T) {
	f := setup(t)
	status := 200
	f.api(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/characters/7/planets":
			_, _ = w.Write([]byte(`[{"planet_id":1,"planet_type":"gas","solar_system_id":30000142,"owner_id":7,"upgrade_level":4,"num_pins":2,"last_update":"2026-12-22T0` + fmt.Sprint(status/100) + `:00:00Z"},
				{"planet_id":2,"planet_type":"ice","solar_system_id":30000142,"owner_id":7,"upgrade_level":4,"num_pins":2,"last_update":"2026-12-20T00:00:00Z"}]`))
		case strings.HasSuffix(r.URL.Path, "/1") && status != 200:
			w.WriteHeader(status)
		default:
			_, _ = w.Write([]byte(`{"links":[],"routes":[],"pins":[{"pin_id":1000000000001,"type_id":2848,"latitude":1,"longitude":2,"expiry_time":"2026-12-24T00:00:00Z",
				"extractor_details":{"product_type_id":2267,"cycle_time":3600,"qty_per_cycle":900,"heads":[{"head_id":0,"latitude":1,"longitude":1}]},"contents":[{"type_id":2267,"amount":5}]}]}`))
		}
	})
	f.w.endpoints = industryEndpoints
	load := func() (v []esidata.Colony) {
		t.Helper()
		if _, err := f.st.Document(ctx, 7, "planets", &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "planets"); err != nil {
		t.Fatal(err)
	}
	c := load()
	if len(c) != 2 || c[0].Layout == nil || c[1].Layout == nil || c[0].PlanetType != "gas" || c[0].Layout.Pins[0].Extractor.QtyPerCycle != 900 || c[0].Layout.Pins[0].Contents[0].Amount != 5 {
		t.Fatalf("%+v", c)
	}
	status = 404 // one that cannot be read leaves the others alone, and keeps what is known, with its age
	f.advance(2 * time.Hour)
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "planets"); err != nil {
		t.Fatal(err)
	}
	if c := load(); len(c) != 2 || c[0].Layout == nil || c[0].LastUpdate.Hour() != 2 || c[1].Layout == nil {
		t.Errorf("%+v", c)
	}
	status = 429 // EVE limits the character: stop, and leave everything as it was
	f.advance(2 * time.Hour)
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "planets"); err == nil {
		t.Error("no error")
	}
	if c := load(); c[0].LastUpdate.Hour() != 2 || c[0].Layout == nil {
		t.Errorf("%+v", c)
	}
}

func TestMining_TodaysEntryGrows(t *testing.T) {
	f := setup(t)
	amount := 100
	f.api(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Pages", "2")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"date":"2026-12-21","solar_system_id":30000142,"type_id":1230,"quantity":7}]`))
			return
		}
		_, _ = fmt.Fprintf(w, `[{"date":"2026-12-22","solar_system_id":30000142,"type_id":1230,"quantity":%d},{"date":"2026-12-22","solar_system_id":30000142,"type_id":1228,"quantity":1}]`, amount)
	})
	f.w.endpoints = industryEndpoints
	for range 2 {
		if err := f.w.EnsureFresh(ctx, f.sp, 7, "mining"); err != nil {
			t.Fatal(err)
		}
		amount = 250
		f.advance(2 * time.Hour)
	}
	l, err := f.st.Records(ctx, 7, "mining", time.Time{}, 0)
	if err != nil || len(l) != 3 {
		t.Fatalf("%+v %v", l, err)
	}
	var m esidata.Mined
	if err := json.Unmarshal(l[0].Body, &m); err != nil || m.TypeID != 1230 || m.Quantity != 250 || !l[0].At.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("%+v %v at %v", m, err, l[0].At)
	}
}

func TestMinedKey_NeverTheSameTwice(t *testing.T) {
	seen := map[int64]esidata.Mined{}
	for _, day := range []string{"2003-05-06", "2026-12-21", "2026-12-22", "2044-11-01"} {
		for _, system := range []int64{30000001, 30000142, 30000143, 31002604, 36000001, 46777215} {
			for _, ore := range []int32{1, 1228, 1230, 371027, 1<<24 - 1} {
				m := esidata.Mined{Date: day, SystemID: system, TypeID: ore}
				id, at := minedKey(m)
				if old, ok := seen[id]; ok || id <= 0 || at.Format(time.DateOnly) != day {
					t.Errorf("%+v: ID %d, also of %+v", m, id, old)
				}
				seen[id] = m
			}
		}
	}
}
