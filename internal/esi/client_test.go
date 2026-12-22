package esi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
)

var testUA = config.UserAgent()

// fakeESI serves /universe/names/ and counts requests per path.
type fakeESI struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  map[string]int
	status int               // when non-zero, every request returns it
	header map[string]string // extra response headers
}

func newFakeESI(t *testing.T) *fakeESI {
	f := &fakeESI{calls: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls[r.URL.Path]++
		if r.Header.Get("User-Agent") != testUA {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		for k, v := range f.header {
			w.Header().Set(k, v)
		}
		if f.status != 0 {
			http.Error(w, "boom", f.status)
			return
		}
		if r.URL.Path != "/universe/names/" {
			http.NotFound(w, r)
			return
		}
		var ids []int64
		_ = json.NewDecoder(r.Body).Decode(&ids)
		var res []map[string]any
		for _, id := range ids {
			res = append(res, map[string]any{"id": id, "name": "x", "category": "corporation"})
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeESI) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func TestNamesChunk(t *testing.T) {
	f := newFakeESI(t)
	ids := make([]int64, 2500)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	names, err := NewClient(f.srv.URL, testUA, nil).Names(context.Background(), ids)
	if err != nil || len(names) != 2500 {
		t.Fatalf("names %d err %v", len(names), err)
	}
	if n := f.count("/universe/names/"); n != 3 {
		t.Fatalf("names requests = %d", n)
	}
}

func TestErrorLimitPauses(t *testing.T) {
	f := newFakeESI(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "5", "X-ESI-Error-Limit-Reset": "3"}
	c, slept, _ := clockClient(f)
	for range 2 {
		if _, err := c.Names(context.Background(), []int64{1}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*slept) != 1 || (*slept)[0] != 3*time.Second {
		t.Fatalf("slept %v, want [3s]", *slept)
	}
}

func TestHealthyErrorLimitDoesNotPause(t *testing.T) {
	f := newFakeESI(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "50", "X-ESI-Error-Limit-Reset": "30"}
	c, slept, _ := clockClient(f)
	for range 2 {
		if _, err := c.Names(context.Background(), []int64{1}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*slept) != 0 {
		t.Fatalf("slept %v", *slept)
	}
}
