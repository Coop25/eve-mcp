// Package market reads EVE's public market prices. It keeps them in memory
// only, for everybody: which items somebody asked about is not kept.
package market

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esi"
)

const (
	theForge   = 10000002
	jita44     = 60003760 // the station of nearly all trade there
	plexRegion = 19000001 // not a place: PLEX has one market for all of EVE
	// PLEX is its item ID.
	PLEX       = 44992
	askAtOnce  = 8
	quoteLife  = 10 * time.Minute
	averageAge = time.Hour
	// MaxTypes is the most Jita looks up in one call; more are left out.
	MaxTypes  = 100
	maxCached = 20000
)

// Quote is the best price in Jita 4-4 on each side, 0 when nobody offers. For
// PLEX it is that of its one market.
type Quote struct {
	Buy, Sell             float64
	BuyVolume, SellVolume int64 // on offer in the station, at any price
}

type cachedQuote struct {
	Quote
	until time.Time
}

// Client is safe for concurrent use.
type Client struct {
	esi *esi.Client
	now func() time.Time

	avgMu    sync.Mutex // held during the request, so that only one asks
	averages map[int32]float64
	avgUntil time.Time

	adjusted hourly[map[int32]float64]
	indices  hourly[map[int64]CostIndex]

	mu     sync.Mutex
	quotes map[int32]cachedQuote
}

// New builds a Client.
func New(c *esi.Client, now func() time.Time) *Client {
	return &Client{esi: c, now: now, quotes: map[int32]cachedQuote{}}
}

// Averages is EVE's own estimate of every item's price, as the game shows it
// for assets. Don't change the map. On failure an older one is returned if
// there is one.
func (c *Client) Averages(ctx context.Context) (map[int32]float64, error) {
	c.avgMu.Lock()
	defer c.avgMu.Unlock()
	if c.averages != nil && c.now().Before(c.avgUntil) {
		return c.averages, nil
	}
	var list []struct {
		TypeID   int32   `json:"type_id"`
		Average  float64 `json:"average_price"`
		Adjusted float64 `json:"adjusted_price"`
	}
	if _, err := c.esi.Do(ctx, esi.Request{Path: "/markets/prices", Out: &list}); err != nil {
		if c.averages != nil {
			return c.averages, nil
		}
		return nil, err
	}
	m := make(map[int32]float64, len(list))
	for _, p := range list {
		if m[p.TypeID] = p.Average; p.Average == 0 {
			m[p.TypeID] = p.Adjusted
		}
	}
	c.averages, c.avgUntil = m, c.now().Add(averageAge)
	return m, nil
}

// Jita is the best prices of up to MaxTypes items. Those that EVE did not
// answer for are missing; the error is only for when that is all of them.
func (c *Client) Jita(ctx context.Context, types []int32) (map[int32]Quote, error) {
	out := map[int32]Quote{}
	var ask []int32
	now := c.now()
	c.mu.Lock()
	for _, id := range types {
		if q, ok := c.quotes[id]; ok && now.Before(q.until) {
			out[id] = q.Quote
		} else if len(ask) < MaxTypes {
			ask = append(ask, id)
		}
	}
	c.mu.Unlock()
	var g errgroup.Group
	g.SetLimit(askAtOnce)
	for _, id := range ask {
		g.Go(func() error {
			q, err := c.quote(ctx, id)
			if err != nil {
				return err
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.quotes) >= maxCached {
				clear(c.quotes)
			}
			c.quotes[id] = cachedQuote{q, now.Add(quoteLife)}
			out[id] = q
			return nil
		})
	}
	if err := g.Wait(); err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

func (c *Client) quote(ctx context.Context, id int32) (q Quote, err error) {
	region := theForge
	if id == PLEX {
		region = plexRegion
	}
	for page := 1; ; page++ {
		var orders []struct {
			Buy      bool    `json:"is_buy_order"`
			Location int64   `json:"location_id"`
			Price    float64 `json:"price"`
			Remain   int64   `json:"volume_remain"`
		}
		meta, err := c.esi.Do(ctx, esi.Request{Method: http.MethodGet, Out: &orders,
			Path: fmt.Sprintf("/markets/%d/orders?order_type=all&type_id=%d&page=%d", region, id, page)})
		if err != nil {
			return q, err
		}
		for _, o := range orders {
			switch {
			case o.Location != jita44 && id != PLEX:
			case o.Buy:
				q.Buy, q.BuyVolume = max(q.Buy, o.Price), q.BuyVolume+o.Remain
			default:
				if q.Sell == 0 || o.Price < q.Sell {
					q.Sell = o.Price
				}
				q.SellVolume += o.Remain
			}
		}
		if page >= meta.Pages {
			return q, nil
		}
	}
}
