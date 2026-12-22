package security

import (
	"crypto/rand"
	"io"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

type bansFixture struct {
	*Bans
	st  *store.Shared
	h   *webhook
	now time.Time
}

func newBans(t *testing.T) *bansFixture {
	st, err := store.OpenShared(filepath.Join(t.TempDir(), "t.db"), []byte(rand.Text() + rand.Text())[:32])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &bansFixture{st: st, h: newWebhook(t), now: t0}
	f.Bans = NewBans(st, NewAlerter(f.h.URL, nil, NewLogger(io.Discard, 0)), func() time.Time { return f.now })
	return f
}

func (f *bansFixture) admit(t *testing.T, ip, country string) Verdict {
	t.Helper()
	a, _ := netip.ParseAddr(ip)
	v, err := f.Admit(ctx, a, country)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *bansFixture) fail(t *testing.T, ip string) bool {
	t.Helper()
	banned, err := f.Fail(ctx, netip.MustParseAddr(ip), "US")
	if err != nil {
		t.Fatal(err)
	}
	return banned
}

func TestBans_FiveFailuresBanTheAddressForGood(t *testing.T) {
	f := newBans(t)
	const ip = "203.0.113.9"
	for i := range 5 {
		if v := f.admit(t, ip, "US"); v != Admitted {
			t.Fatalf("before failure %d: %v", i+1, v)
		}
		if banned := f.fail(t, ip); banned != (i == 4) {
			t.Fatalf("failure %d: banned %v", i+1, banned)
		}
		f.now = f.now.Add(4 * time.Hour) // slow guessing counts too
	}
	f.now = f.now.Add(365 * 24 * time.Hour)
	if v := f.admit(t, ip, "US"); v != Refused {
		t.Errorf("a year later: %v", v)
	}
	if v := f.admit(t, "203.0.113.10", "US"); v != Admitted {
		t.Errorf("another address: %v", v)
	}
	// A restart keeps bans.
	if v, err := NewBans(f.st, nil, time.Now).Admit(ctx, netip.MustParseAddr(ip), "US"); v != Refused || err != nil {
		t.Errorf("after a restart: %v %v", v, err)
	}
	f.alerts.Wait()
	if got := f.h.got(); len(got) != 1 || !strings.Contains(got[0], "ip_banned") || !strings.Contains(got[0], ip) {
		t.Errorf("alerts %v", got)
	}
}

func TestBans_OldFailuresAndSuccessAreForgiven(t *testing.T) {
	f := newBans(t)
	for range 4 {
		f.fail(t, "203.0.113.9")
		f.fail(t, "203.0.113.10")
	}
	f.now = f.now.Add(25 * time.Hour)
	if f.fail(t, "203.0.113.9") {
		t.Error("day-old failures counted")
	}
	for range 3 {
		f.fail(t, "203.0.113.9")
	}
	f.Succeeded(netip.MustParseAddr("203.0.113.9"))
	if f.fail(t, "203.0.113.9") {
		t.Error("failures from before a success counted")
	}
}

func TestBans_OutsideTheUSIsBannedOnSight(t *testing.T) {
	f := newBans(t)
	for ip, country := range map[string]string{"198.51.100.1": "NL", "198.51.100.2": "CA", "198.51.100.3": "T1"} {
		if v := f.admit(t, ip, country); v != NewlyBanned {
			t.Errorf("%s: %v", country, v)
		}
		if v := f.admit(t, ip, "US"); v != Refused { // the address stays banned
			t.Errorf("%s, later from the US: %v", country, v)
		}
	}
	f.alerts.Wait()
	if len(f.h.got()) != 1 { // throttled; the panel lists them all
		t.Errorf("alerts %v", f.h.got())
	}
}

// Without a usable country or address nothing says who it was: refuse, but
// do not ban, or a Cloudflare setting could ban the owner.
func TestBans_UnknownOriginIsRefusedNotBanned(t *testing.T) {
	f := newBans(t)
	for _, country := range []string{"", "XX"} {
		if v := f.admit(t, "203.0.113.9", country); v != Refused {
			t.Errorf("country %q: %v", country, v)
		}
	}
	if v := f.admit(t, "junk", "US"); v != Refused {
		t.Errorf("no address: %v", v)
	}
	if v := f.admit(t, "203.0.113.9", "US"); v != Admitted {
		t.Errorf("banned: %v", v)
	}
	f.alerts.Wait()
	if got := f.h.got(); len(got) != 1 || !strings.Contains(got[0], "unknown_origin") {
		t.Errorf("alerts %v", got)
	}
}

func TestBans_IPv6CoversTheWholeNetwork(t *testing.T) {
	f := newBans(t)
	for _, ip := range []string{"2001:db8::1", "2001:db8::2", "2001:db8::3", "2001:db8::4", "2001:db8::5"} {
		f.fail(t, ip)
	}
	if v := f.admit(t, "2001:db8::ffff", "US"); v != Refused {
		t.Errorf("same /64: %v", v)
	}
	if v := f.admit(t, "2001:db8:0:1::1", "US"); v != Admitted {
		t.Errorf("another /64: %v", v)
	}
	if v := f.admit(t, "::ffff:203.0.113.9", "US"); v != Admitted {
		t.Errorf("mapped IPv4: %v", v)
	}
}

func TestBans_Remove(t *testing.T) {
	f := newBans(t)
	for range 5 {
		f.fail(t, "203.0.113.9")
	}
	list, _, err := f.List(ctx)
	if err != nil || len(list) != 1 || list[0].Addr != "203.0.113.9" {
		t.Fatalf("%+v %v", list, err)
	}
	if ok, err := f.Remove(ctx, list[0].Addr); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if v := f.admit(t, "203.0.113.9", "US"); v != Admitted {
		t.Errorf("after removal: %v", v)
	}
	if f.fail(t, "203.0.113.9") {
		t.Error("one failure after removal banned it again")
	}
}
