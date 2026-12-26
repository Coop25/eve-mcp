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

func TestIndustryPrices(t *testing.T) {
	var asked atomic.Int32
	var down atomic.Bool
	down.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch {
		case down.Load():
			w.WriteHeader(502)
		case r.URL.Path == "/markets/prices":
			_, _ = w.Write([]byte(`[{"type_id":34,"average_price":5.5,"adjusted_price":4},{"type_id":36,"average_price":7}]`))
		case r.URL.Path == "/industry/systems":
			_, _ = w.Write([]byte(`[{"solar_system_id":30000142,"cost_indices":[{"activity":"manufacturing","cost_index":0.05},{"activity":"copying","cost_index":0.5},{"activity":"reaction","cost_index":0.02}]}]`))
		}
	}))
	defer srv.Close()
	now := time.Now()
	c := New(esi.NewClient(srv.URL, "ua", nil), func() time.Time { return now })
	c.pause = time.Millisecond
	ctx := context.Background()
	if _, err := c.Adjusted(ctx); err == nil {
		t.Error("no error though there is nothing")
	}
	down.Store(false)
	for range 2 {
		if p, err := c.Adjusted(ctx); err != nil || p[34] != 4 || p[36] != 0 {
			t.Errorf("%v %v", p, err)
		}
		if x, err := c.CostIndices(ctx); err != nil || len(x) != 1 || x[30000142] != (CostIndex{Manufacturing: .05, Reaction: .02, Copying: .5}) {
			t.Errorf("%v %v", x, err)
		}
	}
	if asked.Load() != 3+2 { // each list once, and the first one three times while EVE was down
		t.Errorf("asked %d times", asked.Load())
	}
	now = now.Add(2 * time.Hour)
	down.Store(true)
	if x, err := c.CostIndices(ctx); err != nil || len(x) != 1 {
		t.Errorf("no older indices while EVE is down: %v", err)
	}
}
