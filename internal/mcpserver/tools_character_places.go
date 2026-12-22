package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	staticAtOnce = 8
	// staticPause is how long EVE is left alone after it did not answer.
	staticPause = 10 * time.Minute
	// maxUnknown is how many IDs in one call EVE may not know before it looks
	// as if it no longer has the route.
	maxUnknown = 3
)

// staticData keeps public facts that hardly ever change, by ID, in memory and
// for everybody. Who asked for one is not kept.
type staticData[T any] struct {
	path string

	mu      sync.Mutex
	have    map[int64]T
	unknown map[int64]time.Time // when to ask again
	paused  time.Time
}

type systemFacts struct {
	Name     string  `json:"name"`
	Security float64 `json:"security_status"`
}

type typeFacts struct {
	Dogma []struct {
		ID    int     `json:"attribute_id"`
		Value float64 `json:"value"`
	} `json:"dogma_attributes"`
}

var (
	solarSystems = &staticData[systemFacts]{path: "/universe/systems/%d"}
	itemTypes    = &staticData[typeFacts]{path: "/universe/types/%d"}
)

// get returns what is known about ids after asking EVE for the rest.
func (s *staticData[T]) get(ctx context.Context, d *deps, ids []int64) map[int64]T {
	out := map[int64]T{}
	var ask []int64
	now, unknown := d.now(), 0
	s.mu.Lock()
	if s.have == nil {
		s.have, s.unknown = map[int64]T{}, map[int64]time.Time{}
	}
	for _, id := range ids {
		if v, ok := s.have[id]; ok {
			out[id] = v
		} else if !slices.Contains(ask, id) && !now.Before(s.paused) && !now.Before(s.unknown[id]) {
			ask = append(ask, id)
		}
	}
	s.mu.Unlock()
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	g, gctx := errgroup.WithContext(ctx) // the first failure stops the rest: each one counts against this server
	g.SetLimit(staticAtOnce)
	for _, id := range ask {
		g.Go(func() error {
			if gctx.Err() != nil {
				return gctx.Err()
			}
			var v T
			_, err := d.esi.Public(gctx, http.MethodGet, fmt.Sprintf(s.path, id), nil, &v)
			s.mu.Lock()
			defer s.mu.Unlock()
			var se *esi.StatusError
			if errors.As(err, &se) && se.Status == http.StatusNotFound && unknown < maxUnknown {
				unknown++
				s.unknown[id] = now.Add(staticPause)
				return nil
			}
			if err != nil {
				return err
			}
			s.have[id], out[id] = v, v
			return nil
		})
	}
	if err := g.Wait(); err != nil && caller.Err() == nil {
		s.mu.Lock()
		s.paused = now.Add(staticPause)
		s.mu.Unlock()
	}
	return out
}

// shownSecurity is a security status as the game shows it: with one decimal,
// and never 0.0 for a system that is just above.
func shownSecurity(s float64) float64 {
	if s > 0 && s < 0.05 {
		return 0.1
	}
	return math.Round(s*10) / 10
}

// livePlace is what a system, station or person is called. Security is nil for
// what has none or when EVE did not say.
type livePlace struct {
	name     string
	security *float64
}

// livePlaces names systems, stations and characters without keeping anything:
// deps.esi.Names would write into the user's file which places somebody was
// asked about, and so where they were.
func (d *deps) livePlaces(ctx context.Context, systems, others []int64) func(int64) livePlace {
	known := map[int64]livePlace{}
	for id, s := range solarSystems.get(ctx, d, systems) {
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
	}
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
