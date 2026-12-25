package mcpserver

import "github.com/Coop25/eve-mcp/internal/dogma"

// worse is whether after breaks a rule that before didn't, or one by more, and
// whether it lacks a skill that before didn't.
func worse(before, after dogma.Result) (rules, skills bool) {
	type rule struct {
		kind, resource, slot, limit string
		typeID, item                int32
	}
	type amount struct {
		times int
		over  float64
	}
	count := func(r dogma.Result) map[rule]amount {
		out := map[rule]amount{}
		for _, v := range r.Violations {
			if v.Rule.Type == "not_a_skill" { // about the list of skills sent, not the fit
				continue
			}
			k := rule{kind: v.Rule.Type, resource: v.Rule.Resource, slot: v.Rule.Slot, limit: v.Rule.Limit, typeID: v.Rule.TypeID}
			if i := v.Target.Index; v.Target.Type != "ship" && i >= 0 && i < len(r.Items) {
				k.item = r.Items[i].TypeID
			}
			a := out[k]
			a.times++
			a.over += v.Rule.Used - v.Rule.Available - v.Rule.Allowed + float64(v.Rule.Required)
			out[k] = a
		}
		return out
	}
	old := count(before)
	for k, a := range count(after) {
		if b := old[k]; a.times > b.times || a.over > b.over+1e-6 {
			if k.kind == "skill" {
				skills = true
			} else {
				rules = true
			}
		}
	}
	return rules, skills
}
