package market

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// snapshotLife is longer than EVE's cache: a snapshot only serves to find
	// what is worth a closer look, and The Forge takes a minute to read.
	snapshotLife    = 30 * time.Minute
	snapshotTimeout = 4 * time.Minute
	maxSnapshots    = 4
)

// ErrLoading means that a region's market is still being read.
var ErrLoading = errors.New("market: the region's orders are still being read")

// Spot is an item's best prices in one station or structure.
type Spot struct {
	Location, System int64
	Quote
}

// Snapshot is what a whole region offered at one time. Don't change it.
type Snapshot struct {
	Spots   map[int32][]Spot
	Updated time.Time
	until   time.Time
}

type load struct {
	done chan struct{}
	s    *Snapshot
	err  error
}

// Snapshot reads all orders of a region. That goes on when ctx ends, and then
// the error is ErrLoading: ask again later.
func (c *Client) Snapshot(ctx context.Context, region int64) (*Snapshot, error) {
	c.mu.Lock()
	if s := c.snapshots[region]; s != nil && c.now().Before(s.until) {
		c.mu.Unlock()
		return s, nil
	}
	l := c.loading[region]
	if l == nil {
		l = &load{done: make(chan struct{})}
		c.loading[region] = l
		go c.load(context.WithoutCancel(ctx), region, l)
	}
	c.mu.Unlock()
	select {
	case <-l.done:
		return l.s, l.err
	case <-ctx.Done():
		return nil, ErrLoading
	}
}

func (c *Client) load(ctx context.Context, region int64, l *load) {
	ctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	defer cancel()
	l.s, l.err = c.snapshot(ctx, region)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(l.done)
	delete(c.loading, region)
	if l.err != nil {
		return
	}
	for id, s := range c.snapshots {
		if !c.now().Before(s.until) {
			delete(c.snapshots, id)
		}
	}
	for len(c.snapshots) >= maxSnapshots {
		var oldest int64
		for id, s := range c.snapshots {
			if oldest == 0 || s.until.Before(c.snapshots[oldest].until) {
				oldest = id
			}
		}
		delete(c.snapshots, oldest)
	}
	c.snapshots[region] = l.s
}

func (c *Client) snapshot(ctx context.Context, region int64) (*Snapshot, error) {
	s := &Snapshot{Spots: map[int32][]Spot{}, until: c.now().Add(snapshotLife)}
	var mu sync.Mutex
	add := func(list []esiOrder) {
		mu.Lock()
		defer mu.Unlock()
		for _, o := range list {
			spots := s.Spots[o.TypeID]
			i := 0
			for i < len(spots) && spots[i].Location != o.Location {
				i++
			}
			if i == len(spots) {
				spots = append(spots, Spot{Location: o.Location, System: o.System})
				s.Spots[o.TypeID] = spots
			}
			if p := &spots[i]; o.Buy {
				p.Buy, p.BuyVolume = max(p.Buy, o.Price), p.BuyVolume+o.Remain
			} else {
				if p.Sell == 0 || o.Price < p.Sell {
					p.Sell = o.Price
				}
				p.SellVolume += o.Remain
			}
		}
	}
	path := fmt.Sprintf("/markets/%d/orders?order_type=all&page=", region)
	list, m, err := fetch[[]esiOrder](ctx, c, path+"1")
	if err != nil {
		return nil, err
	}
	s.Updated = m.Modified
	add(list)
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(askAtOnce)
	for page := 2; page <= m.Pages; page++ {
		g.Go(func() error {
			list, _, err := fetch[[]esiOrder](ctx, c, path+fmt.Sprint(page))
			if gone(err) {
				return nil
			}
			add(list)
			return err
		})
	}
	return s, g.Wait()
}
