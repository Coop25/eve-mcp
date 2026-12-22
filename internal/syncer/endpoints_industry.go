package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
)

// industryEndpoints are jobs, blueprints, planets and mining.
var industryEndpoints = []Endpoint{
	{
		// The document has the jobs that EVE lists, of 90 days; finished ones are kept as records.
		Name: "industry_jobs", Label: "Industry jobs", Group: GroupIndustry, Scope: "esi-industry.read_character_jobs.v1",
		Every: 15 * time.Minute, Kinds: []string{"industry_jobs"},
		Fetch: one("/characters/%d/industry/jobs?include_completed=true", func(ctx context.Context, f *Fetch, v *[]esidata.IndustryJob) error {
			finished := slices.DeleteFunc(slices.Clone(*v), func(j esidata.IndustryJob) bool {
				return j.Status != "delivered" && j.Status != "cancelled" && j.Status != "reverted"
			})
			records, err := recordsOf(finished, func(j esidata.IndustryJob) (int64, time.Time) {
				if j.CompletedDate != nil {
					return j.ID, *j.CompletedDate
				}
				return j.ID, j.EndDate
			})
			if err != nil {
				return err
			}
			if err := f.Record(ctx, "industry_jobs", records); err != nil {
				return err
			}
			return f.Put(ctx, v)
		}),
	},
	{
		Name: "blueprints", Label: "Blueprints", Group: GroupIndustry, Scope: "esi-characters.read_blueprints.v1",
		Every: 2 * time.Hour, Fetch: pagedDoc[esidata.Blueprint]("/characters/%d/blueprints"),
	},
	{
		Name: "planets", Label: "Planets", Group: GroupIndustry, Scope: "esi-planets.manage_planets.v1",
		Every: time.Hour, Fetch: fetchPlanets,
	},
	{
		Name: "mining", Label: "Mining", Group: GroupIndustry, Scope: "esi-industry.read_character_mining.v1",
		Every: time.Hour, Kinds: []string{"mining"},
		Fetch: history("/characters/%d/mining", "mining", minedKey),
	},
}

// fetchPlanets requests the layout of every colony each time: there are at
// most six, and EVE's list and layouts are not cached together, so that the
// list's last_update cannot tell whether a layout is still the same.
func fetchPlanets(ctx context.Context, f *Fetch) (esi.Meta, error) {
	colonies := []esidata.Colony{}
	meta, err := f.Get(ctx, fmt.Sprintf("/characters/%d/planets", f.Char.ID), &colonies)
	if err != nil {
		return meta, err
	}
	meta.ETag = "" // it says nothing about the layouts
	var before []esidata.Colony
	_, _ = f.Store.Document(ctx, f.Char.ID, f.ep.Name, &before)
	for i, c := range colonies {
		layout := new(esidata.ColonyLayout)
		_, err := f.Get(ctx, fmt.Sprintf("/characters/%d/planets/%d", f.Char.ID, c.PlanetID), layout)
		var status *esi.StatusError
		switch {
		case err == nil:
			colonies[i].Layout = layout
		case !errors.As(err, &status), status.Status == http.StatusTooManyRequests, status.Status == 420:
			return meta, err // EVE is not to be asked now, or cannot be reached
		default: // keep the last one, with its time
			if j := slices.IndexFunc(before, func(b esidata.Colony) bool { return b.PlanetID == c.PlanetID }); j >= 0 {
				colonies[i].Layout, colonies[i].LastUpdate = before[j].Layout, before[j].LastUpdate
			}
		}
	}
	return meta, f.Put(ctx, colonies)
}

// minedKey makes an ID out of what tells ledger entries apart, since EVE gives
// none. Each part has its own bits, so two entries never share one: 14 for the
// day since 2000 (until 2044), 24 for the system (they are 30 to 37 million)
// and 24 for the item (now below 400 thousand).
func minedKey(m esidata.Mined) (int64, time.Time) {
	day, _ := time.Parse(time.DateOnly, m.Date)
	days := int64(day.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) / (24 * time.Hour))
	return days<<48 | (m.SystemID-30_000_000)&(1<<24-1)<<24 | int64(m.TypeID)&(1<<24-1), day
}
