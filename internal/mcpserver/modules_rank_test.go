package mcpserver

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

func errorsAs(err error, target *userError) bool { return errors.As(err, target) }

func broken(t *testing.T, violations string, items ...int32) (r dogma.Result) {
	t.Helper()
	must(t, json.Unmarshal([]byte(violations), &r.Violations))
	for _, id := range items {
		r.Items = append(r.Items, dogma.Item{Part: dogma.Part{TypeID: id}})
	}
	return r
}

func TestWorse(t *testing.T) {
	const (
		cpu5   = `[{"target":{"type":"ship"},"rule":{"type":"resource","resource":"cpu","used":105,"available":100}}]`
		cpu5b  = `[{"target":{"type":"ship"},"rule":{"type":"resource","resource":"cpu","used":115,"available":110}}]`
		cpu6   = `[{"target":{"type":"ship"},"rule":{"type":"resource","resource":"cpu","used":106,"available":100}}]`
		grid   = `[{"target":{"type":"ship"},"rule":{"type":"resource","resource":"powergrid","used":1,"available":0}}]`
		skill0 = `[{"target":{"type":"item","index":0},"rule":{"type":"skill","type_id":3300,"required":3,"level":1}}]`
		skill1 = `[{"target":{"type":"item","index":1},"rule":{"type":"skill","type_id":3300,"required":3,"level":1}}]`
		noted  = `[{"target":{"type":"ship"},"rule":{"type":"not_a_skill","type_id":5}}]`
		one    = `[{"target":{"type":"item","index":0},"rule":{"type":"capital_item"}}]`
		two    = `[{"target":{"type":"item","index":0},"rule":{"type":"capital_item"}},{"target":{"type":"item","index":1},"rule":{"type":"capital_item"}}]`
	)
	for _, c := range []struct {
		name          string
		before, after dogma.Result
		rules, skills bool
	}{
		{"nothing", dogma.Result{}, dogma.Result{}, false, false},
		{"as before", broken(t, cpu5), broken(t, cpu5b), false, false},
		{"more", broken(t, cpu5), broken(t, cpu6), true, false},
		{"less", broken(t, cpu6), broken(t, cpu5), false, false},
		{"other", broken(t, cpu5), broken(t, grid), true, false},
		{"skill as before", broken(t, skill0, 10), broken(t, skill1, 11, 10), false, false},
		{"skill for a new item", broken(t, skill0, 10), broken(t, skill0, 11), false, true},
		{"new skill", dogma.Result{}, broken(t, skill0, 10), false, true},
		{"not about the fit", dogma.Result{}, broken(t, noted), false, false},
		{"another capital module", broken(t, one, 10), broken(t, two, 10, 10), true, false},
	} {
		if rules, skills := worse(c.before, c.after); rules != c.rules || skills != c.skills {
			t.Errorf("%s: rules %v, skills %v", c.name, rules, skills)
		}
	}
}
