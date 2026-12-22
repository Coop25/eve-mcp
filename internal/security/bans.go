package security

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	// homeCountry is the only country the public listener serves (SEC-18).
	homeCountry = "US"
	banFailures = 5
	// banWindow is long so that guessing slowly does not help.
	banWindow  = 24 * time.Hour
	maxTracked = 4096
	maxBanRows = 1000
)

// Ban is one address the public listener refuses.
type Ban = store.Ban

// Verdict is what Admit decided.
type Verdict int

// The zero value refuses.
const (
	Refused     Verdict = iota
	NewlyBanned         // refused, and banned by this very request
	Admitted
)

// Bans refuses addresses on the public listener for good (SEC-17, SEC-18).
// Only the panel lifts a ban.
type Bans struct {
	st     *store.Store
	alerts *Alerter
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
}

// NewBans builds a Bans.
func NewBans(st *store.Store, alerts *Alerter, now func() time.Time) *Bans {
	return &Bans{st: st, alerts: alerts, now: now, failures: map[string][]time.Time{}}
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
	case ip.IsValid() && country == homeCountry:
		return Admitted, nil
	case !ip.IsValid() || country == "" || country == "XX": // XX: Cloudflare does not know
		b.alerts.Notify("unknown_origin", map[string]string{"source_ip": ip.String(), "country": country})
		return Refused, nil
	}
	if err := b.ban(ctx, ip, country, "country "+country); err != nil {
		return Refused, err
	}
	return NewlyBanned, nil
}

// Fail counts a failed sign-in and bans the address at the fifth in a day.
func (b *Bans) Fail(ctx context.Context, ip netip.Addr, country string) (banned bool, err error) {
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

// List returns the newest bans, newest first.
func (b *Bans) List(ctx context.Context) ([]Ban, error) { return b.st.ListBans(ctx, maxBanRows) }

// Remove lifts the ban on addr, as List shows it.
func (b *Bans) Remove(ctx context.Context, addr string) error {
	b.forget(addr)
	return b.st.RemoveBan(ctx, addr)
}
