package security

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

const (
	chatGPT = "104.210.139.200" // in the list that comes with the program
	claude  = "160.79.106.35"
)

func TestClouds_KnownFromTheStart(t *testing.T) {
	c := NewClouds("", nil)
	for ip, want := range map[string]bool{chatGPT: true, "::ffff:" + chatGPT: true, claude: true, "153.61.216.1": true, "203.0.113.9": false, "160.79.112.0": false, "2001:db8::1": false} {
		if got := c.Has(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
	if c.Has(netip.Addr{}) || (*Clouds)(nil).Has(netip.MustParseAddr(chatGPT)) {
		t.Error("nothing is in the list")
	}
}

func TestClouds_Refresh(t *testing.T) {
	body, status := "", 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c := NewClouds(srv.URL, nil)
	has := func(ip string) bool { return c.Has(netip.MustParseAddr(ip)) }

	body = `{"prefixes":[{"ipv4Prefix":"198.51.100.0/28"},{"ipv6Prefix":"2001:db8:1::/48"}]}`
	if err := c.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !has("198.51.100.3") || !has("2001:db8:1::5") || has(chatGPT) || !has(claude) {
		t.Error("not the new list")
	}
	// A list that is broken or would let half the world in changes nothing.
	for name, b := range map[string]string{
		"no JSON": "<html>", "empty": `{"prefixes":[]}`, "no address": `{"prefixes":[{"ipv4Prefix":"x"}]}`, "without a prefix": `{"prefixes":[{}]}`,
		"two good ones": `{"prefixes":[{"ipv4Prefix":"198.51.100.0/24","ipv6Prefix":"2001:db8:1::/48"}]}`,
		"two in one":    `{"prefixes":[{"ipv4Prefix":"198.51.100.0/2","ipv6Prefix":"4"}]}`, "wrong field": `{"prefixes":[{"ipv4Prefix":"2001:db8:1::/48"}]}`,
		"everybody": `{"prefixes":[{"ipv4Prefix":"0.0.0.0/0"}]}`, "too wide": `{"prefixes":[{"ipv4Prefix":"198.0.0.0/15"}]}`,
		"too wide v6": `{"prefixes":[{"ipv6Prefix":"2001::/16"}]}`, "mapped": `{"prefixes":[{"ipv6Prefix":"::ffff:0:0/96"}]}`,
		"too long": `{"prefixes":[` + strings.Repeat(`{"ipv4Prefix":"198.51.100.0/28"},`, 200000) + `{"ipv4Prefix":"198.51.100.0/28"}]}`,
	} {
		body = b
		if err := c.Refresh(ctx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	body, status = `{"prefixes":[{"ipv4Prefix":"203.0.113.0/24"}]}`, 500
	if err := c.Refresh(ctx); err == nil {
		t.Error("status 500 accepted")
	}
	if !has("198.51.100.3") || has("203.0.113.9") {
		t.Error("a bad list replaced the good one")
	}
}

// ChatGPT works from many countries, and many people share its addresses.
func TestBans_Clouds(t *testing.T) {
	f := newBans(t)
	f.Clouds = NewClouds("", nil)
	program := func(ip, country string) Verdict {
		t.Helper()
		v, err := f.AdmitProgram(ctx, netip.MustParseAddr(ip), country)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for range 6 {
		if f.fail(t, chatGPT) {
			t.Fatal("banned for failures")
		}
	}
	for _, country := range []string{"JP", "US", ""} {
		if v := program(chatGPT, country); v != Admitted {
			t.Errorf("ChatGPT from %q: %v", country, v)
		}
	}
	if v := f.admit(t, chatGPT, "JP"); v != Refused { // no page for people, but no ban either
		t.Errorf("ChatGPT on a page for people: %v", v)
	}
	if bans, _, _ := f.List(ctx); len(bans) != 0 {
		t.Errorf("bans %+v", bans)
	}
	if v := program("198.51.100.1", "JP"); v != NewlyBanned {
		t.Errorf("anybody else from there: %v", v)
	}
	if v := program("198.51.100.2", "US"); v != Admitted {
		t.Errorf("anybody else from the US: %v", v)
	}
}
