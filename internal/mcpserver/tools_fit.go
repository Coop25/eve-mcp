package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
)

const (
	maxFitBytes  = 8000
	maxFitPilots = 10
	allSkills    = "all skills at 5"
	noShipData   = userError("ship data not loaded yet; try again in a few minutes")
)

// Fits calculates ship fits: *dogma.Engine.
type Fits interface {
	Check(ctx context.Context, r dogma.Request) (dogma.Result, error)
	Catalog(ctx context.Context) ([]dogma.Type, error)
	Build() int32 // of the ship data
}

const checkFitText = "Calculate what a ship fit really does with my characters' own skills and implants: whether it fits, missing skills, mining per hour, " +
	"tank (EHP), damage, speed, align time, capacitor, how much it carries (cargo and special holds such as for ore, gas or planetary goods), CPU and powergrid. Give a pasted EFT fit or the name of a saved one, and a second one to compare. " +
	"Always use this for questions about how a ship or fit performs, whether a fit is good, or which module, ship or character does better, " +
	"and before recommending or saving a fit. Never answer those from memory or estimate the numbers. To choose modules, use find_modules."

type checkFitIn struct {
	Fit         string `json:"fit" jsonschema:"a whole fit in EFT format, or the name of a fit saved in the game"`
	CompareWith string `json:"compare_with,omitempty" jsonschema:"a second fit, given the same way, to compare with the first"`
	Characters  string `json:"characters,omitempty" jsonschema:"whose skills and implants: a character name, an account label, or all (the default)"`
	AllSkillsV  bool   `json:"all_skills_5,omitempty" jsonschema:"calculate for a pilot with every skill at 5 and only the implants in the fit, instead of my characters"`
}

type checkFitOut struct {
	Fits        []fitOut  `json:"fits" jsonschema:"the fit, and the one to compare it with"`
	Assumptions []string  `json:"assumptions" jsonschema:"what the numbers take for granted or leave out"`
	Notes       charNotes `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataBuild   int32     `json:"ship_data_build" jsonschema:"EVE's build the ship data is from"`
	DataAsOf    string    `json:"data_as_of" jsonschema:"age of the oldest skills or implants used"`
}

type fitOut struct {
	Name     string     `json:"name"`
	Ship     string     `json:"ship"`
	Mode     string     `json:"mode,omitempty" jsonschema:"the tactical mode the numbers are for; the other modes differ"`
	NoCharge []string   `json:"without_charge,omitempty" jsonschema:"modules that could be loaded and are not, so their damage or yield is missing or too low; saved fits never have charges loaded"`
	Pilots   []pilotOut `json:"pilots"`
}

type pilotOut struct {
	Character     string               `json:"character"`
	Works         bool                 `json:"works" jsonschema:"no problems and no missing skills"`
	Problems      []string             `json:"problems"`
	MissingSkills []planSkill          `json:"missing_skills"`
	Implants      []string             `json:"implants_counted,omitempty" jsonschema:"implants and boosters, the pilot's own and those in the fit"`
	NotRunning    []string             `json:"not_running,omitempty" jsonschema:"modules and drones that are off or stay in the bay, so the numbers leave out what they do"`
	Stats         map[string]float64   `json:"stats" jsonschema:"the unit is in the name; ehp is effective hitpoints, dps damage per second. cargo_m3 is the regular cargo only, the special holds are apart. What does not apply is left out"`
	Slots         map[string]slotCount `json:"slots" jsonschema:"slots and hardpoints used and in total; a weapon takes a high slot and a hardpoint"`
	Change        map[string]float64   `json:"change_from_first,omitempty" jsonschema:"stats of this fit minus those of the first, where they differ"`
}

// fitStats are the engine's names of what is passed on as it is.
var fitStats = map[string]string{
	"ehp": "ehp", "shieldEhp": "ehp_shield", "armorEhp": "ehp_armor", "hullEhp": "ehp_hull",
	"damagePerSecondWithoutReload": "dps", "damagePerSecondWithReload": "dps_with_reload", "damageAlpha": "volley",
	"maxVelocity": "speed_m_s", "alignTime": "align_seconds", "capacity": "cargo_m3", "generalMiningHoldCapacity": "mining_hold_m3",
	"cpuLoad": "cpu_used", "cpuOutput": "cpu_total", "powerLoad": "powergrid_used", "powerOutput": "powergrid_total",
	"upgradeLoad": "calibration_used", "upgradeCapacity": "calibration_total",
}

// holdStats are the holds only some ships have, each for one kind of cargo.
var holdStats = map[string]string{
	"fleetHangarCapacity": "fleet_hangar_m3", "shipMaintenanceBayCapacity": "ship_maintenance_bay_m3",
	"specialAmmoHoldCapacity": "ammo_hold_m3", "specialAsteroidHoldCapacity": "asteroid_hold_m3", "specialBoosterHoldCapacity": "booster_hold_m3",
	"specialColonyResourcesHoldCapacity": "colony_resources_hold_m3", "specialCommandCenterHoldCapacity": "command_center_hold_m3",
	"specialCorpseHoldCapacity": "corpse_hold_m3", "specialExpeditionHoldCapacity": "expedition_hold_m3", "specialFuelBayCapacity": "fuel_bay_m3",
	"specialGasHoldCapacity": "gas_hold_m3", "specialIceHoldCapacity": "ice_hold_m3", "specialIndustrialShipHoldCapacity": "industrial_ship_hold_m3",
	"specialLargeShipHoldCapacity": "large_ship_hold_m3", "specialMaterialBayCapacity": "material_bay_m3", "specialMediumShipHoldCapacity": "medium_ship_hold_m3",
	"specialMineralHoldCapacity": "mineral_hold_m3", "specialMobileDepotHoldCapacity": "mobile_depot_hold_m3",
	"specialPlanetaryCommoditiesHoldCapacity": "planetary_hold_m3", "specialQuafeHoldCapacity": "quafe_hold_m3", "specialSalvageHoldCapacity": "salvage_hold_m3",
	"specialShipHoldCapacity": "ship_hold_m3", "specialSmallShipHoldCapacity": "small_ship_hold_m3", "specialSubsystemHoldCapacity": "subsystem_hold_m3",
}

const (
	capLasts  = "capacitorDepletesIn" // seconds, below 0 when it is stable
	capStable = "capacitorStablePercentage"
	mined     = "miningAmount" // m³ a cycle, with the crystal loaded
	cycle     = "duration"     // ms
	minedHour = "mining_m3_per_hour"
	pause     = "moduleReactivationDelay" // ms, before it can run again
)

var (
	askShip = slices.Concat(slices.Sorted(maps.Keys(fitStats)), slices.Sorted(maps.Keys(holdStats)), []string{capLasts, capStable}, askSlots)
	askItem = []string{mined, cycle, pause}
)

// statsOf takes the mining from its own result, with the mining drones out.
func statsOf(r, mining dogma.Result) map[string]float64 {
	out := map[string]float64{}
	for from, to := range fitStats {
		if v, ok := r.Ship.Stats[from]; ok {
			out[to] = v
		}
	}
	for from, to := range holdStats {
		if v := r.Ship.Stats[from]; v > 0 {
			out[to] = v
		}
	}
	if lasts, ok := r.Ship.Stats[capLasts]; ok && lasts >= 0 {
		out["cap_lasts_seconds"] = lasts
	} else if at, known := r.Ship.Stats[capStable]; ok && known {
		out["cap_stable_percent"] = at
	}
	var hour float64
	for _, i := range mining.Items {
		if i.Active && i.Stats[mined] > 0 && i.Stats[cycle] > 0 {
			hour += i.Stats[mined] / i.Stats[cycle] * 3_600_000 * float64(i.Quantity)
		}
	}
	if hour > 0 {
		out[minedHour] = hour
		if hold := out["mining_hold_m3"]; hold > 0 {
			out["minutes_to_fill"] = hold / hour * 60
		}
	}
	for k, v := range out {
		out[k] = round2(v)
	}
	return out
}

// bothOnly are stats that say nothing when compared with not having them.
var bothOnly = []string{"cap_lasts_seconds", "cap_stable_percent", "minutes_to_fill"}

// change is b minus a; what one of them lacks counts as 0.
func change(a, b map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for _, m := range []map[string]float64{a, b} {
		for k := range m {
			_, inA := a[k]
			_, inB := b[k]
			if slices.Contains(bothOnly, k) && !(inA && inB) {
				continue
			}
			if v := round2(b[k] - a[k]); v != 0 {
				out[k] = v
			}
		}
	}
	return out
}

var offline = regexp.MustCompile(`(?i)\s*/offline$`)

// tidyFit makes text that people paste readable for the engine, which is
// strict about spaces and case.
func tidyFit(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i, l := range lines {
		lines[i] = offline.ReplaceAllString(strings.TrimSpace(l), " /offline")
	}
	return strings.Join(lines, "\n") + "\n"
}

// fitText is the EFT text an argument means: itself, or that of a saved fit.
func (d *deps) fitText(ctx context.Context, arg string) (string, error) {
	if len(arg) > maxFitBytes {
		return "", userErrorf("that fit is too long; at most %d bytes", maxFitBytes)
	}
	if _, ok := skilltrain.ParseEFT(arg); ok {
		text := tidyFit(arg)
		if all, err := d.fits.Catalog(ctx); err == nil && strings.Contains(text, "'") {
			for _, t := range all { // the few names that EVE writes with a curly one
				if strings.Contains(t.Name, "’") {
					text = strings.ReplaceAll(text, strings.ReplaceAll(t.Name, "’", "'"), t.Name)
				}
			}
		}
		return text, nil
	}
	name := strings.TrimSpace(arg)
	found, err := d.getFittings(ctx, fittingsIn{Name: name})
	if err != nil {
		return "", err
	}
	switch len(found.Fittings) {
	case 0:
		return "", userErrorf("%q is neither a fit in EFT format nor the name of a saved one; get_fittings lists those", security.Sanitize(name))
	case 1:
		return tidyFit(found.Fittings[0].EFT), nil
	}
	return "", userErrorf("more than one saved fit has the name %q; get them with get_fittings and give the one you mean in EFT format", security.Sanitize(name))
}

// fitPilot is who flies a fit.
type fitPilot struct {
	name     string
	skills   map[int32]int
	implants []int32
}

// fitPilots are the characters who means, or one with all skills at 5. asOf is
// the age of the oldest skills or implants.
func (d *deps) fitPilots(ctx context.Context, who string, allSkillsV bool) (pilots []fitPilot, asOf string, notes charNotes, err error) {
	if allSkillsV {
		known, err := d.ref.RefSkills(ctx)
		if err != nil {
			return nil, never, nil, err
		}
		if len(known) == 0 {
			return nil, never, nil, userError("reference data not loaded yet; try again in a few minutes")
		}
		p := fitPilot{name: allSkills, skills: map[int32]int{}}
		for id := range known {
			p.skills[id] = 5
		}
		return []fitPilot{p}, rfc3339(d.now()), nil, nil
	}
	chars, err := d.resolve(ctx, who)
	if err != nil {
		return nil, never, nil, err
	}
	if len(chars) == 0 {
		return nil, never, nil, userError("no characters are signed in yet; set all_skills_5 to calculate without one")
	}
	if len(chars) > maxFitPilots {
		return nil, never, nil, userErrorf("at most %d characters at once; name one, or an account label", maxFitPilots)
	}
	d.charFresh(ctx, chars, "skills", "implants")
	if asOf, err = d.charAsOf(ctx, chars, "skills", "implants"); err != nil {
		return nil, never, nil, err
	}
	for _, c := range chars {
		if _, err := d.synced(ctx, c, "skills"); err != nil {
			if err := notes.take(err); err != nil {
				return nil, never, nil, err
			}
			continue
		}
		set, err := d.st.Skills(ctx, c.ID)
		if err != nil {
			return nil, never, nil, err
		}
		p := fitPilot{name: security.Sanitize(c.Name), skills: map[int32]int{}}
		for _, r := range set.Rows {
			if r.ActiveLevel > 0 { // what an Alpha clone can use of it
				p.skills[r.SkillID] = r.ActiveLevel
			}
		}
		if p.implants, err = charDoc[[]int32](ctx, d, c, "implants"); err != nil {
			if err := notes.take(err); err != nil {
				return nil, never, nil, err
			}
			notes.add("%s is calculated without implants", p.name)
		}
		pilots = append(pilots, p)
	}
	return pilots, asOf, notes, nil
}

// fitAssumptions are what every calculation takes for granted.
var fitAssumptions = []string{
	"all modules that can be active are running, and nobody boosts or attacks the ship",
	"EHP is against equal damage of all four types",
	"weapons whose damage grows while they fire are at their highest, except in volley",
	"security status 0, in high security space",
}

const (
	miningAssumption = "mining leaves out critical hits, waste, gaps between cycles and the flight of drones; a mining crystal counts as if it matches the ore"
	mixedAssumption  = "mining is with the mining drones in space, damage with the most damaging drones; not both at once"
)

// calculated is a fit's result, and the one its mining is taken from: with the
// mining drones in space, when others go first. Errors are for the caller.
func (d *deps) calculated(ctx context.Context, ask dogma.Request) (r, mining dogma.Result, err error) {
	r, err = d.fits.Check(ctx, ask)
	mining = r
	if err == nil && mixedBay(r) {
		ask.MiningDrones = true
		mining, err = d.fits.Check(ctx, ask)
	}
	var unreadable dogma.FitError
	switch {
	case errors.Is(err, dogma.ErrNoData):
		err = noShipData
	case errors.As(err, &unreadable):
		err = userErrorf("the fit can't be read: %s", security.Sanitize(unreadable.Error()))
	}
	return r, mining, err
}

// shortLived is whether an item runs for less time than it then has to wait.
func shortLived(i dogma.Item) bool {
	return i.Active && i.Stats[cycle] > 0 && i.Stats[pause] > i.Stats[cycle]
}

func mixedBay(r dogma.Result) bool {
	return slices.ContainsFunc(r.Items, func(i dogma.Item) bool { return i.Idle && minesInBay(i) })
}

func (d *deps) checkFit(ctx context.Context, in checkFitIn) (checkFitOut, error) {
	out := checkFitOut{Fits: []fitOut{}, DataAsOf: never, Assumptions: slices.Clone(fitAssumptions)}
	if d.fits == nil {
		return out, noShipData
	}
	if strings.TrimSpace(in.Fit) == "" {
		return out, userError("fit is empty; give a fit in EFT format or the name of a saved one")
	}
	var texts []string
	for _, arg := range []string{in.Fit, in.CompareWith} {
		if strings.TrimSpace(arg) == "" {
			continue
		}
		text, err := d.fitText(ctx, arg)
		if err != nil {
			return out, err
		}
		texts = append(texts, text)
	}
	pilots, asOf, notes, err := d.fitPilots(ctx, in.Characters, in.AllSkillsV)
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	mines, mixed := false, false
	var short []dogma.Item
	for n, text := range texts {
		parsed, _ := skilltrain.ParseEFT(text)
		fit := fitOut{Name: security.Sanitize(parsed.Name), Ship: security.Sanitize(parsed.Ship), Pilots: []pilotOut{}}
		for i, p := range pilots {
			r, mining, err := d.calculated(ctx, dogma.Request{Fit: text, Skills: p.skills, Implants: p.implants, ShipStats: askShip, ItemStats: askItem})
			if err != nil {
				return out, err
			}
			mixed = mixed || mixedBay(r)
			short = append(short, slices.DeleteFunc(slices.Clone(r.Items), func(i dogma.Item) bool { return !shortLived(i) })...)
			ids := []int32{r.Ship.TypeID, r.Mode}
			for _, item := range r.Items {
				ids = append(ids, item.TypeID)
			}
			for _, v := range r.Violations {
				ids = append(ids, v.Rule.TypeID)
			}
			typeName, err := typeNames(ctx, d.ref, ids, func(id int32) int32 { return id })
			if err != nil {
				return out, err
			}
			o := pilotOut{Character: p.name, Stats: statsOf(r, mining), Slots: slotsOf(r), NotRunning: notRunning(r, mining, typeName)}
			o.Problems, o.MissingSkills = problems(r, typeName)
			o.Works = len(o.Problems)+len(o.MissingSkills) == 0
			for _, item := range r.Items {
				if item.Slot == "implant" || item.Slot == "booster" {
					o.Implants = append(o.Implants, typeName(item.TypeID))
				}
			}
			if n > 0 {
				o.Change = change(out.Fits[0].Pilots[i].Stats, o.Stats)
			}
			if i == 0 {
				fit.Ship, fit.NoCharge = typeName(r.Ship.TypeID), unloaded(r, typeName)
				if r.Mode != 0 {
					fit.Mode = typeName(r.Mode)
				}
			}
			mines = mines || o.Stats[minedHour] > 0
			fit.Pilots = append(fit.Pilots, o)
		}
		out.Fits = append(out.Fits, fit)
	}
	if mines {
		out.Assumptions = append(out.Assumptions, miningAssumption)
	}
	if mixed {
		out.Assumptions = append(out.Assumptions, mixedAssumption)
	}
	name, err := typeNames(ctx, d.ref, short, func(i dogma.Item) int32 { return i.TypeID })
	if err != nil {
		return out, err
	}
	for _, i := range short {
		s := fmt.Sprintf("%s counts as running, but only works for %s s and then not for %s s", name(i.TypeID), plain(i.Stats[cycle]/1000), plain(i.Stats[pause]/1000))
		if !slices.Contains(out.Assumptions, s) {
			out.Assumptions = append(out.Assumptions, s)
		}
	}
	out.DataBuild = d.fits.Build()
	return out, nil
}

func minesInBay(i dogma.Item) bool { return i.Slot == "drone_bay" && i.Stats[mined] > 0 }

// notRunning are the items no number counts: mining drones go by the result
// with those in space, all else by the other one.
func notRunning(r, mining dogma.Result, typeName func(int32) string) (says []string) {
	count := map[int32]int64{}
	var order []int32
	add := func(i dogma.Item) {
		if count[i.TypeID] == 0 {
			order = append(order, i.TypeID)
		}
		count[i.TypeID] += i.Quantity
	}
	for _, i := range r.Items {
		if i.Idle && !minesInBay(i) {
			add(i)
		}
	}
	for _, i := range mining.Items {
		if i.Idle && minesInBay(i) {
			add(i)
		}
	}
	for _, id := range order {
		says = append(says, fmt.Sprintf("%d x %s", count[id], typeName(id)))
	}
	return says
}

// unloaded are the modules that take a charge and have none, each once.
func unloaded(r dogma.Result, typeName func(int32) string) (names []string) {
	for _, i := range r.Items {
		if n := typeName(i.TypeID); i.TakesCharge && i.Charge == 0 && slices.Contains([]string{"high", "medium", "low"}, i.Slot) && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}
