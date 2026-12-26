package market

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

// eve is a server that answers by path and query; "" is a 502 and "404" that.
func eve(t *testing.T, answer func(r *http.Request, w http.ResponseWriter) string) (*Client, *atomic.Int32, *time.Time) {
	t.Helper()
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch s := answer(r, w); s {
		case "":
			w.WriteHeader(502)
		case "404":
			w.WriteHeader(404)
		default:
			_, _ = w.Write([]byte(s))
		}
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	api := esi.NewClient(srv.URL, "ua", nil)
	api.Now = func() time.Time { return now }
	c := New(api, api.Now)
	c.pause = time.Millisecond
	return c, &asked, &now
}

func TestOrders(t *testing.T) {
	made := time.Date(2026, 12, 26, 14, 58, 0, 0, time.UTC)
	c, asked, now := eve(t, func(r *http.Request, w http.ResponseWriter) string {
		w.Header().Set("Last-Modified", made.Format(http.TimeFormat))
		w.Header().Set("Expires", made.Add(5*time.Minute).Format(http.TimeFormat))
		w.Header().Set("X-Pages", "3")
		if r.URL.Path != "/markets/10000032/orders" || r.URL.Query().Get("type_id") != "34" {
			t.Errorf("asked for %s", r.URL)
		}
		switch r.URL.Query().Get("page") {
		case "1":
			return `[{"order_id":1,"is_buy_order":true,"location_id":7,"system_id":70,"price":3,"volume_remain":10,"min_volume":8,"range":"region"},
				{"order_id":2,"location_id":7,"system_id":70,"price":6,"volume_remain":5,"min_volume":1,"range":"region"}]`
		case "2": // order 2 came along to the next page
			return `[{"order_id":2,"location_id":7,"system_id":70,"price":6,"volume_remain":5,"min_volume":1,"range":"region"},
				{"order_id":3,"location_id":8,"system_id":80,"price":5,"volume_remain":2,"min_volume":1,"range":"region"},
				{"order_id":4,"is_buy_order":true,"location_id":8,"system_id":80,"price":4,"volume_remain":1,"min_volume":1,"range":"solarsystem"},
				{"order_id":5,"is_buy_order":true,"location_id":8,"system_id":80,"price":2,"volume_remain":9,"min_volume":1,"range":"5"},
				{"order_id":6,"is_buy_order":true,"location_id":8,"system_id":80,"price":1,"volume_remain":9,"min_volume":1,"range":"station"}]`
		}
		return "404" // there were three pages a moment ago
	})
	got, err := c.Orders(context.Background(), 10000032, []int32{34, 34})
	b := got[34]
	if err != nil || !b.Updated.Equal(made) || !b.Expires.Equal(made.Add(5*time.Minute)) || len(b.Orders) != 6 || asked.Load() != 3 {
		t.Fatalf("%+v %v after %d", b, err, asked.Load())
	}
	var ranges []int
	for _, o := range b.Side(true) {
		ranges = append(ranges, o.Range)
	}
	if s := b.Side(false); len(s) != 2 || s[0].Price != 5 || !slices.Equal(ranges, []int{RangeSystem, RangeRegion, 5, RangeStation}) {
		t.Errorf("sell %v, ranges %v", s, ranges)
	}
	if f := b.Take(4, false); f != (Fill{Quantity: 4, Total: 2*5 + 2*6, Worst: 6, Orders: 2}) {
		t.Errorf("buying 4: %+v", f)
	}
	if f := b.Take(100, false); f.Quantity != 7 {
		t.Errorf("buying more than there is: %+v", f)
	}
	// The order at 3 takes no fewer than 8.
	if f := b.Take(3, true); f != (Fill{Quantity: 3, Total: 4 + 2*2, Worst: 2, Orders: 2}) {
		t.Errorf("selling 3: %+v", f)
	}
	here := b.Where(func(o Order) bool { return o.Location == 7 })
	if q := here.Quote(); q != (Quote{Buy: 3, Sell: 6, BuyVolume: 10, SellVolume: 5}) || len(b.Orders) != 6 {
		t.Errorf("in one station %+v", q)
	}
	if n := (Book{Orders: here.Side(false)}); n.Side(true) != nil || len(n.Side(false)) != 1 {
		t.Error("sides of a book without buy orders")
	}
	*now = made.Add(5*time.Minute - time.Second)
	_, _ = c.Orders(context.Background(), 10000032, []int32{34})
	if asked.Load() != 3 {
		t.Error("asked again before EVE's list expired")
	}
	*now = made.Add(5 * time.Minute)
	_, _ = c.Orders(context.Background(), 10000032, []int32{34})
	if asked.Load() != 6 {
		t.Error("not asked again after it expired")
	}
}

func TestFetch_TriesAgain(t *testing.T) {
	var down atomic.Int32
	c, asked, _ := eve(t, func(r *http.Request, _ http.ResponseWriter) string {
		switch {
		case r.URL.Query().Get("type_id") == "404":
			return "404"
		case down.Add(-1) >= 0:
			return ""
		}
		return `[]`
	})
	for _, tc := range []struct {
		typeID      int32
		down, asked int32
		ok          bool
	}{{1, 2, 3, true}, {2, 3, 3, false}, {404, 0, 1, false}} {
		down.Store(tc.down)
		asked.Store(0)
		if _, err := c.Orders(context.Background(), 1, []int32{tc.typeID}); (err == nil) != tc.ok || asked.Load() != tc.asked {
			t.Errorf("%+v: %v after %d", tc, err, asked.Load())
		}
	}
}

// While EVE limits requests nothing is sent.
func TestFetch_Limited(t *testing.T) {
	c, asked, _ := eve(t, func(_ *http.Request, w http.ResponseWriter) string {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		return "{}"
	})
	for range 2 {
		if _, err := c.Orders(context.Background(), 1, []int32{1}); err == nil {
			t.Error("no error")
		}
	}
	if asked.Load() != 1 {
		t.Errorf("asked %d times", asked.Load())
	}
}

func TestHistory(t *testing.T) {
	c, asked, now := eve(t, func(r *http.Request, w http.ResponseWriter) string {
		if r.URL.Path != "/markets/10000032/history" {
			t.Errorf("asked for %s", r.URL)
		}
		if r.URL.Query().Get("type_id") == "9" {
			return "404"
		}
		w.Header().Set("Expires", "Sun, 27 Dec 2026 11:05:00 GMT")
		return `[{"date":"2026-01-01","average":999,"highest":999,"lowest":1,"order_count":1,"volume":1},
			{"date":"2026-12-19","average":10,"highest":11,"lowest":9,"order_count":7,"volume":100},
			{"date":"2026-12-22","average":13,"highest":15,"lowest":12,"order_count":14,"volume":300},
			{"date":"2026-12-25","average":16,"highest":17,"lowest":14,"order_count":0,"volume":300}]`
	})
	got, err := c.History(context.Background(), 10000032, []int32{34, 9})
	if err != nil || len(got) != 2 || len(got[9].Days) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	p := got[34].Over(7, *now) // the 19th to the 25th
	if p.Trend == nil || *p.Trend != 60 {
		t.Fatalf("trend %v", p.Trend)
	}
	p.Trend = nil
	if want := (Period{Days: 7, Traded: 3, Average: (1000. + 3900 + 4800) / 700, Highest: 17, Lowest: 9, Volume: 700, PerDay: 100, OrdersPerDay: 3}); !reflect.DeepEqual(p, want) {
		t.Errorf("%+v, want %+v", p, want)
	}
	if p := got[9].Over(30, *now); p.Traded != 0 || p.Average != 0 || p.Trend != nil {
		t.Errorf("nothing traded: %+v", p)
	}
	n := asked.Load()
	*now = now.Add(20 * time.Hour)
	_, _ = c.History(context.Background(), 10000032, []int32{34})
	if asked.Load() != n {
		t.Error("asked again on the same day")
	}
	for at, want := range map[string]string{"2026-12-26T11:04:00Z": "2026-12-24", "2026-12-26T11:06:00Z": "2026-12-25"} {
		now, _ := time.Parse(time.RFC3339, at)
		if got := LastDay(now).Format(time.DateOnly); got != want {
			t.Errorf("at %s the last day is %s, want %s", at, got, want)
		}
	}
}

func TestSnapshot(t *testing.T) {
	hold := make(chan struct{})
	c, asked, now := eve(t, func(r *http.Request, w http.ResponseWriter) string {
		if r.URL.Query().Has("type_id") {
			t.Errorf("asked for %s", r.URL)
		}
		w.Header().Set("X-Pages", "2")
		if r.URL.Query().Get("page") == "1" {
			return `[{"order_id":1,"type_id":34,"location_id":7,"system_id":70,"price":6,"volume_remain":5},{"order_id":2,"type_id":34,"location_id":8,"system_id":80,"price":5,"volume_remain":2}]`
		}
		<-hold
		return `[{"order_id":3,"type_id":34,"location_id":7,"system_id":70,"price":5.5,"volume_remain":1},{"order_id":4,"type_id":34,"is_buy_order":true,"location_id":7,"system_id":70,"price":4,"volume_remain":3},
			{"order_id":5,"type_id":35,"location_id":7,"system_id":70,"price":1,"volume_remain":1}]`
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Snapshot(ctx, 10000032); !errors.Is(err, ErrLoading) {
		t.Fatalf("%v", err)
	}
	close(hold)
	for range 2 {
		s, err := c.Snapshot(context.Background(), 10000032)
		if err != nil || len(s.Spots) != 2 {
			t.Fatalf("%v %v", s, err)
		}
		i := slices.IndexFunc(s.Spots[34], func(p Spot) bool { return p.Location == 7 })
		if s.Spots[34][i] != (Spot{7, 70, Quote{Buy: 4, Sell: 5.5, BuyVolume: 3, SellVolume: 6}}) {
			t.Errorf("%+v", s.Spots[34])
		}
	}
	if asked.Load() != 2 {
		t.Errorf("asked %d times", asked.Load())
	}
	for i := range int64(maxSnapshots + 2) {
		*now = now.Add(time.Second)
		_, err := c.Snapshot(context.Background(), i+1)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(c.snapshots) != maxSnapshots || c.snapshots[10000032] != nil || len(c.loading) != 0 {
		t.Errorf("%d kept, %d loading", len(c.snapshots), len(c.loading))
	}
}

func TestSnapshot_Failed(t *testing.T) {
	c, _, _ := eve(t, func(r *http.Request, w http.ResponseWriter) string {
		w.Header().Set("X-Pages", "2")
		if r.URL.Query().Get("page") == "2" {
			return ""
		}
		return `[]`
	})
	if _, err := c.Snapshot(context.Background(), 1); err == nil || errors.Is(err, ErrLoading) || len(c.snapshots) != 0 {
		t.Errorf("half a region: %v", err)
	}
}

func TestFacilities(t *testing.T) {
	c, _, _ := eve(t, func(*http.Request, http.ResponseWriter) string {
		return `[{"facility_id":60006400,"solar_system_id":30003488},{"facility_id":2,"solar_system_id":3,"tax":0.1}]`
	})
	f, err := c.Facilities(context.Background())
	if err != nil || len(f) != 2 || f[60006400].Tax != nil || *f[2].Tax != .1 || f[60006400].System != 30003488 {
		t.Errorf("%v %v", f, err)
	}
}

func TestCache_Bounded(t *testing.T) {
	c := cache[Book]{most: 10}
	now := time.Now()
	for i := range int32(50) {
		c.put(key{1, i}, Book{Orders: make([]Order, 3)}, now.Add(time.Hour))
		if _, ok := c.get(key{1, i}, now); !ok || c.used > c.most {
			t.Fatalf("%d: %d used, there %v", i, c.used, ok)
		}
	}
}
