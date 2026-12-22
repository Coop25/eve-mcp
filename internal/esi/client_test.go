package esi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Coop25/eve-mcp/internal/config"
)

var testUA = config.UserAgent()

// fakeESI serves /universe/names and counts requests per path.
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
		if r.Header.Get("X-Compatibility-Date") != CompatibilityDate {
			t.Error("no compatibility date")
		}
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
		if r.URL.Path != "/universe/names" {
			http.NotFound(w, r)
			return
		}
		var ids []int64
		_ = json.NewDecoder(r.Body).Decode(&ids)
		var res []map[string]any
		for _, id := range ids {
			if id == 666666 {
				http.NotFound(w, r)
				return
			}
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
	if n := f.count("/universe/names"); n != 3 {
		t.Fatalf("names requests = %d", n)
	}
}

func TestNames_OneUnknownDoesNotSpoilTheRest(t *testing.T) {
	f := newFakeESI(t)
	names, err := NewClient(f.srv.URL, testUA, nil).Names(context.Background(), []int64{1, 2, 666666, 3, 4})
	if err != nil || len(names) != 4 {
		t.Fatalf("names %v err %v", names, err)
	}
}

// IDs are nobody's business in a log.
func TestDo_BrokenConnectionTellsNoID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer srv.Close()
	_, err := NewClient(srv.URL, testUA, nil).Do(context.Background(), Request{Path: "/corporations/98000001/members?page=77"})
	if err == nil || strings.Contains(err.Error(), "98000001") || strings.Contains(err.Error(), "77") {
		t.Errorf("%v", err)
	}
}
