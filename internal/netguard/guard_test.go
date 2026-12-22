package netguard

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

type fixture struct {
	g    *Guard
	logs int
	seen netip.Addr // client address the wrapped handler saw
}

func newFixture(trusted ...string) *fixture {
	f := &fixture{}
	var tp []netip.Prefix
	for _, s := range trusted {
		tp = append(tp, netip.MustParsePrefix(s))
	}
	f.g = New([]netip.Addr{netip.MustParseAddr("192.168.1.20")}, tp, func(string, ...any) { f.logs++ })
	return f
}

func (f *fixture) get(remote string, xff ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	w := httptest.NewRecorder()
	f.g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.seen, _ = FromContext(r.Context())
	})).ServeHTTP(w, r)
	return w
}

func TestGuard_AllowsListedPeer(t *testing.T) {
	f := newFixture()
	if w := f.get("192.168.1.20:5555"); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if f.seen.String() != "192.168.1.20" {
		t.Errorf("handler saw client %v", f.seen)
	}
}

func TestGuard_DeniesOtherPeer(t *testing.T) {
	f := newFixture()
	w := f.get("192.168.1.30:5555")
	if w.Code != 403 || w.Body.String() != "forbidden\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if f.logs != 1 {
		t.Errorf("logged %d times", f.logs)
	}
}

func TestGuard_DeniesDockerGatewayWithoutTrustedProxy(t *testing.T) {
	if w := newFixture().get("172.17.0.1:4000", "192.168.1.20"); w.Code != 403 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestGuard_TrustedProxyUsesRightmostXFF(t *testing.T) {
	cases := []struct {
		name string
		xff  []string
		want int
	}{
		{"rightmost allowed", []string{"6.6.6.6, 192.168.1.20"}, 200},
		{"rightmost not allowed", []string{"192.168.1.20, 6.6.6.6"}, 403},
		{"last header wins", []string{"192.168.1.20", "6.6.6.6"}, 403},
		{"no header", nil, 403},
		{"rightmost is garbage", []string{"192.168.1.20, junk"}, 403},
		{"empty", []string{""}, 403},
	}
	for _, c := range cases {
		if w := newFixture("127.0.0.1/32").get("127.0.0.1:1", c.xff...); w.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.name, w.Code, c.want)
		}
	}
}

func TestGuard_UntrustedPeerXFFIgnored(t *testing.T) {
	if w := newFixture("127.0.0.1/32").get("192.168.1.30:1", "192.168.1.20"); w.Code != 403 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestGuard_MappedIPv6Peer(t *testing.T) {
	if w := newFixture().get("[::ffff:192.168.1.20]:1"); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestGuard_BadRemoteAddrDenied(t *testing.T) {
	if w := newFixture().get("@"); w.Code != 403 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestGuard_LogsEachDeniedAddressOncePerMinute(t *testing.T) {
	f := newFixture()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	f.g.now = func() time.Time { return now }
	for range 3 {
		f.get("192.168.1.30:1")
		now = now.Add(10 * time.Second)
	}
	if f.logs != 1 {
		t.Fatalf("logged %d times in a minute", f.logs)
	}
	f.get("192.168.1.31:1")
	if f.logs != 2 {
		t.Fatal("another address was not logged")
	}
	now = now.Add(time.Minute)
	f.get("192.168.1.30:1")
	if f.logs != 3 {
		t.Fatal("not logged again after a minute")
	}
}

// Behind a Unix socket the peer has no address: only the proxy can open it,
// so its X-Forwarded-For is all there is.
func TestGuard_UnixPeer(t *testing.T) {
	for _, remote := range []string{"@", "", "127.0.0.1:1"} {
		for _, c := range []struct {
			xff  []string
			want int
		}{{[]string{"192.168.1.20"}, 200}, {[]string{"192.168.1.20, 6.6.6.6"}, 403}, {[]string{"junk"}, 403}, {nil, 403}} {
			f := newFixture()
			f.g.UnixPeer = true
			if w := f.get(remote, c.xff...); w.Code != c.want {
				t.Errorf("%q %v: status %d, want %d", remote, c.xff, w.Code, c.want)
			}
		}
	}
}

func TestGuard_ReportsDeniedClients(t *testing.T) {
	f := newFixture()
	var got []string
	f.g.OnDenied = func(ip netip.Addr) { got = append(got, ip.String()) }
	f.get("192.168.1.20:1")
	f.get("192.168.1.30:1")
	f.get("192.168.1.30:1")
	if len(got) != 1 || got[0] != "192.168.1.30" {
		t.Errorf("reported %v", got)
	}
}
