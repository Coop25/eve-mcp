package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	maxFittings = 100
	maxFitTexts = 5
)

type fittingsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Name       string `json:"name,omitempty" jsonschema:"the whole name of a fit, to get it as EFT text"`
	Filter     string `json:"filter,omitempty" jsonschema:"only fits whose name or ship contains this text"`

	texts bool // of all, also without a name
}

type fittingOut struct {
	Name        string   `json:"name"`
	Ship        string   `json:"ship"`
	Characters  []string `json:"characters" jsonschema:"who has it saved"`
	Description string   `json:"description,omitempty"`
	EFT         string   `json:"eft,omitempty"`
}

type fittingsOut struct {
	Fittings []fittingOut `json:"fittings"`
	Omitted  int          `json:"omitted"`
	Notes    charNotes    `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf string       `json:"data_as_of"`
}

func (d *deps) getFittings(ctx context.Context, in fittingsIn) (fittingsOut, error) {
	out := fittingsOut{Fittings: []fittingOut{}}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	d.charFresh(ctx, chars, "fittings")
	if out.DataAsOf, err = d.charAsOf(ctx, chars, "fittings"); err != nil {
		return out, err
	}
	type owned struct {
		esidata.Fitting
		by string
	}
	var all []owned
	var types []int32
	for _, c := range chars {
		l, err := charDoc[[]esidata.Fitting](ctx, d, c, "fittings")
		if err := out.Notes.take(err); err != nil {
			return out, err
		}
		for _, f := range l {
			all, types = append(all, owned{f, security.Sanitize(c.Name)}), append(types, f.ShipTypeID)
			for _, i := range f.Items {
				types = append(types, i.TypeID)
			}
		}
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	name, filter := security.Sanitize(in.Name), strings.ToLower(strings.TrimSpace(in.Filter))
	seen := map[string]int{} // the same fit is often saved by several characters
	for _, f := range all {
		o := fittingOut{Name: security.Sanitize(f.Name), Ship: typeName(f.ShipTypeID), Characters: []string{f.by}, Description: security.Sanitize(f.Description)}
		if name != "" && !strings.EqualFold(o.Name, name) || !strings.Contains(strings.ToLower(o.Name), filter) && !strings.Contains(strings.ToLower(o.Ship), filter) {
			continue
		}
		o.EFT = eftText(o.Ship, o.Name, f.Items, typeName)
		if i, ok := seen[o.EFT]; ok {
			if have := &out.Fittings[i].Characters; !slices.Contains(*have, f.by) {
				*have = append(*have, f.by)
			}
			continue
		}
		seen[o.EFT] = len(out.Fittings)
		out.Fittings = append(out.Fittings, o)
	}
	if name != "" && len(out.Fittings) == 0 {
		out.Notes.add("no saved fit has the name %q; leave name out to list them", name)
	}
	slices.SortStableFunc(out.Fittings, func(a, b fittingOut) int {
		return cmp.Or(cmp.Compare(a.Ship, b.Ship), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	limit := maxFitTexts
	if name == "" {
		limit = maxFittings
		for i := range out.Fittings {
			if !in.texts {
				out.Fittings[i].EFT = ""
			}
		}
	}
	out.Fittings = first(out.Fittings, limit, &out.Omitted)
	return out, nil
}

// eftText writes a fit the way the game and other tools read it.
func eftText(ship, name string, items []esidata.FittingItem, typeName func(int32) string) string {
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b esidata.FittingItem) int { return cmp.Compare(a.Flag, b.Flag) })
	var b strings.Builder
	fmt.Fprintf(&b, "[%s, %s]\n", ship, name)
	placed := make([]bool, len(items))
	for _, rack := range []string{"LoSlot", "MedSlot", "HiSlot", "RigSlot", "SubSystemSlot", "ServiceSlot", "DroneBay", "FighterBay", ""} {
		empty := true
		for i, item := range items {
			if placed[i] || !strings.HasPrefix(item.Flag, rack) {
				continue
			}
			if empty {
				b.WriteString("\n")
				empty = false
			}
			placed[i] = true
			b.WriteString(typeName(item.TypeID))
			if item.Quantity > 1 || !strings.Contains(rack, "Slot") {
				fmt.Fprintf(&b, " x%d", item.Quantity)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
