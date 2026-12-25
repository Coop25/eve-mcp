package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	maxModules = 10
	maxNeeding = 3 // modules shown that lack only skills
	maxDrones  = 5
)

const findModulesText = "Find the best modules, rigs or drones for a ship or fit: tries every one of a kind in it with a character's own skills and ranks them by " +
	"mining, tank, damage, speed, align time, capacitor or a cargo hold. Always use this to choose modules, and to make a fit from nothing: " +
	"start with only the ship, as [Retriever, draft], and fill one kind of slot at a time. Never pick modules from memory. Check the finished fit with check_fit."

type findModulesIn struct {
	Fit        string  `json:"fit" jsonschema:"a fit in EFT format, the name of a saved one, or only [Retriever, draft] for an empty ship"`
	Kind       string  `json:"kind" jsonschema:"what to try, by group or name, such as: mining upgrade, shield hardener, hobgoblin"`
	Goal       string  `json:"goal" jsonschema:"rank by: mining, tank, damage, speed, align time, capacitor, or a hold as check_fit names it, such as cargo_m3 or mining_hold_m3"`
	Replace    string  `json:"replace,omitempty" jsonschema:"a module or drone in the fit to try the others in place of; else a free slot is used"`
	Charge     string  `json:"charge,omitempty" jsonschema:"ammunition or crystal to try them with; else weapons get the Tech I ammunition of the most damage"`
	Resource   string  `json:"resource,omitempty" jsonschema:"ore, ice or gas, for a kind with miners of more than one"`
	Character  string  `json:"character,omitempty" jsonschema:"whose skills and implants; may be left out when only one is signed in"`
	AllSkillsV bool    `json:"all_skills_5,omitempty" jsonschema:"for a pilot with every skill at 5, instead of a character"`
	MaxPrice   float64 `json:"max_price,omitempty" jsonschema:"leave out what costs more ISK than this, for one"`
}

type findModulesOut struct {
	Modules     []moduleOut          `json:"modules" jsonschema:"the best first"`
	NeedSkills  []moduleOut          `json:"better_with_more_skills,omitempty" jsonschema:"better ones the character can't use yet"`
	Groups      []string             `json:"groups,omitempty" jsonschema:"set when the kind is unknown or too broad: ask again with one of these as kind"`
	LeftOut     map[string]int       `json:"left_out,omitempty" jsonschema:"how many modules of the kind are not in the list, by reason"`
	Before      map[string]float64   `json:"stats_before,omitempty" jsonschema:"of the fit as it was given"`
	Slots       map[string]slotCount `json:"slots_before,omitempty"`
	Character   string               `json:"character"`
	Assumptions []string             `json:"assumptions" jsonschema:"what the numbers take for granted or leave out"`
	Notes       charNotes            `json:"notes,omitempty"`
	DataBuild   int32                `json:"ship_data_build"`
	DataAsOf    string               `json:"data_as_of"`
}

type moduleOut struct {
	Name          string             `json:"name"`
	Slot          string             `json:"slot"`
	Tier          string             `json:"tier,omitempty"`
	Quantity      int64              `json:"quantity,omitempty" jsonschema:"how many drones the ship can have in space"`
	Charge        string             `json:"charge,omitempty" jsonschema:"loaded for the numbers"`
	Result        float64            `json:"result" jsonschema:"the number ranked by, with this module"`
	ResultIs      string             `json:"result_is" jsonschema:"which stat that is"`
	Change        map[string]float64 `json:"change" jsonschema:"every stat that changes, from the fit as it was given unless notes say otherwise"`
	Capacitor     string             `json:"capacitor_now,omitempty" jsonschema:"set when the capacitor was stable and now runs out, or the other way round"`
	CPULeft       float64            `json:"cpu_left"`
	PowergridLeft float64            `json:"powergrid_left"`
	MissingSkills []planSkill        `json:"missing_skills,omitempty"`
	Price         float64            `json:"price,omitempty" jsonschema:"ISK for one; left out when unknown"`
	PriceFrom     string             `json:"price_from,omitempty" jsonschema:"Jita sell, or EVE average when nobody sells it there"`

	typeID int32
	value  float64
}

// Reasons in left_out.
const (
	outTraining = "more_training"
	outRules    = "does_not_fit"
	outSlot     = "no_free_slot"
	outResource = "other_resource"
	outNoGain   = "no_gain"
	outPrice    = "too_expensive"
	outNotShown = "not_shown"
)

// Stats of the drone bay, to know how many go in.
const (
	bayRoom = "droneCapacity"
	bayUsed = "droneCapacityLoad"
)

func byTypeName(all []dogma.Type, name string, charge bool) (dogma.Type, bool) {
	i := slices.IndexFunc(all, func(t dogma.Type) bool {
		return typed(t.Name) == typed(name) && (t.Category == dogma.CategoryCharge) == charge
	})
	if i < 0 {
		return dogma.Type{}, false
	}
	return all[i], true
}

// minedBy are the kinds of resources these mine.
func minedBy(types []dogma.Type) (what []string) {
	for _, t := range types {
		if w := minesWhat(t); w != "" && !slices.Contains(what, w) {
			what = append(what, w)
		}
	}
	slices.Sort(what)
	return what
}

func (d *deps) findModules(ctx context.Context, in findModulesIn) (findModulesOut, error) {
	out := findModulesOut{Modules: []moduleOut{}, LeftOut: map[string]int{}, DataAsOf: never, Assumptions: slices.Clone(fitAssumptions)}
	if d.fits == nil {
		return out, noShipData
	}
	for _, v := range []struct{ name, value string }{{"fit", in.Fit}, {"kind", in.Kind}, {"goal", in.Goal}} {
		if strings.TrimSpace(v.value) == "" {
			return out, userErrorf("%s is empty", v.name)
		}
	}
	in.Resource = strings.ToLower(strings.TrimSpace(in.Resource))
	if !slices.Contains([]string{"", "ore", "ice", "gas"}, in.Resource) {
		return out, userError("resource must be ore, ice or gas")
	}
	if in.MaxPrice < 0 {
		return out, userError("max_price can't be negative")
	}
	text, err := d.fitText(ctx, in.Fit)
	if err != nil {
		return out, err
	}
	who := ""
	if !in.AllSkillsV {
		c, err := d.resolveOne(ctx, in.Character)
		if err != nil {
			return out, err
		}
		who = c.Name
	}
	pilots, asOf, notes, err := d.fitPilots(ctx, who, in.AllSkillsV)
	if err != nil {
		return out, err
	}
	if len(pilots) == 0 {
		return out, userError(strings.Join(notes, "; "))
	}
	pilot := pilots[0]
	out.Character, out.DataAsOf, out.Notes = pilot.name, asOf, notes

	catalog, err := d.fits.Catalog(ctx)
	if errors.Is(err, dogma.ErrNoData) {
		return out, noShipData
	} else if err != nil {
		return out, err
	}
	out.DataBuild = d.fits.Build()
	var replace, charge dogma.Type
	var ok bool
	if in.Replace != "" {
		if replace, ok = byTypeName(catalog, in.Replace, false); !ok {
			return out, userErrorf("replace: there is no module or drone %q", security.Sanitize(in.Replace))
		}
	}
	if in.Charge != "" {
		if charge, ok = byTypeName(catalog, in.Charge, true); !ok {
			return out, userErrorf("charge: there is no ammunition or crystal %q", security.Sanitize(in.Charge))
		}
	}
	types, groups := modulesOf(catalog, in.Kind)
	if len(types) == 0 {
		for _, g := range groups {
			out.Groups = append(out.Groups, security.Sanitize(g))
		}
		out.Notes.add("nothing was tried: the kind is unknown or has more than %d modules; ask again with one of groups, or part of a module's name", maxKind)
		return out, nil
	}
	mines := minedBy(types)
	if len(mines) > 1 && in.Resource == "" {
		return out, userErrorf("this kind has miners for %s, which can't be compared; set resource to one of them", strings.Join(mines, ", "))
	}

	// before is the fit as it is, empty has the slot free that is to be filled.
	request := dogma.Request{Fit: text, Skills: pilot.skills, Implants: pilot.implants, ShipStats: slices.Concat(askShip, []string{bayRoom, bayUsed}), ItemStats: askItem}
	before, mining, err := d.calculated(ctx, request)
	if err != nil {
		return out, err
	}
	out.Before, out.Slots = statsOf(before, mining), slotsOf(before)
	g, err := goalOf(in.Goal, out.Before)
	if err != nil {
		return out, err
	}
	empty, emptyStats := before, out.Before
	if replace.ID != 0 {
		if !slices.ContainsFunc(before.Items, func(i dogma.Item) bool { return i.TypeID == replace.ID && i.Slot != "cargo" }) {
			return out, userErrorf("replace: %s is not in the fit", security.Sanitize(replace.Name))
		}
		without := request
		without.Try = &dogma.Try{Replace: replace.ID}
		var emptyMining dogma.Result
		if empty, emptyMining, err = d.calculated(ctx, without); err != nil {
			return out, err
		}
		emptyStats = statsOf(empty, emptyMining)
	}

	if g.stat == minedHour {
		var fitted []dogma.Type
		for _, i := range empty.Items {
			if at := slices.IndexFunc(catalog, func(t dogma.Type) bool { return t.ID == i.TypeID }); at >= 0 && i.Slot != "cargo" {
				fitted = append(fitted, catalog[at])
			}
		}
		add := in.Resource
		if add == "" && len(mines) == 1 {
			add = mines[0]
		}
		if has := minedBy(fitted); add != "" && len(mines) > 0 && len(has) > 0 && !slices.Equal(has, []string{add}) {
			return out, userErrorf("the fit already mines %s, which can't be added up with %s; take those miners out first", strings.Join(has, ", "), add)
		}
	}

	trial := &trial{d: d, request: request, catalog: catalog, before: before, empty: empty, replace: replace, given: charge, best: map[string]dogma.Type{}}
	from := out.Before // what the changes are measured from
	if replace.ID != 0 && replace.Category != dogma.CategoryDrone {
		r, err := trial.run(ctx, replace)
		if err != nil {
			return out, err
		}
		if r.load.ID != trial.old.ID || r.short {
			from = r.stats
			with := security.Sanitize(replace.Name)
			if r.load.ID != 0 {
				with += " with " + security.Sanitize(r.load.Name)
			}
			if r.short {
				with += " not triggered"
			}
			out.Notes.add("changes are measured from %s, to compare like with like, not from the fit as it was given", with)
		}
	}

	types = placeable(types, in.Resource, replace, empty, out.LeftOut)
	if len(types) == 0 && out.LeftOut[outSlot] > 0 {
		if replace.ID != 0 {
			return out, userErrorf("nothing of this kind goes where %s is", security.Sanitize(replace.Name))
		}
		if empty.Ship.Stats[bayRoom] == 0 {
			return out, userError("the ship has no free slot for this kind, and no drone bay; to try them in place of a module, name it in replace")
		}
		return out, userError("the ship has no free slot or room in the drone bay for this kind; to try them in place of something, name it in replace")
	}

	averages, err := d.market.Averages(ctx)
	if err != nil {
		if in.MaxPrice > 0 {
			return out, userError("there are no prices right now, so max_price can't be kept; try again later or leave it out")
		}
		out.Notes.add("there are no average prices right now")
	}
	unpriced := false
	if in.MaxPrice > 0 {
		types = slices.DeleteFunc(types, func(t dogma.Type) bool {
			if averages[t.ID] > in.MaxPrice {
				out.LeftOut[outPrice]++
				return true
			}
			return false
		})
	}

	var usable, needing []moduleOut
	missing := map[int32]dogma.Result{}
	var untested, short []string // tried without the charge they need, or without a short effect
	crystals := false
	err = tryAll(ctx, findTime, len(types), func(ctx context.Context, n int) error {
		t := types[n]
		tried, err := trial.run(ctx, t)
		if err != nil {
			return err
		}
		after, mining, load, stats := tried.result, tried.mining, tried.load, tried.stats
		rules, skills := worse(before, after)
		if rules {
			out.LeftOut[outRules]++
			return nil
		}
		if skills {
			out.LeftOut[outTraining]++
		}
		if len(t.Charges) > 0 && load.ID == 0 {
			if t.Mines {
				crystals = true
			} else {
				untested = append(untested, security.Sanitize(t.Name))
			}
		}
		if tried.short {
			short = append(short, security.Sanitize(t.Name))
		}
		if g.value(stats) <= g.value(emptyStats) {
			if !skills {
				out.LeftOut[outNoGain]++
			}
			return nil
		}
		m := moduleOut{Name: security.Sanitize(t.Name), Slot: t.Slot, Tier: security.Sanitize(t.Tier), Charge: security.Sanitize(load.Name), Change: change(from, stats), Capacitor: capacitorNow(from, stats),
			CPULeft: round2(stats["cpu_total"] - stats["cpu_used"]), PowergridLeft: round2(stats["powergrid_total"] - stats["powergrid_used"]), typeID: t.ID, value: g.value(stats), Price: averages[t.ID]}
		m.ResultIs, m.Result = g.shown(stats)
		if t.Category == dogma.CategoryDrone {
			m.Quantity = max(inSpace(after, t.ID), inSpace(mining, t.ID))
		}
		if skills {
			missing[t.ID] = after
			needing = append(needing, m)
		} else {
			usable = append(usable, m)
		}
		return nil
	})
	if err != nil {
		return out, err
	}

	best := func(a, b moduleOut) int {
		byPrice := cmp.Compare(a.Price, b.Price)
		if a.Price == 0 || b.Price == 0 { // unknown ones last
			byPrice = -byPrice
		}
		return cmp.Or(cmp.Compare(b.value, a.value), byPrice, cmp.Compare(a.Name, b.Name))
	}
	slices.SortFunc(usable, best)
	slices.SortFunc(needing, best)
	if len(usable) > 0 {
		needing = slices.DeleteFunc(needing, func(m moduleOut) bool { return m.value <= usable[0].value })
	}
	needing = needing[:min(len(needing), maxNeeding)]
	if more := len(usable) - maxModules; more > 0 {
		out.LeftOut[outNotShown], usable = more, usable[:maxModules]
	}
	out.Modules = append(out.Modules, usable...)
	for i := range needing {
		if needing[i].MissingSkills, err = d.lacking(ctx, needing[i].typeID, missing[needing[i].typeID]); err != nil {
			return out, err
		}
	}
	d.price(ctx, out.Modules, needing)
	if in.MaxPrice > 0 { // Jita can ask more than the average that was gone by
		all := len(out.Modules) + len(needing)
		over := func(m moduleOut) bool { return m.Price > in.MaxPrice }
		out.Modules, needing = slices.DeleteFunc(out.Modules, over), slices.DeleteFunc(needing, over)
		if n := all - len(out.Modules) - len(needing); n > 0 {
			out.LeftOut[outPrice] += n
		}
	}
	out.NeedSkills = needing
	for _, m := range slices.Concat(out.Modules, needing) {
		unpriced = unpriced || m.Price == 0
	}
	if unpriced && averages != nil {
		out.Notes.add("modules without a price have none that is known; many of those are only sold by contract")
	}

	switch {
	case len(out.Modules) > 0:
	case g.stat == minedHour && emptyStats[minedHour] == 0 && len(mines) == 0:
		out.Notes.add("nothing in the fit mines yet, so nothing can improve it: choose the miners first")
	case g.stat == "dps" && emptyStats["dps"] == 0 && !damages(catalog, types):
		out.Notes.add("nothing in the fit does damage yet, so nothing can improve it: choose the weapons or drones first")
	default:
		out.Notes.add("nothing of this kind that fits and can be used improves %s on this ship; left_out has the reasons", g.stat)
	}
	names, err := typeNames(ctx, d.ref, before.Items, func(i dogma.Item) int32 { return i.TypeID })
	if err != nil {
		return out, err
	}
	if bare := unloaded(before, names); len(bare) > 0 {
		out.Notes.add("in the fit without a charge, so without their damage or with too little yield: %s", strings.Join(bare, ", "))
	}
	if out.Before[minedHour] > 0 || g.stat == minedHour {
		out.Assumptions = append(out.Assumptions, miningAssumption)
	}
	if mixedBay(before) {
		out.Assumptions = append(out.Assumptions, mixedAssumption)
	}
	if crystals {
		out.Assumptions = append(out.Assumptions, "miners that take a crystal are tried without a crystal; name one in charge to count it")
	}
	if len(short) > 0 {
		out.Assumptions = append(out.Assumptions, "counted without what they do when triggered, since that lasts far shorter than the wait after it: "+strings.Join(short, ", "))
	}
	if len(untested) > 0 {
		out.Assumptions = append(out.Assumptions, "tried empty: "+strings.Join(untested, ", ")+"; name a charge to count it")
	}
	out.Assumptions = append(out.Assumptions, "this is the best next module; two that are only good together can be missed")
	return out, nil
}

// price puts Jita's prices in place of the averages, as far as there are any.
func (d *deps) price(ctx context.Context, lists ...[]moduleOut) {
	var ids []int32
	for _, l := range lists {
		for _, m := range l {
			ids = append(ids, m.typeID)
		}
	}
	if len(ids) == 0 {
		return
	}
	jita, _ := d.market.Jita(ctx, ids) // without them the averages stay
	for _, l := range lists {
		for i := range l {
			m := &l[i]
			if q := jita[m.typeID]; q.Sell > 0 {
				m.Price, m.PriceFrom = q.Sell, "Jita sell"
			} else if m.Price > 0 {
				m.PriceFrom = "EVE average"
			}
			m.Price = isk(m.Price)
		}
	}
}

// placeable are the types there is a place for in empty. It counts the others.
func placeable(types []dogma.Type, resource string, replace dogma.Type, empty dogma.Result, leftOut map[string]int) (out []dogma.Type) {
	slots := slotsOf(empty)
	for _, t := range types {
		mines := minesWhat(t)
		switch {
		case resource != "" && mines != "" && mines != resource:
			leftOut[outResource]++
		case replace.ID != 0 && t.Slot != replace.Slot,
			t.Category == dogma.CategoryDrone && room(empty, t) == 0,
			t.Category != dogma.CategoryDrone && slots[t.Slot].free() == 0:
			leftOut[outSlot]++
		default:
			out = append(out, t)
		}
	}
	return out
}

// room is how many of a drone still go into the bay, up to maxDrones. How many
// of them the ship can have in space, the engine tells.
func room(r dogma.Result, drone dogma.Type) int64 {
	free := r.Ship.Stats[bayRoom] - r.Ship.Stats[bayUsed]
	if drone.Volume <= 0 || free <= 0 {
		return 0
	}
	return min(maxDrones, int64(math.Floor(free/drone.Volume+1e-9)))
}

func inSpace(r dogma.Result, id int32) (n int64) {
	for _, i := range r.Items {
		if i.TypeID == id && i.Active {
			n += i.Quantity
		}
	}
	return n
}

// lacking are the skills the pilot lacks for one item of the fit.
func (d *deps) lacking(ctx context.Context, id int32, r dogma.Result) ([]planSkill, error) {
	r.Violations = slices.DeleteFunc(slices.Clone(r.Violations), func(v dogma.Violation) bool {
		i := v.Target.Index
		return v.Target.Type == "ship" || i < 0 || i >= len(r.Items) || r.Items[i].TypeID != id
	})
	name, err := typeNames(ctx, d.ref, r.Violations, func(v dogma.Violation) int32 { return v.Rule.TypeID })
	if err != nil {
		return nil, err
	}
	_, missing := problems(r, name)
	return missing, nil
}

// damages is whether any of these can do damage by itself.
func damages(catalog, types []dogma.Type) bool {
	return slices.ContainsFunc(types, func(t dogma.Type) bool {
		return t.Category == dogma.CategoryDrone || len(ammoFor(catalog, t)) > 0
	})
}

// capacitorNow says that the capacitor became stable or stopped being so,
// which no difference of numbers can.
func capacitorNow(before, after map[string]float64) string {
	_, was := before["cap_stable_percent"]
	at, is := after["cap_stable_percent"]
	switch lasts, runsOut := after["cap_lasts_seconds"]; {
	case was && runsOut:
		return "lasts " + plain(lasts) + " s"
	case !was && is:
		return "stable at " + plain(at) + "%"
	}
	return ""
}
