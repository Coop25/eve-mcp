package esi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, testUA, nil)
}

type totals struct {
	TotalSP int64 `json:"total_sp"`
}

func TestDo_SendsBearerAndETag(t *testing.T) {
	var got []http.Header
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/characters/7/skills/" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		got = append(got, r.Header)
		_, _ = w.Write([]byte(`{}`))
	})
	var out totals
	if _, err := c.Do(context.Background(), Request{Path: "/characters/7/skills/", Token: "tok", ETag: `"abc"`, Out: &out}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{Path: "/characters/7/skills/", Token: "", ETag: "", Out: &out}); err != nil {
		t.Fatal(err)
	}
	h := got[0]
	if h.Get("Authorization") != "Bearer tok" || h.Get("If-None-Match") != `"abc"` || h.Get("User-Agent") != testUA {
		t.Errorf("headers %v", h)
	}
	if _, ok := got[1]["Authorization"]; ok {
		t.Error("Authorization sent without a token")
	}
	if _, ok := got[1]["If-None-Match"]; ok {
		t.Error("If-None-Match sent without an ETag")
	}
}

func TestDo_304LeavesOutUntouched(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		w.Header().Set("Expires", "Tue, 22 Dec 2026 12:00:00 GMT")
		w.WriteHeader(http.StatusNotModified)
	})
	out := totals{TotalSP: 5}
	m, err := c.Do(context.Background(), Request{Path: "/x/", Token: "tok", ETag: `"abc"`, Out: &out})
	if err != nil || !m.NotModified || out.TotalSP != 5 {
		t.Fatalf("meta %+v out %+v err %v", m, out, err)
	}
	if !m.Expires.Equal(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("Expires %v", m.Expires)
	}
	if s := c.Stats(); s.ClientErrors != 0 {
		t.Errorf("304 counted as an error: %+v", s)
	}
}

func TestDo_ParsesExpiresAndETag(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Expires", "Tue, 22 Dec 2026 12:00:00 GMT")
		_, _ = w.Write([]byte(`{"total_sp": 42}`))
	})
	var out totals
	m, err := c.Do(context.Background(), Request{Path: "/x/", Token: "tok", ETag: "", Out: &out})
	if err != nil || out.TotalSP != 42 {
		t.Fatalf("out %+v err %v", out, err)
	}
	if m.ETag != `"x"` || m.NotModified || !m.Expires.Equal(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("meta %+v", m)
	}
}

func TestDo_MissingExpiresDefaultsFiveMinutes(t *testing.T) {
	for _, header := range []string{"", "soon"} {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set("Expires", header)
			}
			_, _ = w.Write([]byte(`{}`))
		})
		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		c.Now = func() time.Time { return now }
		var out totals
		m, err := c.Do(context.Background(), Request{Path: "/x/", Token: "", ETag: "", Out: &out})
		if err != nil || !m.Expires.Equal(now.Add(5*time.Minute)) {
			t.Errorf("Expires header %q: got %v, %v", header, m.Expires, err)
		}
	}
}

func TestDo_403ReturnsStatusError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"token not valid for scope"}`))
	})
	var out totals
	_, err := c.Do(context.Background(), Request{Path: "/x/", Token: "tok", ETag: "", Out: &out})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 403 {
		t.Fatalf("err = %v", err)
	}
}
