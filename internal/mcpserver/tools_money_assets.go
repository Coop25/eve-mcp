package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// stack is an asset with where it is.
type stack struct {
	char   string // name
	typeID int32
	item   string
	isCopy bool // of a blueprint
	place  place
	at     int64  // the place's ID
	in     string // ships and containers around it, the outermost first
	bay    string
	qty    int64
	value  float64
}

// stacks are all assets of these characters.
func (d *deps) stacks(ctx context.Context, chars []store.Character, prices map[int32]float64) ([]stack, error) {
	all := make([]esidata.Assets, len(chars))
	var flat []esidata.Asset
	for i, c := range chars {
		var err error
		if all[i], err = storedDoc[esidata.Assets](ctx, d, c.ID, "assets"); err != nil {
			return nil, err
		}
		flat = append(flat, all[i].Items...)
	}
	names, err := typeNames(ctx, d.ref, flat, func(a esidata.Asset) int32 { return a.TypeID })
	if err != nil {
		return nil, err
	}
	nctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	places := map[int64]place{}
	out := make([]stack, 0, len(flat))
	for i, c := range chars {
		byID := make(map[int64]esidata.Asset, len(all[i].Items))
		for _, a := range all[i].Items {
			byID[a.ItemID] = a
		}
		roots := make([]int64, len(all[i].Items))
		first := len(out)
		for j, a := range all[i].Items {
			var around []string
			at := a.LocationID
			for range 10 { // deeper than EVE allows; a loop would never end
				outer, ok := byID[at]
				if !ok {
					break
				}
				n := names(outer.TypeID)
				if called := security.Sanitize(all[i].Names[outer.ItemID]); called != "" {
					n = fmt.Sprintf("%s (%s)", called, n)
				}
				around = append(around, n)
				at = outer.LocationID
			}
			slices.Reverse(around)
			roots[j] = at
			s := stack{char: security.Sanitize(c.Name), typeID: a.TypeID, item: names(a.TypeID), isCopy: a.BlueprintCopy != nil && *a.BlueprintCopy,
				in: strings.Join(around, " > "), bay: bayOf(a.LocationFlag), qty: a.Quantity}
			if !s.isCopy {
				s.value = prices[a.TypeID] * float64(a.Quantity)
			}
			out = append(out, s)
		}
		unique := slices.Clone(roots)
		slices.Sort(unique)
		d.addPlaces(nctx, c.ID, slices.Compact(unique), places)
		for j, r := range roots {
			out[first+j].place, out[first+j].at = places[r], r
		}
	}
	return out, nil
}

// bayOf says in which part of a ship something is, where that tells anything.
func bayOf(flag string) string {
	for _, p := range []string{"HiSlot", "MedSlot", "LoSlot", "RigSlot", "SubSystemSlot"} {
		if strings.HasPrefix(flag, p) {
			return "fitted"
		}
	}
	switch flag {
	case "Hangar", "HangarAll", "Unlocked", "AutoFit":
		return ""
	}
	return security.Sanitize(flag)
}

type assetsIn struct {
	Item       string `json:"item,omitempty" jsonschema:"only items whose name or group contains this text"`
	Location   string `json:"location,omitempty" jsonschema:"only what is in a station, structure, solar system, ship or container whose name contains this text"`
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most stacks to list, 50 by default, up to 150"`
}

type assetOut struct {
	Item          string  `json:"item"`
	Quantity      int64   `json:"quantity"`
	Value         float64 `json:"value"`
	Character     string  `json:"character"`
	Location      string  `json:"location"`
	System        string  `json:"system,omitempty" jsonschema:"of a structure"`
	In            string  `json:"in,omitempty" jsonschema:"the ship or container it is in, the outermost first"`
	Bay           string  `json:"bay,omitempty" jsonschema:"part of the ship, such as fitted or Cargo"`
	BlueprintCopy bool    `json:"blueprint_copy,omitempty"`
}

type assetSum struct {
	Item          string  `json:"item"`
	Quantity      int64   `json:"quantity"`
	Value         float64 `json:"value"`
	BlueprintCopy bool    `json:"blueprint_copy,omitempty"`
}

type assetsOut struct {
	TotalValue    float64    `json:"total_value" jsonschema:"of everything that matches, at EVE's average price; blueprint copies have no market price and count 0"`
	Totals        []assetSum `json:"totals" jsonschema:"sums per item, the most valuable first"`
	TotalsOmitted int        `json:"totals_omitted"`
	Found         []assetOut `json:"found"`
	Omitted       int        `json:"omitted"`
	Notes         []string   `json:"notes,omitempty"`
	DataAsOf      string     `json:"data_as_of"`
}

func (d *deps) searchAssets(ctx context.Context, in assetsIn) (assetsOut, error) {
	out := assetsOut{Totals: []assetSum{}, Found: []assetOut{}}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "assets")
	if err != nil {
		return out, err
	}
	prices := d.averages(ctx)
	if len(prices) == 0 {
		notes = append(notes, noPrices)
	}
	out.DataAsOf, out.Notes = asOf, notes
	all, err := d.stacks(ctx, chars, prices)
	if err != nil {
		return out, err
	}
	byType := map[int32]bool{}
	wanted := func(s stack) (bool, error) {
		if strings.TrimSpace(in.Item) == "" || contains(s.item, in.Item) {
			return true, nil
		}
		is, known := byType[s.typeID]
		if !known {
			t, _, err := d.ref.TypeByID(ctx, s.typeID)
			if err != nil {
				return false, err
			}
			is = contains(security.Sanitize(t.GroupName), in.Item)
			byType[s.typeID] = is
		}
		return is, nil
	}
	found, sums := map[stack]*assetOut{}, map[assetSum]*assetSum{}
	for _, s := range all {
		if !s.place.matches(in.Location) && !contains(s.in, in.Location) {
			continue
		}
		if ok, err := wanted(s); err != nil {
			return out, err
		} else if !ok {
			continue
		}
		out.TotalValue += s.value
		k := s
		k.qty, k.value, k.at = 0, 0, 0
		if found[k] == nil {
			found[k] = &assetOut{Item: s.item, Character: s.char, Location: s.place.Name, System: s.place.System, In: s.in, Bay: s.bay, BlueprintCopy: s.isCopy}
		}
		found[k].Quantity += s.qty
		found[k].Value += s.value
		sk := assetSum{Item: s.item, BlueprintCopy: s.isCopy}
		if sums[sk] == nil {
			sums[sk] = &assetSum{Item: s.item, BlueprintCopy: s.isCopy}
		}
		sums[sk].Quantity += s.qty
		sums[sk].Value += s.value
	}
	out.TotalValue = isk(out.TotalValue)
	for _, a := range found {
		a.Value = isk(a.Value)
		out.Found = append(out.Found, *a)
	}
	slices.SortFunc(out.Found, func(a, b assetOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Item, b.Item), cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.Character, b.Character),
			cmp.Compare(a.Location, b.Location), cmp.Compare(a.In, b.In), cmp.Compare(a.Bay, b.Bay))
	})
	limit := within(in.Limit, 50, 150)
	out.Found, out.Omitted = capped(out.Found, limit)
	out.Totals, out.TotalsOmitted = capped(sortedSums(sums), min(limit, 50))
	return out, nil
}

func sortedSums(sums map[assetSum]*assetSum) []assetSum {
	var out []assetSum
	for _, s := range sums {
		s.Value = isk(s.Value)
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b assetSum) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Item, b.Item), cmp.Compare(b.Quantity, a.Quantity))
	})
	return out
}

type assetSummaryIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most locations and items to list, 25 of each by default, up to 100"`
}

type assetPlace struct {
	Location   string   `json:"location"`
	System     string   `json:"system,omitempty" jsonschema:"of a structure"`
	Value      float64  `json:"value"`
	Stacks     int      `json:"stacks"`
	Characters []string `json:"characters"`
}

type assetSummaryOut struct {
	TotalValue       float64      `json:"total_value" jsonschema:"at EVE's average price"`
	BlueprintCopies  int          `json:"blueprint_copies" jsonschema:"they have no market price and count 0"`
	Locations        []assetPlace `json:"locations"`
	LocationsOmitted int          `json:"locations_omitted"`
	TopItems         []assetSum   `json:"top_items"`
	ItemsOmitted     int          `json:"items_omitted"`
	Notes            []string     `json:"notes,omitempty"`
	DataAsOf         string       `json:"data_as_of"`
}

func (d *deps) getAssetSummary(ctx context.Context, in assetSummaryIn) (assetSummaryOut, error) {
	out := assetSummaryOut{Locations: []assetPlace{}, TopItems: []assetSum{}}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "assets")
	if err != nil {
		return out, err
	}
	prices := d.averages(ctx)
	if len(prices) == 0 {
		notes = append(notes, noPrices)
	}
	out.DataAsOf, out.Notes = asOf, notes
	all, err := d.stacks(ctx, chars, prices)
	if err != nil {
		return out, err
	}
	type total struct {
		assetPlace
		who map[string]bool
	}
	places, sums := map[place]*total{}, map[assetSum]*assetSum{}
	for _, s := range all {
		p := places[s.place]
		if p == nil {
			p = &total{assetPlace{Location: s.place.Name, System: s.place.System}, map[string]bool{}}
			places[s.place] = p
		}
		p.Value += s.value
		p.Stacks++
		p.who[s.char] = true
		out.TotalValue += s.value
		if s.isCopy {
			out.BlueprintCopies++
		}
		k := assetSum{Item: s.item, BlueprintCopy: s.isCopy}
		if sums[k] == nil {
			sums[k] = &assetSum{Item: s.item, BlueprintCopy: s.isCopy}
		}
		sums[k].Quantity += s.qty
		sums[k].Value += s.value
	}
	out.TotalValue = isk(out.TotalValue)
	for _, p := range places {
		p.Value, p.Characters = isk(p.Value), slices.Sorted(maps.Keys(p.who))
		out.Locations = append(out.Locations, p.assetPlace)
	}
	slices.SortFunc(out.Locations, func(a, b assetPlace) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Location, b.Location))
	})
	limit := within(in.Limit, 25, 100)
	out.Locations, out.LocationsOmitted = capped(out.Locations, limit)
	out.TopItems, out.ItemsOmitted = capped(sortedSums(sums), limit)
	return out, nil
}
