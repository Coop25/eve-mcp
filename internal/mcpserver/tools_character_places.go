package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// shownSecurity is a security status as the game shows it: with one decimal,
// and never 0.0 for a system that is just above.
func shownSecurity(s float64) float64 {
	if s > 0 && s < 0.05 {
		return 0.1
	}
	return math.Round(s*10) / 10
}

// livePlace is what a system, station or person is called. Security is nil for
// what has none or when it is not known.
type livePlace struct {
	name     string
	security *float64
}

// livePlaces names systems, stations and characters without keeping anything:
// deps.esi.Names would write into the user's file which places somebody was
// asked about, and so where they were.
func (d *deps) livePlaces(ctx context.Context, systems, others []int64) (func(int64) livePlace, error) {
	known := map[int64]livePlace{}
	found, err := d.ref.Systems(ctx, systems)
	if err != nil {
		return nil, err
	}
	for id, s := range found {
		sec := shownSecurity(s.Security)
		known[id] = livePlace{security.Sanitize(s.Name), &sec}
	}
	var ask []int64
	for _, id := range slices.Concat(systems, others) {
		if _, ok := known[id]; !ok && id != 0 && !slices.Contains(ask, id) {
			ask = append(ask, id)
		}
	}
	if len(ask) > 0 {
		var names []esi.Named
		ctx, cancel := context.WithTimeout(ctx, refreshBudget)
		defer cancel()
		if _, err := d.esi.Public(ctx, http.MethodPost, "/universe/names", ask, &names); err == nil {
			for _, n := range names {
				known[n.ID] = livePlace{name: security.Sanitize(n.Name)}
			}
		}
	}
	return func(id int64) livePlace {
		if p, ok := known[id]; ok || id == 0 {
			return p
		}
		return livePlace{name: fmt.Sprintf("unknown (%d)", id)}
	}, nil
}

// liveStructure names a player structure without keeping it. See livePlaces.
func (d *deps) liveStructure(ctx context.Context, charID, id int64) string {
	var s struct {
		Name string `json:"name"`
	}
	_, err := d.esi.Call(ctx, charID, syncer.Call{Scope: "esi-universe.read_structures.v1", Path: fmt.Sprintf("/universe/structures/%d", id), Out: &s})
	if name := security.Sanitize(s.Name); err == nil && name != "" {
		return name
	}
	return "a structure EVE does not name"
}

// celestial names moons or planets from the reference data. One that is not in
// there, or not yet, is told by its ID; 0 is none.
func celestial(ctx context.Context, names func(context.Context, []int64) (map[int64]string, error), kind string, ids []int64) (func(int64) string, error) {
	got, err := names(ctx, ids)
	return func(id int64) string {
		if id == 0 {
			return ""
		}
		return cmp.Or(security.Sanitize(got[id]), fmt.Sprintf("%s %d", kind, id))
	}, err
}
