package security

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	// homeCountry is the only country served (SEC-18).
	homeCountry = "US"
	banFailures = 5
	// banWindow is long so that guessing slowly does not help.
	banWindow  = 24 * time.Hour
	maxTracked = 4096
	maxBanRows = 1000
)

// Ban is one refused address.
type Ban = store.Ban

// Source is the client address and country Cloudflare put in a request's
// headers, each zero when missing or malformed.
func Source(r *http.Request) (ip netip.Addr, country string) {
	if a, err := netip.ParseAddr(r.Header.Get("Cf-Connecting-Ip")); err == nil {
		ip = a.WithZone("")
	}
	if c := r.Header.Get("Cf-Ipcountry"); len(c) == 2 && isAlnum(c[0]) && isAlnum(c[1]) {
		country = strings.ToUpper(c)
	}
	return ip, country
}

func isAlnum(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// Served reports whether requests from there are served at all (SEC-18).
func Served(ip netip.Addr, country string) bool { return ip.IsValid() && country == homeCountry }

// Verdict is what Admit decided.
type Verdict int

// The zero value refuses.
const (
	Refused     Verdict = iota
	NewlyBanned         // refused, and banned by this very request
	Admitted
)

// Bans refuses addresses for good (SEC-17, SEC-18). Only the panel lifts a
// ban, so the panel lets its owner in from a banned address.
type Bans struct {
	Listed int // how many List returns at most
	// Clouds are never banned: others share those addresses. They are served
	// from any country, but only by AdmitProgram.
	Clouds *Clouds

	st     *store.Shared
	alerts *Alerter
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
}

// NewBans builds a Bans.
func NewBans(st *store.Shared, alerts *Alerter, now func() time.Time) *Bans {
	return &Bans{Listed: maxBanRows, st: st, alerts: alerts, now: now, failures: map[string][]time.Time{}}
}

// banKey is what a ban covers: an IPv4 address, or an IPv6 /64, since anyone
// with one IPv6 address has the whole network to switch to.
func banKey(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, 64).Masked().String()
}

// Admit decides whether a request may go on, from the address and country
// Cloudflare reported. A country other than the home country is banned at
// once. Without a known address or country the request is refused but nobody
// is banned: a Cloudflare setting could otherwise ban the owner.
func (b *Bans) Admit(ctx context.Context, ip netip.Addr, country string) (Verdict, error) {
	if ip.IsValid() {
		banned, err := b.st.IsBanned(ctx, banKey(ip))
		if err != nil || banned {
			return Refused, err
		}
	}
	switch {
	case Served(ip, country):
		return Admitted, nil
	case b.Clouds.Has(ip):
		return Refused, nil
	case !ip.IsValid() || country == "" || country == "XX": // XX: Cloudflare does not know
		b.alerts.Notify("unknown_origin", map[string]string{"source_ip": ip.String(), "country": country})
		return Refused, nil
	}
	if err := b.ban(ctx, ip, country, "country "+country); err != nil {
		return Refused, err
	}
	return NewlyBanned, nil
}

// AdmitProgram is Admit for what only programs ask for, which has a login of
// its own: ChatGPT and Claude on the web may do so from any country.
func (b *Bans) AdmitProgram(ctx context.Context, ip netip.Addr, country string) (Verdict, error) {
	if b.Clouds.Has(ip) {
		return Admitted, nil
	}
	return b.Admit(ctx, ip, country)
}

// Fail counts a failed sign-in and bans the address at the fifth in a day.
func (b *Bans) Fail(ctx context.Context, ip netip.Addr, country string) (banned bool, err error) {
	if b.Clouds.Has(ip) {
		return false, nil
	}
	key, now := banKey(ip), b.now()
	b.mu.Lock()
	var recent []time.Time
	for _, t := range b.failures[key] {
		if now.Sub(t) < banWindow {
			recent = append(recent, t)
		}
	}
	recent = append(recent, now)
	if len(b.failures) >= maxTracked {
		clear(b.failures)
	}
	b.failures[key] = recent
	b.mu.Unlock()
	if len(recent) < banFailures {
		return false, nil
	}
	return true, b.ban(ctx, ip, country, "5 failed sign-ins")
}

// Succeeded forgets the failures of an address that signed in.
func (b *Bans) Succeeded(ip netip.Addr) { b.forget(banKey(ip)) }

func (b *Bans) forget(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.failures, key)
}

// ban stores a ban even when the caller has hung up.
func (b *Bans) ban(ctx context.Context, ip netip.Addr, country, reason string) error {
	key := banKey(ip)
	added, err := b.st.AddBan(context.WithoutCancel(ctx), Ban{Addr: key, Reason: reason, Country: country, At: b.now()})
	if added {
		b.alerts.Notify("ip_banned", map[string]string{"address": key, "country": country, "reason": reason})
	}
	return err
}

// List returns the newest bans, newest first, and whether there are more.
func (b *Bans) List(ctx context.Context) (bans []Ban, more bool, err error) {
	bans, err = b.st.ListBans(ctx, b.Listed+1)
	if len(bans) > b.Listed {
		bans, more = bans[:b.Listed], true
	}
	return bans, more, err
}

// Remove lifts the ban that covers addr: an address, or a network as List shows
// it. It reports whether there was one.
func (b *Bans) Remove(ctx context.Context, addr string) (bool, error) {
	ip, err := netip.ParseAddr(addr)
	if net, e := netip.ParsePrefix(addr); e == nil && net.Bits() == 64 {
		ip, err = net.Addr(), nil
	}
	if err != nil {
		return false, nil
	}
	b.forget(banKey(ip))
	return b.st.RemoveBan(ctx, banKey(ip))
}
