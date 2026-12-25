package mcpserver

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

// resourceWords are what a fit can have too little of, with its unit.
var resourceWords = map[string]string{
	"cpu": "CPU", "powergrid": "powergrid", "calibration": "calibration", "drone_bay": "m³ of drone bay",
	"drone_bandwidth": "Mbit/s of drone bandwidth", "launched_drones": "drones in space at once",
	"fighter_bay": "m³ of fighter bay", "fighter_tubes": "fighter tubes", "light_fighter_tubes": "light fighter tubes",
	"support_fighter_tubes": "support fighter tubes", "heavy_fighter_tubes": "heavy fighter tubes",
	"cargo_bay": "m³ of cargo", "charge_capacity": "m³ for charges",
}

// ruleWords are about one item, or the charge in it.
var ruleWords = map[string]string{
	"not_a_module": "%s is not a module", "not_a_drone": "%s is not a drone", "not_a_fighter": "%s is not a fighter",
	"not_an_implant": "%s is not an implant or booster", "slot_taken": "%s is in a slot that is taken",
	"wrong_slot_index": "%s is in the wrong implant or booster slot", "subsystem_taken": "%s is a second subsystem for the same part of the ship",
	"no_pilot": "%s does nothing here, since nobody flies this", "rig_size": "%s is a rig of the wrong size for this ship",
	"ship_restricted": "%s can't be fitted to this ship", "capital_item": "%s only fits capital ships",
	"structure_item": "%s only fits structures", "ship_item": "%s only fits ships", "not_a_hull": "%s is nothing that can be fitted",
	"not_a_mode": "%s has a mode that is none", "charge_group": "%s takes other charges than the one in it",
	"charge_size": "the charge in %s has the wrong size",
}

func words(s string) string { return strings.ReplaceAll(s, "_", " ") }

func round2(v float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
	return r + 0 // no negative zero
}

func plain(v float64) string { return strconv.FormatFloat(round2(v), 'f', -1, 64) }

func slotWords(slot string, n float64) string {
	w := words(slot) + " slot"
	if slot == "turret" || slot == "launcher" {
		w = slot + " hardpoint"
	}
	if n != 1 {
		w += "s"
	}
	return w
}

// problems puts the rules a fit breaks into sentences, each once, and the
// skills its pilot lacks into a list.
func problems(r dogma.Result, typeName func(int32) string) (says []string, missing []planSkill) {
	says, missing = []string{}, []planSkill{}
	need := map[int32]planSkill{}
	for _, i := range r.Items {
		if i.NoRolls {
			s := typeName(i.TypeID) + " counts as nothing here, since the fit lacks its rolled values; the numbers are wrong without them"
			if !slices.Contains(says, s) {
				says = append(says, s)
			}
		}
	}
	for _, v := range r.Violations {
		u, what := v.Rule, typeName(r.Ship.TypeID)
		if i := v.Target.Index; v.Target.Type != "ship" && i >= 0 && i < len(r.Items) {
			what = typeName(r.Items[i].TypeID)
		}
		var s string
		switch u.Type {
		case "skill":
			if u.Required > need[u.TypeID].Need {
				need[u.TypeID] = planSkill{Skill: typeName(u.TypeID), Have: u.Level, Need: u.Required}
			}
			continue
		case "not_a_skill": // about the list of skills sent, not the fit
			continue
		case "resource":
			s = fmt.Sprintf("needs %s %s, has %s", plain(u.Used), cmp.Or(resourceWords[u.Resource], words(u.Resource)), plain(u.Available))
		case "slots":
			s = fmt.Sprintf("has %s modules for %s %s", plain(u.Used), plain(u.Available), slotWords(u.Slot, u.Available))
		case "wrong_slot":
			slot, _ := u.Expected.(string)
			s = fmt.Sprintf("%s belongs in a %s", what, slotWords(slot, 1))
		case "max_group", "max_type":
			of := "module of the kind of"
			if u.Type == "max_type" {
				of = "of"
				what = typeName(u.TypeID)
			} else if u.Allowed != 1 {
				of = "modules of the kind of"
			}
			s = fmt.Sprintf("only %s %s %s may be %s, this has %s", plain(u.Allowed), of, what, cmp.Or(u.Limit, "fitted"), plain(u.Used))
		default:
			if f := ruleWords[u.Type]; f != "" {
				s = fmt.Sprintf(f, what)
			} else {
				s = fmt.Sprintf("%s breaks the rule %s", what, words(u.Type))
			}
		}
		if !slices.Contains(says, s) {
			says = append(says, s)
		}
	}
	for _, m := range need {
		missing = append(missing, m)
	}
	slices.SortFunc(missing, func(a, b planSkill) int { return cmp.Compare(a.Skill, b.Skill) })
	return says, missing
}
