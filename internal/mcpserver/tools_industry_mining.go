package mcpserver

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

type miningIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Days       int    `json:"days,omitempty" jsonschema:"how many days back, default 30. EVE itself remembers 30; older entries are there from when the character was added"`
	Filter     string `json:"filter,omitempty" jsonschema:"only ores or solar systems whose name contains this text"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most rows in each list, default 50, at most 100"`
}

type minedOut struct {
	Name     string  `json:"name"`
	Quantity int64   `json:"quantity"`
	VolumeM3 float64 `json:"volume_m3"`
	Value    float64 `json:"value"`
}

type miningOut struct {
	Total       minedOut   `json:"total"`
	ByOre       []minedOut `json:"by_ore" jsonschema:"this and the next two: the most valuable first"`
	BySystem    []minedOut `json:"by_system"`
	ByCharacter []minedOut `json:"by_character"`
	ByDay       []minedOut `json:"by_day" jsonschema:"the newest first"`
	Omitted     int        `json:"omitted" jsonschema:"rows left out of all lists together"`
	answered
}

func (d *deps) getMining(ctx context.Context, in miningIn) (out miningOut, err error) {
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "mining")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	days := within(in.Days, 30, maxDays)
	// Entries are of whole days.
	since := d.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-days)
	type entry struct {
		who string
		esidata.Mined
	}
	var entries []entry
	var types []int32
	var systems []int64
	for _, c := range chars {
		list, err := recordsAs[esidata.Mined](ctx, d, c.ID, "mining", since)
		if err != nil {
			return out, err
		}
		for _, m := range list {
			entries = append(entries, entry{security.Sanitize(c.Name), m})
			types, systems = append(types, m.TypeID), append(systems, m.SystemID)
		}
	}
	item, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	ores, err := d.ref.Types(ctx, types)
	if err != nil {
		return out, err
	}
	system := map[int64]store.Name{}
	if len(entries) > 0 {
		system = d.lookUp(ctx, chars[0].ID, systems)
	}
	prices := d.averages(ctx)
	if len(prices) == 0 {
		out.note(noPrices)
	}
	out.Total.Name = "total"
	lists := [4]map[string]*minedOut{}
	for i := range lists {
		lists[i] = map[string]*minedOut{}
	}
	for _, e := range entries {
		ore, where := item(e.TypeID), cmp.Or(security.Sanitize(system[e.SystemID].Name), "unknown system")
		if !contains(ore, in.Filter) && !contains(where, in.Filter) {
			continue
		}
		volume, value := float64(e.Quantity)*ores[e.TypeID].Volume, float64(e.Quantity)*prices[e.TypeID]
		add := func(m *minedOut) {
			m.Quantity, m.VolumeM3, m.Value = m.Quantity+e.Quantity, m.VolumeM3+volume, m.Value+value
		}
		add(&out.Total)
		for i, key := range []string{ore, where, e.who, security.Sanitize(e.Date)} {
			if lists[i][key] == nil {
				lists[i][key] = &minedOut{Name: key}
			}
			add(lists[i][key])
		}
	}
	limit := within(in.Limit, 50, 100)
	for i, to := range []*[]minedOut{&out.ByOre, &out.BySystem, &out.ByCharacter, &out.ByDay} {
		rows := []minedOut{}
		for _, m := range lists[i] {
			rows = append(rows, *m)
		}
		slices.SortFunc(rows, func(a, b minedOut) int {
			if to == &out.ByDay {
				return cmp.Compare(b.Name, a.Name)
			}
			return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.Name, b.Name))
		})
		var omitted int
		*to, omitted = capped(rows, limit)
		out.Omitted += omitted
		for j := range *to {
			(*to)[j].round()
		}
	}
	out.Total.round()
	if len(prices) > 0 {
		out.note("values are EVE's average prices of the ore as mined, not refined or compressed")
	}
	return out, nil
}

func (m *minedOut) round() { m.VolumeM3, m.Value = isk(m.VolumeM3), isk(m.Value) }
