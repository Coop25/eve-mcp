package mcpserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Coop25/eve-mcp/internal/dogma"
)

func some(n int, group, slot string) (out []dogma.Type) {
	for i := range n {
		out = append(out, dogma.Type{ID: int32(len(group)*1000 + i), Name: fmt.Sprintf("%s No. %d", strings.ToUpper(group[:2]), i), Group: group, Category: dogma.CategoryModule, Slot: slot})
	}
	return out
}

func TestModulesOf(t *testing.T) {
	small := []dogma.Type{
		{ID: 1, Name: "Strip Miner I", Group: "Strip Miner", Slot: "high"},
		{ID: 2, Name: "Ice Harvester II", Group: "Strip Miner", Slot: "high"},
		{ID: 3, Name: "Modulated Strip Miner II", Group: "Frequency Mining Laser", Slot: "high"},
		{ID: 4, Name: "Cargo Scanner I", Group: "Cargo Scanner", Slot: "medium"},
		{ID: 5, Name: "Expanded Cargohold II", Group: "Expanded Cargohold", Slot: "low"},
		{ID: 6, Name: "Medium Cargohold Optimization I", Group: "Rig Core", Slot: "rig"},
		{ID: 7, Name: "Hobgoblin I", Group: "Combat Drone", Slot: "drone_bay"},
		{ID: 8, Name: "Hobgoblin II", Group: "Combat Drone", Slot: "drone_bay"},
		{ID: 9, Name: "Gas Cloud Scoop I", Group: "Gas Cloud Scoops", Slot: "high"},
		{ID: 10, Name: "Shield Extender Cargo Hobgoblin Strip Miner Charge", Group: "Hybrid Charge", Category: dogma.CategoryCharge},
	}
	allGroups := []string{"Cargo Scanner", "Combat Drone", "Expanded Cargohold", "Frequency Mining Laser", "Gas Cloud Scoops", "Rig Core", "Strip Miner"}
	for _, c := range []struct {
		kind   string
		names  []string
		groups []string
	}{
		{"strip miners", []string{"Strip Miner I", "Ice Harvester II", "Modulated Strip Miner II"}, nil},
		{"cargo", []string{"Cargo Scanner I", "Expanded Cargohold II", "Medium Cargohold Optimization I"}, nil},
		{" HOBGOBLIN ", []string{"Hobgoblin I", "Hobgoblin II"}, nil},
		{"gas cloud scoop", []string{"Gas Cloud Scoop I"}, nil},
		{"laser thing", nil, []string{"Frequency Mining Laser"}},
		{"xyz", nil, allGroups},
		{"", nil, allGroups},
		{" s ", nil, allGroups},
	} {
		types, groups := modulesOf(small, c.kind)
		var names []string
		for _, v := range types {
			names = append(names, v.Name)
		}
		if !slices.Equal(names, c.names) || !slices.Equal(groups, c.groups) {
			t.Errorf("%q: %q, groups %q", c.kind, names, groups)
		}
	}

	guns := slices.Concat(some(223, "Hybrid Weapon", "high"), some(56, "Rig Hybrid Weapon", "rig"))
	if types, groups := modulesOf(guns, "hybrid weapons"); len(types) != 223 || groups != nil {
		t.Errorf("exact group: %d types, groups %q", len(types), groups)
	}
	if types, groups := modulesOf(guns, "hybrid"); types != nil || !slices.Equal(groups, []string{"Hybrid Weapon", "Rig Hybrid Weapon"}) {
		t.Errorf("too many: %d types, groups %q", len(types), groups)
	}
}

func TestMinesWhat(t *testing.T) {
	for want, v := range map[string]dogma.Type{"ice": {Mines: true, Skills: []int32{43702, 16281}}, "gas": {Mines: true, Skills: []int32{25544}}, "ore": {Mines: true, Skills: []int32{3386}}, "": {Skills: []int32{16281}}} {
		if got := minesWhat(v); got != want {
			t.Errorf("%+v mines %q", v, got)
		}
	}
}

func TestAmmoFor(t *testing.T) {
	charge := func(id, group int32, tier string, size, volume, damage float64) dogma.Type {
		return dogma.Type{ID: id, GroupID: group, Tier: tier, ChargeSize: size, Volume: volume, Damage: damage, Category: dogma.CategoryCharge}
	}
	all := []dogma.Type{
		charge(9, 85, "Tech I", 1, 0.0025, 12), charge(3, 85, "Tech I", 1, 0.0025, 12), charge(4, 85, "Tech I", 1, 0.0025, 8),
		charge(5, 85, "Tech I", 2, 0.0025, 24), charge(6, 85, "Faction", 1, 0.0025, 14), charge(7, 85, "Tech I", 1, 50, 99), charge(8, 86, "Tech I", 1, 0.0025, 50),
		charge(10, 87, "Tech I", 0, 1, 0),
	}
	gun := dogma.Type{ID: 1, Capacity: 0.4, ChargeSize: 1, Charges: []int32{85}}
	if got := ammoFor(all, gun); len(got) != 2 || got[0].ID != 3 || got[1].ID != 9 {
		t.Errorf("got %+v", got)
	}
	for _, v := range []dogma.Type{{ID: 2, Mines: true, Charges: []int32{87}, Capacity: 10}, {ID: 2}} {
		if got := ammoFor(all, v); len(got) != 0 {
			t.Errorf("%+v got %+v", v, got)
		}
	}
}

func TestGoal(t *testing.T) {
	stats := map[string]float64{"cargo_m3": 550, "mining_hold_m3": 42000, "align_seconds": 9, "ehp": 1000}
	better := func(name string, high, low map[string]float64) {
		t.Helper()
		g, err := goalOf(name, stats)
		must(t, err)
		if g.value(high) <= g.value(low) {
			t.Errorf("%s: %v is not above %v", name, high, low)
		}
	}
	one := func(k string, v float64) map[string]float64 { return map[string]float64{k: v} }
	for name, stat := range map[string]string{"mining": minedHour, "Tank": "ehp", "damage": "dps", "speed": "speed_m_s", "cargo_m3": "cargo_m3", " mining_hold_m3 ": "mining_hold_m3"} {
		better(name, one(stat, 2), one(stat, 1))
		better(name, one(stat, 2), nil)
	}
	better("align time", one("align_seconds", 5), one("align_seconds", 9))
	better("align_time", one("align_seconds", 5), one("align_seconds", 9))
	better("capacitor", one("cap_stable_percent", 30), one("cap_lasts_seconds", 9000))
	better("capacitor", one("cap_stable_percent", 40), one("cap_stable_percent", 30))
	better("capacitor", one("cap_lasts_seconds", 90), one("cap_lasts_seconds", 60))

	g, err := goalOf("align time", stats)
	must(t, err)
	if stat, v := g.shown(one("align_seconds", 5)); stat != "align_seconds" || v != 5 {
		t.Errorf("shown as %s %v", stat, v)
	}
	g, err = goalOf("capacitor", stats)
	must(t, err)
	if stat, v := g.shown(one("cap_lasts_seconds", 60)); stat != "cap_lasts_seconds" || v != 60 {
		t.Errorf("shown as %s %v", stat, v)
	}

	for name, wants := range map[string][]string{"ice_hold_m3": {"cargo_m3", "mining_hold_m3"}, "fun": {"mining", "tank", "align time", "cargo_m3"}, "": {"mining"}} {
		_, err := goalOf(name, stats)
		var ue userError
		if !errorsAs(err, &ue) {
			t.Fatalf("%q: %v", name, err)
		}
		for _, w := range wants {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%q: %v lacks %q", name, err, w)
			}
		}
	}
}
