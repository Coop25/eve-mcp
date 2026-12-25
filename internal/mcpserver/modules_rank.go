package mcpserver

import (
	"context"
	"fmt"
	"slices"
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

// trial tries modules in a fit, one at a time.
type trial struct {
	d             *deps
	request       dogma.Request
	catalog       []dogma.Type
	before, empty dogma.Result
	replace       dogma.Type            // what they take the place of, if anything
	given         dogma.Type            // the charge asked for, if any
	old           dogma.Type            // the charge in what is replaced; set by charge
	best          map[string]dogma.Type // the best of equally strong charges, by their IDs
}

type tried struct {
	result, mining dogma.Result
	stats          map[string]float64
	load           dogma.Type
	short          bool // its effect lasts so short that it isn't counted
}

func (x *trial) with(ctx context.Context, t, load dogma.Type, idle bool) (r tried, err error) {
	ask := x.request
	ask.Try = &dogma.Try{TypeID: t.ID, Charge: load.ID, Replace: x.replace.ID, Idle: idle}
	if t.Category == dogma.CategoryDrone {
		ask.Try.Quantity = room(x.empty, t)
	}
	r.load, r.short = load, idle
	if r.result, r.mining, err = x.d.calculated(ctx, ask); err == nil {
		r.stats = statsOf(r.result, r.mining)
	}
	return r, err
}

// run tries a module with the charge that suits it.
func (x *trial) run(ctx context.Context, t dogma.Type) (tried, error) {
	load, err := x.charge(ctx, t)
	if err != nil {
		return tried{}, err
	}
	r, err := x.with(ctx, t, load, false)
	if err == nil && slices.ContainsFunc(r.result.Items, func(i dogma.Item) bool { return i.TypeID == t.ID && shortLived(i) }) {
		return x.with(ctx, t, load, true)
	}
	return r, err
}

// charge is the one asked for, else the one in what is replaced, else the
// Tech I ammunition that does the most damage on this ship.
func (x *trial) charge(ctx context.Context, t dogma.Type) (dogma.Type, error) {
	if x.old.ID == 0 && x.replace.ID != 0 {
		for _, i := range x.before.Items {
			if i.TypeID == x.replace.ID && i.Slot != "cargo" {
				if at := slices.IndexFunc(x.catalog, func(c dogma.Type) bool { return i.Charge != 0 && c.ID == i.Charge }); at >= 0 {
					x.old = x.catalog[at]
				}
				break
			}
		}
	}
	switch {
	case len(t.Charges) == 0:
		return dogma.Type{}, nil
	case x.given.ID != 0:
		return x.given, nil
	case x.old.ID != 0 && takes(t, x.old):
		return x.old, nil
	}
	equal := ammoFor(x.catalog, t)
	if len(equal) == 0 {
		return dogma.Type{}, nil
	}
	if len(equal) == 1 {
		return equal[0], nil
	}
	var key string
	for _, c := range equal {
		key += fmt.Sprint(c.ID, " ")
	}
	if c, ok := x.best[key]; ok {
		return c, nil
	}
	best, most := equal[0], 0.0
	for _, c := range equal {
		r, err := x.with(ctx, t, c, false)
		if err != nil {
			return dogma.Type{}, err
		}
		if dps := r.stats["dps"]; dps > most+0.005 {
			best, most = c, dps
		}
	}
	if most > 0 { // else it doesn't run on this ship, and another one may
		x.best[key] = best
	}
	return best, nil
}
