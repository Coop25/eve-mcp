package mcpserver

import (
	"context"
	"time"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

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

// findTime is how long one call tries modules, so that others get a turn.
const findTime = 10 * time.Second

// tryAll tries n things one by one. It stops between two of them when the time
// is up: a calculation that is cut off costs the engine its loaded data.
func tryAll(ctx context.Context, limit time.Duration, n int, try func(ctx context.Context, i int) error) error {
	began := time.Now()
	for i := range n {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 0 && time.Since(began) > limit {
			return userErrorf("trying %d modules takes too long right now; ask for a narrower kind, or try again later", n)
		}
		if err := try(ctx, i); err != nil {
			return err
		}
	}
	return nil
}
