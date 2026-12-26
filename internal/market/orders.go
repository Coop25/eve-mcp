package market

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esi"
)

const maxOrders = 300_000 // kept in memory, about 60 bytes each

// How far from its place a buy order buys, beside a number of jumps.
const (
	RangeStation = -1
	RangeSystem  = 0
	RangeRegion  = 1000
)

// Order is somebody's offer on the market.
type Order struct {
	Buy      bool
	Location int64 // a station or a player structure
	System   int64
	Price    float64
	Remain   int64
	Min      int64 // the fewest that are traded at once
	Range    int   // of a buy order
}

// Book is an item's orders: sell orders from the cheapest, then buy orders from
// the highest. Don't change it.
type Book struct {
	Orders []Order
	// Updated is when EVE made the list, Expires when it makes the next.
	Updated, Expires time.Time
}

func (b Book) size() int { return len(b.Orders) + 1 }

// Where is the part of a book for which ok is true.
func (b Book) Where(ok func(Order) bool) Book {
	var some []Order
	for _, o := range b.Orders {
		if ok(o) {
			some = append(some, o)
		}
	}
	b.Orders = some
	return b
}

// Side is the buy or the sell orders, the best first.
func (b Book) Side(buy bool) []Order {
	i := slices.IndexFunc(b.Orders, func(o Order) bool { return o.Buy })
	switch {
	case i < 0 && buy:
		return nil
	case i < 0:
		return b.Orders
	case buy:
		return b.Orders[i:]
	}
	return b.Orders[:i]
}

// Quote sums the book up.
func (b Book) Quote() (q Quote) {
	for _, o := range b.Orders {
		if o.Buy {
			q.Buy, q.BuyVolume = max(q.Buy, o.Price), q.BuyVolume+o.Remain
		} else {
			if q.Sell == 0 || o.Price < q.Sell {
				q.Sell = o.Price
			}
			q.SellVolume += o.Remain
		}
	}
	return q
}

// Fill is what trading with several orders at once comes to.
type Fill struct {
	Quantity int64 // less than asked for when there is not enough
	Total    float64
	Worst    float64 // price of the last one used
	Orders   int
}

// Take trades n with the orders, the best first: it buys from sell orders, or
// sells to buy orders.
func (b Book) Take(n int64, sellToBuyers bool) (f Fill) {
	for _, o := range b.Side(sellToBuyers) {
		left := n - f.Quantity
		if left <= 0 {
			break
		}
		if o.Min > left && o.Min <= o.Remain {
			continue
		}
		q := min(left, o.Remain)
		f.Quantity, f.Total, f.Worst, f.Orders = f.Quantity+q, f.Total+float64(q)*o.Price, o.Price, f.Orders+1
	}
	return f
}

type esiOrder struct {
	ID       int64   `json:"order_id"`
	TypeID   int32   `json:"type_id"`
	Buy      bool    `json:"is_buy_order"`
	Location int64   `json:"location_id"`
	System   int64   `json:"system_id"`
	Price    float64 `json:"price"`
	Remain   int64   `json:"volume_remain"`
	Min      int64   `json:"min_volume"`
	Range    string  `json:"range"`
}

func (o esiOrder) reach() int {
	switch o.Range {
	case "station":
		return RangeStation
	case "region":
		return RangeRegion
	}
	n, _ := strconv.Atoi(o.Range) // "solarsystem" is 0
	return n
}

// Orders are the orders for items in a whole region, with those in player
// structures that everybody may trade in. PLEX is looked up in its one market,
// whatever the region. Items that EVE did not answer for are missing; the error
// is only for when that is all of them.
func (c *Client) Orders(ctx context.Context, region int64, types []int32) (map[int32]Book, error) {
	return c.orders(ctx, region, types, len(types))
}

func (c *Client) orders(ctx context.Context, region int64, types []int32, most int) (map[int32]Book, error) {
	return each(ctx, c, &c.books, region, types, most, c.book)
}

// each gets a value for every type, from the cache or else from EVE, asking for
// at most so many.
func each[V interface{ size() int }](ctx context.Context, c *Client, kept *cache[V], region int64, types []int32, most int,
	ask func(context.Context, key) (V, time.Time, error)) (map[int32]V, error) {
	out := map[int32]V{}
	var mu sync.Mutex
	var g errgroup.Group
	g.SetLimit(askAtOnce)
	asked := map[int32]bool{}
	for _, id := range types {
		k := key{region, id}
		if id == PLEX {
			k.region = plexRegion
		}
		if v, ok := kept.get(k, c.now()); ok {
			mu.Lock()
			out[id] = v
			mu.Unlock()
			continue
		}
		if asked[id] || len(asked) >= most {
			continue
		}
		asked[id] = true
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			v, until, err := ask(ctx, k)
			if err != nil {
				return err
			}
			kept.put(k, v, until)
			mu.Lock()
			defer mu.Unlock()
			out[id] = v
			return nil
		})
	}
	if err := g.Wait(); err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

func (c *Client) book(ctx context.Context, k key) (b Book, until time.Time, err error) {
	seen := map[int64]bool{} // an order can move to the next page meanwhile
	for page := 1; ; page++ {
		list, m, err := fetch[[]esiOrder](ctx, c, fmt.Sprintf("/markets/%d/orders?order_type=all&type_id=%d&page=%d", k.region, k.id, page))
		if page > 1 && gone(err) { // there are fewer pages by now
			break
		}
		if err != nil {
			return b, until, err
		}
		if page == 1 {
			b.Updated, b.Expires = m.Modified, m.Expires
		}
		for _, o := range list {
			if o.ID != 0 && seen[o.ID] {
				continue
			}
			seen[o.ID] = true
			b.Orders = append(b.Orders, Order{Buy: o.Buy, Location: o.Location, System: o.System, Price: o.Price, Remain: o.Remain, Min: o.Min, Range: o.reach()})
		}
		if page >= m.Pages {
			break
		}
	}
	b.Orders = slices.Clip(b.Orders)
	slices.SortStableFunc(b.Orders, func(x, y Order) int {
		switch {
		case x.Buy != y.Buy && y.Buy:
			return -1
		case x.Buy != y.Buy:
			return 1
		case x.Buy:
			return cmp.Compare(y.Price, x.Price)
		}
		return cmp.Compare(x.Price, y.Price)
	})
	return b, b.Expires, nil
}

func gone(err error) bool {
	var se *esi.StatusError
	return errors.As(err, &se) && se.Status == http.StatusNotFound
}
