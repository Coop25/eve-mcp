package intel

import (
	"context"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

// Kills are those of about the last hour in all of known space. A system that
// is not there had none that EVE counted; wormhole systems are never there.
type Kills struct {
	Systems  map[int64]SystemKills
	Modified time.Time
	// Old means that these should have been replaced, but EVE did not answer.
	Old bool
}

// SystemKills are ships and pods of capsuleers, and NPCs.
type SystemKills struct{ Ships, Pods, NPCs int }

// Jumps is how many ships entered each system in about the last hour.
type Jumps struct {
	Systems  map[int64]int
	Modified time.Time
}

// activityGrace is how long hourly numbers serve after they should have been
// replaced.
const activityGrace = time.Hour

// Kills reads EVE's own count.
func (c *Client) Kills(ctx context.Context) (Kills, error) {
	k, err := c.kills.get(ctx, c.now, activityGrace, func(ctx context.Context) (k Kills, until time.Time, err error) {
		var list []struct {
			System int64 `json:"system_id"`
			Ships  int   `json:"ship_kills"`
			Pods   int   `json:"pod_kills"`
			NPCs   int   `json:"npc_kills"`
		}
		m, err := c.esi.Do(ctx, esi.Request{Path: "/universe/system_kills", Out: &list})
		if err != nil {
			return k, until, err
		}
		k = Kills{Systems: make(map[int64]SystemKills, len(list)), Modified: m.Modified}
		for _, l := range list {
			k.Systems[l.System] = SystemKills{l.Ships, l.Pods, l.NPCs}
		}
		return k, m.Expires, nil
	})
	k.Old = err == nil && c.kills.failed()
	return k, err
}

// Jumps reads EVE's own count.
func (c *Client) Jumps(ctx context.Context) (Jumps, error) {
	return c.jumps.get(ctx, c.now, activityGrace, func(ctx context.Context) (j Jumps, until time.Time, err error) {
		var list []struct {
			System int64 `json:"system_id"`
			Jumps  int   `json:"ship_jumps"`
		}
		m, err := c.esi.Do(ctx, esi.Request{Path: "/universe/system_jumps", Out: &list})
		if err != nil {
			return j, until, err
		}
		j = Jumps{make(map[int64]int, len(list)), m.Modified}
		for _, l := range list {
			j.Systems[l.System] = l.Jumps
		}
		return j, m.Expires, nil
	})
}
