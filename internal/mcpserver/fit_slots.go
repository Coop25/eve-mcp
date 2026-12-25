package mcpserver

import (
	"maps"
	"slices"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

type slotCount struct {
	Used  int `json:"used"`
	Total int `json:"total"`
}

func (s slotCount) free() int { return max(s.Total-s.Used, 0) }

// slotTotals are the ship's stats of how many it has. "Left" in the last two
// is only their name: they are the total.
var slotTotals = map[string]string{
	"high": "hiSlots", "medium": "medSlots", "low": "lowSlots", "rig": "rigSlots", "subsystem": "maxSubSystems",
	"turret": "turretSlotsLeft", "launcher": "launcherSlotsLeft",
}

var askSlots = slices.Sorted(maps.Values(slotTotals))

// slotsOf leaves out what the ship has none of.
func slotsOf(r dogma.Result) map[string]slotCount {
	out := map[string]slotCount{}
	for slot, stat := range slotTotals {
		s := slotCount{Total: int(r.Ship.Stats[stat])}
		for _, i := range r.Items {
			if i.Slot == slot || i.Hardpoint == slot && i.Slot == "high" {
				s.Used++
			}
		}
		if s != (slotCount{}) {
			out[slot] = s
		}
	}
	return out
}
