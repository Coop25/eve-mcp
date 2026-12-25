package mcpserver

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

// maxKind is how many modules one call tries at most.
const maxKind = 250

// Skills that say what a miner is for.
const (
	iceHarvesting = 16281
	gasHarvesting = 25544
)

// typed is a name in the way people type it: EVE has curly apostrophes in some.
func typed(name string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "’", "'"))
}

// kindWords are the words to look for, in lower case and without a plural s.
func kindWords(s string) (words []string) {
	for _, w := range strings.Fields(typed(s)) {
		if w = strings.TrimSuffix(w, "s"); w != "" {
			words = append(words, w)
		}
	}
	return words
}

// modulesOf are the types a kind means: every word of it is in the name of
// their group, or in their own. When they are none or more than maxKind, types
// is nil and groups are the names to choose from.
func modulesOf(all []dogma.Type, kind string) (types []dogma.Type, groups []string) {
	words := kindWords(kind)
	has := func(name string) func(string) bool {
		name = typed(name)
		return func(w string) bool { return strings.Contains(name, w) }
	}
	every := func(name string) bool {
		in := has(name)
		return len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return !in(w) })
	}
	var exact []dogma.Type
	partly, known := map[string]bool{}, map[string]bool{}
	for _, t := range all {
		if t.Category == dogma.CategoryCharge {
			continue
		}
		known[t.Group] = true
		if slices.ContainsFunc(words, has(t.Group)) {
			partly[t.Group] = true
		}
		if every(t.Group) || every(t.Name) {
			types = append(types, t)
		}
		if len(words) > 0 && slices.Equal(kindWords(t.Group), words) {
			exact = append(exact, t)
		}
	}
	if len(types) > maxKind && len(exact) > 0 {
		types = exact // "hybrid weapon" alone has too many with its rigs
	}
	switch {
	case len(types) > maxKind:
		found := map[string]bool{}
		for _, t := range types {
			found[t.Group] = true
		}
		return nil, slices.Sorted(maps.Keys(found))
	case len(types) > 0:
		return types, nil
	case len(partly) > 0:
		return nil, slices.Sorted(maps.Keys(partly))
	}
	return nil, slices.Sorted(maps.Keys(known))
}

// minesWhat is ore, ice or gas, or "" for what mines nothing. Their m³ can't
// be compared.
func minesWhat(t dogma.Type) string {
	switch {
	case !t.Mines:
		return ""
	case slices.Contains(t.Skills, iceHarvesting):
		return "ice"
	case slices.Contains(t.Skills, gasHarvesting):
		return "gas"
	}
	return "ore"
}

// takes is whether a charge goes into a module.
func takes(module, charge dogma.Type) bool {
	return slices.Contains(module.Charges, charge.GroupID) &&
		(module.ChargeSize == 0 || charge.ChargeSize == 0 || module.ChargeSize == charge.ChargeSize) &&
		(module.Capacity <= 0 || charge.Volume <= module.Capacity)
}

// ammoFor are the Tech I charges of the most damage that a weapon takes, by ID.
// There are none for what isn't a weapon. Of missiles they are one for each type
// of damage, and the ship decides which is best.
func ammoFor(all []dogma.Type, weapon dogma.Type) (best []dogma.Type) {
	for _, c := range all {
		if c.Category != dogma.CategoryCharge || c.Damage <= 0 || c.Tier != "Tech I" || !takes(weapon, c) {
			continue
		}
		switch {
		case len(best) == 0 || c.Damage > best[0].Damage:
			best = []dogma.Type{c}
		case c.Damage == best[0].Damage:
			best = append(best, c)
		}
	}
	slices.SortFunc(best, func(a, b dogma.Type) int { return cmp.Compare(a.ID, b.ID) })
	return best
}

// goalStats are the goals that aren't a hold, and their stat.
var goalStats = map[string]string{
	"mining": minedHour, "tank": "ehp", "damage": "dps", "speed": "speed_m_s", "align time": "align_seconds", "capacitor": "cap_stable_percent",
}

// goal is what modules are ranked by.
type goal struct {
	name string
	stat string
}

// goalOf reads a goal. stats are those of the fit as it is, for the holds the
// ship has.
func goalOf(name string, stats map[string]float64) (goal, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if stat, ok := goalStats[strings.ReplaceAll(name, "_", " ")]; ok {
		return goal{name, stat}, nil
	}
	var holds []string
	known := name == "mining_hold_m3"
	for k := range stats {
		if strings.HasSuffix(k, "_m3") {
			holds = append(holds, k)
		}
	}
	slices.Sort(holds)
	if slices.Contains(holds, name) {
		return goal{name, name}, nil
	}
	for _, stat := range holdStats {
		known = known || stat == name
	}
	if known {
		return goal{}, userErrorf("this ship has no %s; it has %s", name, strings.Join(holds, ", "))
	}
	return goal{}, userErrorf("goal must be one of: %s, or a hold of the ship: %s", strings.Join(slices.Sorted(maps.Keys(goalStats)), ", "), strings.Join(holds, ", "))
}

// value is higher the better.
func (g goal) value(stats map[string]float64) float64 {
	stat, v := g.shown(stats)
	switch stat {
	case "align_seconds":
		return -v
	case "cap_stable_percent":
		return v + 1e9 // before any time it could last
	}
	return v
}

// shown is the number for the user and which stat it is.
func (g goal) shown(stats map[string]float64) (stat string, v float64) {
	if g.stat == "cap_stable_percent" {
		if _, stable := stats[g.stat]; !stable {
			return "cap_lasts_seconds", stats["cap_lasts_seconds"]
		}
	}
	return g.stat, stats[g.stat]
}
