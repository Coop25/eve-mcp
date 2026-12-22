package market

import (
	"context"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

// CostIndex is what a job in a solar system costs, as a share of the job's
// estimated value.
type CostIndex struct{ Manufacturing, Reaction float64 }

// hourly keeps one of EVE's lists for as long as EVE's cache does.
type hourly[V any] struct {
	mu    sync.Mutex // held during the request, so that only one asks
	value V
	until time.Time
}

// get asks when the value is too old. On failure the older one is returned if
// there is one.
func (h *hourly[V]) get(now time.Time, ask func() (V, error)) (V, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if now.Before(h.until) {
		return h.value, nil
	}
	v, err := ask()
	if err != nil {
		if h.until.IsZero() {
			return v, err
		}
		return h.value, nil
	}
	h.value, h.until = v, now.Add(averageAge)
	return v, nil
}

// Adjusted is every item's adjusted price, from which EVE computes what jobs
// cost. It is no price anybody trades at. Don't change the map.
func (c *Client) Adjusted(ctx context.Context) (map[int32]float64, error) {
	return c.adjusted.get(c.now(), func() (map[int32]float64, error) {
		var list []struct {
			TypeID   int32   `json:"type_id"`
			Adjusted float64 `json:"adjusted_price"`
		}
		if _, err := c.esi.Do(ctx, esi.Request{Path: "/markets/prices", Out: &list}); err != nil {
			return nil, err
		}
		m := make(map[int32]float64, len(list))
		for _, p := range list {
			m[p.TypeID] = p.Adjusted
		}
		return m, nil
	})
}

// CostIndices are those of every solar system with industry. Don't change the
// map.
func (c *Client) CostIndices(ctx context.Context) (map[int64]CostIndex, error) {
	return c.indices.get(c.now(), func() (map[int64]CostIndex, error) {
		var list []struct {
			SystemID int64 `json:"solar_system_id"`
			Indices  []struct {
				Activity string  `json:"activity"`
				Index    float64 `json:"cost_index"`
			} `json:"cost_indices"`
		}
		if _, err := c.esi.Do(ctx, esi.Request{Path: "/industry/systems", Out: &list}); err != nil {
			return nil, err
		}
		m := make(map[int64]CostIndex, len(list))
		for _, s := range list {
			var x CostIndex
			for _, i := range s.Indices {
				switch i.Activity {
				case "manufacturing":
					x.Manufacturing = i.Index
				case "reaction":
					x.Reaction = i.Index
				}
			}
			m[s.SystemID] = x
		}
		return m, nil
	})
}
