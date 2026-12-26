package market

import (
	"context"
	"sync"
	"time"
)

// CostIndex is what a job in a solar system costs, as a share of the job's
// estimated value.
type CostIndex struct {
	Manufacturing, Reaction, Material, Time, Copying, Invention float64
}

// hourly keeps one of EVE's lists, which are new every hour, for as long as EVE
// says.
type hourly[V any] struct {
	mu    sync.Mutex // held during the request, so that only one asks
	value V
	known bool
	until time.Time
}

// get asks when the value is too old. On failure the older one is returned if
// there is one.
func (h *hourly[V]) get(now time.Time, ask func() (V, time.Time, error)) (V, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.known && now.Before(h.until) {
		return h.value, nil
	}
	v, until, err := ask()
	if err != nil {
		if !h.known {
			return v, err
		}
		return h.value, nil
	}
	h.value, h.until, h.known = v, until, true
	return v, nil
}

// Adjusted is every item's adjusted price, from which EVE computes what jobs
// cost. It is no price anybody trades at. Don't change the map.
func (c *Client) Adjusted(ctx context.Context) (map[int32]float64, error) {
	p, err := c.estimates(ctx)
	return p.adjusted, err
}

// CostIndices are those of every solar system with industry. Don't change the
// map.
func (c *Client) CostIndices(ctx context.Context) (map[int64]CostIndex, error) {
	return c.indices.get(c.now(), func() (map[int64]CostIndex, time.Time, error) {
		list, meta, err := fetch[[]struct {
			SystemID int64 `json:"solar_system_id"`
			Indices  []struct {
				Activity string  `json:"activity"`
				Index    float64 `json:"cost_index"`
			} `json:"cost_indices"`
		}](ctx, c, "/industry/systems")
		if err != nil {
			return nil, time.Time{}, err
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
				case "researching_material_efficiency":
					x.Material = i.Index
				case "researching_time_efficiency":
					x.Time = i.Index
				case "copying":
					x.Copying = i.Index
				case "invention":
					x.Invention = i.Index
				}
			}
			m[s.SystemID] = x
		}
		return m, meta.Expires, nil
	})
}

// Facility is a station with industry, as EVE lists it.
type Facility struct {
	System int64
	Tax    *float64 // as a share; EVE leaves it out mostly
}

// Facilities are the NPC stations with industry, by ID. EVE does not list
// player structures. Don't change the map.
func (c *Client) Facilities(ctx context.Context) (map[int64]Facility, error) {
	return c.facilities.get(c.now(), func() (map[int64]Facility, time.Time, error) {
		list, meta, err := fetch[[]struct {
			ID     int64    `json:"facility_id"`
			System int64    `json:"solar_system_id"`
			Tax    *float64 `json:"tax"`
		}](ctx, c, "/industry/facilities")
		if err != nil {
			return nil, time.Time{}, err
		}
		m := make(map[int64]Facility, len(list))
		for _, f := range list {
			m[f.ID] = Facility{f.System, f.Tax}
		}
		return m, meta.Expires, nil
	})
}
