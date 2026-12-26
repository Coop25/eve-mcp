package market

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

func TestMarket(t *testing.T) {
	var asked atomic.Int32
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		q := r.URL.Query()
		switch {
		case down.Load() || q.Get("type_id") == "35":
			w.WriteHeader(502)
		case r.URL.Path == "/markets/prices":
			_, _ = w.Write([]byte(`[{"type_id":34,"average_price":5.5,"adjusted_price":4},{"type_id":36,"adjusted_price":7}]`))
		case r.URL.Path == "/markets/10000002/orders" && q.Get("page") == "1":
			w.Header().Set("X-Pages", "2")
			_, _ = w.Write([]byte(`[{"is_buy_order":true,"location_id":60003760,"price":4,"volume_remain":10},
				{"is_buy_order":true,"location_id":1,"price":9,"volume_remain":10},{"is_buy_order":false,"location_id":60003760,"price":6,"volume_remain":3}]`))
		default:
			_, _ = w.Write([]byte(`[{"is_buy_order":true,"location_id":60003760,"price":5,"volume_remain":1},{"is_buy_order":false,"location_id":60003760,"price":5.8,"volume_remain":2}]`))
		}
	}))
	defer srv.Close()
	now := time.Now()
	clock := func() time.Time { return now }
	c := New(esi.NewClient(srv.URL, "ua", nil), clock)
	c.pause = time.Millisecond
	ctx := context.Background()

	got, err := c.Jita(ctx, []int32{34, 35})
	if err != nil || len(got) != 1 || got[34] != (Quote{Buy: 5, Sell: 5.8, BuyVolume: 11, SellVolume: 5}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := c.Jita(ctx, []int32{35}); err == nil {
		t.Error("no error though nothing was answered")
	}
	avg, err := c.Averages(ctx)
	if err != nil || avg[34] != 5.5 || avg[36] != 7 {
		t.Fatalf("%v %v", avg, err)
	}
	n := asked.Load()
	_, _ = c.Averages(ctx)
	_, _ = c.Jita(ctx, []int32{34})
	if asked.Load() != n {
		t.Error("asked again within the cache time")
	}
	now = now.Add(2 * time.Hour)
	down.Store(true)
	if avg, err := c.Averages(ctx); err != nil || avg[34] != 5.5 {
		t.Errorf("no older prices while EVE is down: %v", err)
	}
}

// PLEX has one market for all of EVE, and none in Jita.
func TestMarket_PLEX(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/markets/19000001/orders" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"is_buy_order":true,"location_id":60008494,"price":5000000,"volume_remain":10},{"is_buy_order":false,"location_id":60003760,"price":5500000,"volume_remain":3}]`))
	}))
	defer srv.Close()
	got, err := New(esi.NewClient(srv.URL, "ua", nil), time.Now).Jita(context.Background(), []int32{PLEX})
	if err != nil || got[PLEX] != (Quote{Buy: 5000000, Sell: 5500000, BuyVolume: 10, SellVolume: 3}) {
		t.Errorf("%v %v", got, err)
	}
}
