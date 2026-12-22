package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	nearlyFull   = 90 // percent
	storedAtMost = 10
	// groupProcessors is the item group of factories on planets.
	groupProcessors = 1028
	groupExtractors = 1063
)

type planetsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Filter     string `json:"filter,omitempty" jsonschema:"only colonies whose planet, planet type or product contains this text"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most colonies, default 30, at most 50"`
}

type extractorOut struct {
	Product string `json:"product"`
	Expires string `json:"expires,omitempty"`
	Expired bool   `json:"expired" jsonschema:"it stands still"`
}

type factoryOut struct {
	Makes string `json:"makes"`
	Count int    `json:"count"`
	Idle  int    `json:"idle_at_last_visit" jsonschema:"how many of them had nothing to work on then"`
}

type storedOut struct {
	Item   string `json:"item"`
	Amount int64  `json:"amount"`
}

type storageOut struct {
	Building    string      `json:"building"`
	FillPercent float64     `json:"fill_percent"`
	Contents    []storedOut `json:"contents"`
	Omitted     int         `json:"omitted,omitempty"`
}

type producedOut struct {
	Item    string  `json:"item"`
	PerHour float64 `json:"per_hour,omitempty" jsonschema:"when all its factories run; absent for raw materials"`
}

type colonyOut struct {
	Character  string         `json:"character"`
	Planet     string         `json:"planet"`
	Type       string         `json:"planet_type"`
	Level      int            `json:"command_center_level"`
	LastVisit  string         `json:"last_visit" jsonschema:"storage and factories are as they were then"`
	Attention  []string       `json:"attention" jsonschema:"what to do something about; empty when all is well"`
	NextExpiry string         `json:"next_expiry,omitempty" jsonschema:"when the next running extractor stops"`
	Products   []producedOut  `json:"products" jsonschema:"what leaves the colony, not what it uses up itself"`
	Extractors []extractorOut `json:"extractors"`
	Factories  []factoryOut   `json:"factories"`
	Storage    []storageOut   `json:"storage"`
}

type colonySlots struct {
	Character string `json:"character"`
	slotsOut
}

type planetsOut struct {
	Colonies []colonyOut   `json:"colonies" jsonschema:"those that need attention first, then the first to expire"`
	Omitted  int           `json:"omitted"`
	Slots    []colonySlots `json:"slots" jsonschema:"colonies used of those the skill allows"`
	answered
}

func (d *deps) getPlanets(ctx context.Context, in planetsIn) (out planetsOut, err error) {
	docs, err := docsOf[[]esidata.Colony](ctx, d, in.Characters, &out.answered, "planets", "skills")
	if err != nil {
		return out, err
	}
	schematics, err := d.ref.Schematics(ctx)
	if err != nil {
		return out, err
	}
	var planets []int64
	types := map[int32]bool{}
	for _, o := range docs {
		for _, c := range o.doc {
			planets = append(planets, c.PlanetID)
			if c.Layout == nil {
				continue
			}
			for _, p := range c.Layout.Pins {
				types[p.TypeID] = true
				for _, s := range p.Contents {
					types[s.TypeID] = true
				}
				if p.Extractor != nil {
					types[p.Extractor.ProductTypeID] = true
				}
				for id := range schematics[schematicOf(p)].Outputs {
					types[id] = true
				}
			}
		}
	}
	names, err := d.ref.PlanetNames(ctx, planets)
	if err != nil {
		return out, err
	}
	items, err := d.ref.Types(ctx, slices.Collect(maps.Keys(types)))
	if err != nil {
		return out, err
	}
	now := d.now()
	out.Slots = []colonySlots{}
	var list []colonyOut
	for _, o := range docs {
		levels, ok, err := d.levels(ctx, o.char)
		if err != nil {
			return out, err
		}
		name := security.Sanitize(o.char.Name)
		if ok {
			out.Slots = append(out.Slots, colonySlots{name, slotsOut{Used: len(o.doc), Total: 1 + levels[skillColonies]}})
		}
		for _, c := range o.doc {
			r := describeColony(c, schematics, items, now)
			r.Character = name
			r.Planet = cmp.Or(security.Sanitize(names[c.PlanetID]), fmt.Sprintf("planet %d", c.PlanetID))
			made := slices.ContainsFunc(r.Products, func(p producedOut) bool { return contains(p.Item, in.Filter) })
			if made || contains(r.Planet, in.Filter) || contains(r.Type, in.Filter) {
				list = append(list, r)
			}
		}
	}
	slices.SortStableFunc(list, func(a, b colonyOut) int {
		calm := func(c colonyOut) int { return min(1, len(c.Attention)) }
		return cmp.Or(cmp.Compare(calm(b), calm(a)), cmp.Compare(cmp.Or(a.NextExpiry, "~"), cmp.Or(b.NextExpiry, "~")), cmp.Compare(a.Planet, b.Planet))
	})
	out.Colonies, out.Omitted = capped(list, within(in.Limit, 30, 50))
	return out, nil
}

func schematicOf(p esidata.ColonyPin) int32 {
	if p.Factory != nil {
		return p.Factory.SchematicID
	}
	return p.SchematicID
}

func describeColony(c esidata.Colony, schematics map[int32]store.RefSchematic, items map[int32]store.RefType, now time.Time) colonyOut {
	r := colonyOut{Type: security.Sanitize(c.PlanetType), Level: c.UpgradeLevel, LastVisit: rfc3339(c.LastUpdate), Attention: []string{},
		Products: []producedOut{}, Extractors: []extractorOut{}, Factories: []factoryOut{}, Storage: []storageOut{}}
	if c.Layout == nil {
		r.Attention = append(r.Attention, "EVE did not give the layout of this colony")
		return r
	}
	item := func(id int32) string {
		return cmp.Or(security.Sanitize(items[id].Name), fmt.Sprintf("type %d", id))
	}
	attend := func(n int, what string) {
		if n > 0 {
			r.Attention = append(r.Attention, fmt.Sprintf("%d %s", n, what))
		}
	}
	var next time.Time
	var expired, unset, unused, idle, full int
	raw := map[int32]bool{}
	made, used := map[int32]float64{}, map[int32]bool{}
	factories := map[int32]*factoryOut{}
	for _, p := range c.Layout.Pins {
		schematic, known := schematics[schematicOf(p)]
		switch {
		case p.Extractor != nil:
			e := extractorOut{Product: "nothing"}
			if p.Extractor.ProductTypeID != 0 {
				e.Product = item(p.Extractor.ProductTypeID)
				raw[p.Extractor.ProductTypeID] = true
			}
			if p.ExpiryTime != nil {
				e.Expires = rfc3339(*p.ExpiryTime)
			}
			if e.Expired = p.ExpiryTime == nil || !p.ExpiryTime.After(now); e.Expired {
				expired++
			} else if next.IsZero() || p.ExpiryTime.Before(next) {
				next = *p.ExpiryTime
			}
			r.Extractors = append(r.Extractors, e)
		case schematicOf(p) != 0:
			f := factories[schematicOf(p)]
			if f == nil {
				f = &factoryOut{Makes: cmp.Or(security.Sanitize(schematic.Name), fmt.Sprintf("schematic %d", schematicOf(p)))}
				factories[schematicOf(p)] = f
			}
			f.Count++
			if !known {
				break
			}
			// One that works has begun a cycle less than a cycle ago.
			cycle := time.Duration(schematic.Seconds) * time.Second
			if p.LastCycleStart == nil || p.LastCycleStart.Add(cycle).Before(c.LastUpdate) {
				f.Idle++
				idle++
			}
			for id, n := range schematic.Outputs {
				made[id] += float64(n) / cycle.Hours()
			}
			for id := range schematic.Inputs {
				used[id] = true
			}
		case items[p.TypeID].Capacity > 0:
			s := storageOut{Building: item(p.TypeID), Contents: []storedOut{}}
			var volume float64
			contents := slices.SortedFunc(slices.Values(p.Contents), func(a, b esidata.ColonyStored) int { return cmp.Compare(b.Amount, a.Amount) })
			for _, x := range contents {
				volume += float64(x.Amount) * items[x.TypeID].Volume
			}
			contents, s.Omitted = capped(contents, storedAtMost)
			for _, x := range contents {
				s.Contents = append(s.Contents, storedOut{item(x.TypeID), x.Amount})
			}
			if s.FillPercent = math.Round(volume / items[p.TypeID].Capacity * 100); s.FillPercent >= nearlyFull {
				full++
			}
			r.Storage = append(r.Storage, s)
		case items[p.TypeID].GroupID == groupProcessors:
			unset++
		case items[p.TypeID].GroupID == groupExtractors:
			unused++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(factories)) {
		r.Factories = append(r.Factories, *factories[id])
	}
	for _, id := range slices.Sorted(maps.Keys(raw)) {
		if !used[id] {
			r.Products = append(r.Products, producedOut{Item: item(id)})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(made)) {
		if !used[id] {
			r.Products = append(r.Products, producedOut{Item: item(id), PerHour: made[id]})
		}
	}
	r.NextExpiry = optionalTime(next)
	attend(expired, "extractors stand still: restart them")
	attend(unused, "extractors were never started")
	attend(unset, "factories without a schematic")
	attend(idle, "factories had nothing to work on at the last visit")
	attend(full, "storages nearly full at the last visit")
	return r
}
