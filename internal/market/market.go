// Package market reads EVE's public markets. It keeps them in memory only, for
// everybody: which items somebody asked about is not kept.
package market

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

const (
	theForge   = 10000002
	jita44     = 60003760 // the station of nearly all trade there
	plexRegion = 19000001 // not a place: PLEX has one market for all of EVE
	// PLEX is its item ID.
	PLEX      = 44992
	askAtOnce = 16
	// MaxTypes is the most Jita looks up in one call; more are left out.
	MaxTypes = 100
)

// Quote is the best price in one place on each side, 0 when nobody offers.
type Quote struct {
	Buy, Sell             float64
	BuyVolume, SellVolume int64 // on offer there, at any price
}

// Client is safe for concurrent use.
type Client struct {
	esi *esi.Client
	now func() time.Time
	// pause is how long to wait before asking again after a failure; each time
	// four times as long.
	pause time.Duration

	prices     hourly[prices]
	indices    hourly[map[int64]CostIndex]
	facilities hourly[map[int64]Facility]

	books     cache[Book]
	histories cache[History]

	mu        sync.Mutex
	snapshots map[int64]*Snapshot
	loading   map[int64]*load
}

// New builds a Client.
func New(c *esi.Client, now func() time.Time) *Client {
	return &Client{esi: c, now: now, pause: 250 * time.Millisecond, snapshots: map[int64]*Snapshot{}, loading: map[int64]*load{},
		books: cache[Book]{most: maxOrders}, histories: cache[History]{most: maxDays}}
}

const attempts = 3

// fetch gets something public. It tries again when EVE's server failed or the
// connection did, but not when EVE refused or is limiting requests.
func fetch[T any](ctx context.Context, c *Client, path string) (v T, m esi.Meta, err error) {
	wait := c.pause
	for try := 1; ; try++ {
		var got T
		if m, err = c.esi.Do(ctx, esi.Request{Path: path, Out: &got}); err == nil {
			return got, m, nil
		}
		var se *esi.StatusError
		var paused *esi.PausedError
		if try == attempts || ctx.Err() != nil || errors.As(err, &paused) || errors.As(err, &se) && se.Status < 500 {
			return v, m, err
		}
		select {
		case <-ctx.Done():
			return v, m, err
		case <-time.After(wait):
		}
		wait *= 4
	}
}

// key is one item in one region.
type key struct {
	region int64
	id     int32
}

// cache keeps values until EVE says that they are too old, and forgets all when
// they have become too many.
type cache[V interface{ size() int }] struct {
	most int

	mu   sync.Mutex
	m    map[key]cached[V]
	used int
}

type cached[V any] struct {
	v     V
	until time.Time
}

func (c *cache[V]) get(k key, now time.Time) (v V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	return e.v, ok && now.Before(e.until)
}

func (c *cache[V]) put(k key, v V, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.m[k]; ok {
		c.used -= old.v.size()
	}
	if c.m == nil || c.used+v.size() > c.most {
		c.m, c.used = map[key]cached[V]{}, 0
	}
	c.m[k] = cached[V]{v, until}
	c.used += v.size()
}

// prices are EVE's own estimates.
type prices struct{ average, adjusted map[int32]float64 }

func (c *Client) estimates(ctx context.Context) (prices, error) {
	return c.prices.get(c.now(), func() (p prices, until time.Time, err error) {
		list, m, err := fetch[[]struct {
			TypeID   int32   `json:"type_id"`
			Average  float64 `json:"average_price"`
			Adjusted float64 `json:"adjusted_price"`
		}](ctx, c, "/markets/prices")
		if err != nil {
			return p, until, err
		}
		p = prices{make(map[int32]float64, len(list)), make(map[int32]float64, len(list))}
		for _, l := range list {
			p.adjusted[l.TypeID] = l.Adjusted
			if p.average[l.TypeID] = l.Average; l.Average == 0 {
				p.average[l.TypeID] = l.Adjusted
			}
		}
		return p, m.Expires, nil
	})
}

// Averages is EVE's own estimate of every item's price, as the game shows it
// for assets. Don't change the map. On failure an older one is returned if
// there is one.
func (c *Client) Averages(ctx context.Context) (map[int32]float64, error) {
	p, err := c.estimates(ctx)
	return p.average, err
}

// Jita is the best prices of up to MaxTypes items in Jita 4-4, and for PLEX
// those of its one market. Those that EVE did not answer for are missing; the
// error is only for when that is all of them.
func (c *Client) Jita(ctx context.Context, types []int32) (map[int32]Quote, error) {
	books, err := c.orders(ctx, theForge, types, MaxTypes)
	out := make(map[int32]Quote, len(books))
	for id, b := range books {
		if id != PLEX {
			b = b.Where(func(o Order) bool { return o.Location == jita44 })
		}
		out[id] = b.Quote()
	}
	return out, err
}
