package dogma

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tetratelabs/wazero"
)

const rifter = `[Rifter, Example]
Damage Control I
200mm Steel Plates I

1MN Afterburner I

200mm AutoCannon I, Republic Fleet EMP S
200mm AutoCannon I, Republic Fleet EMP S

Hobgoblin I x2
`

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// shipData is a real sde.dat. Only CI has to have one: see ci.yml.
func shipData(t *testing.T) []byte {
	t.Helper()
	file := os.Getenv("DOGMA_TEST_DATA")
	if file == "" {
		t.Skip("DOGMA_TEST_DATA is not set to an sde.dat")
	}
	b, err := os.ReadFile(file)
	must(t, err)
	return b
}

func open(t *testing.T, dir string) *Engine {
	t.Helper()
	e, err := Open(t.Context(), dir)
	must(t, err)
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func withData(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, dataFile), shipData(t), 0o600))
	e := open(t, dir)
	if e.Build() == 0 {
		t.Fatal("the data was not loaded")
	}
	return e
}

// allV has every skill that matters here at 5. The engine ignores IDs that are
// no skills, except for a violation.
func allV() map[int32]int {
	skills := map[int32]int{}
	for id := int32(3300); id < 3460; id++ { // Gunnery up to the mechanics
		skills[id] = 5
	}
	for _, id := range []int32{3184, 3327, 3328, 3329, 3330, 3331, 3332, 3333, 3334, 3335, 11207, 12179, 12180, 12181, 12189, 12190, 12191, 12192, 12193, 12194, 12195,
		16281, 17940, 22541, 22551, 22578, 24241, 24613, 25544, 25719, 26252, 26253, 26254, 26255, 26256, 26257, 26258, 26259, 26260, 26261, 32918, 33078, 60377, 60378, 60379, 60380, 60381, 77725, 89234, 89689, 90040} {
		skills[id] = 5
	}
	return skills
}

func near(t *testing.T, what string, got, want, by float64) {
	t.Helper()
	if math.Abs(got-want) > by {
		t.Errorf("%s is %v, want %v", what, got, want)
	}
}

func TestEngine_NoImports(t *testing.T) {
	t.Parallel()
	r := wazero.NewRuntime(t.Context())
	defer r.Close(t.Context())
	m, err := r.CompileModule(t.Context(), engineWasm)
	must(t, err)
	if n := len(m.ImportedFunctions()); n != 0 {
		t.Errorf("the engine asks for %d functions of its host", n)
	}
}

func TestCheck_NoData(t *testing.T) {
	t.Parallel()
	e := open(t, t.TempDir())
	if _, err := e.Check(t.Context(), Request{Fit: rifter}); !errors.Is(err, ErrNoData) {
		t.Errorf("got %v", err)
	}
	if e.Build() != 0 {
		t.Errorf("build %d", e.Build())
	}
}

func TestCheck_Rifter(t *testing.T) {
	t.Parallel()
	e := withData(t)
	r, err := e.Check(t.Context(), Request{Fit: rifter, Skills: allV(), ShipStats: []string{"maxVelocity", "alignTime", "ehp", "noSuchStat"}})
	must(t, err)
	near(t, "speed", r.Ship.Stats["maxVelocity"], 1048.36, .01)
	near(t, "align time", r.Ship.Stats["alignTime"], 4.98, .01)
	near(t, "EHP", r.Ship.Stats["ehp"], 3623.46, .01)
	if r.Ship.TypeID != 587 || len(r.Ship.Stats) != 3 {
		t.Errorf("ship %+v", r.Ship)
	}
	var bay bool
	for _, v := range r.Violations {
		bay = bay || v.Rule.Type == "resource" && v.Rule.Resource == "drone_bay" && v.Rule.Used == 10 && v.Rule.Available == 0 && v.Target.Type == "ship"
	}
	if !bay {
		t.Errorf("no word about the drones: %+v", r.Violations)
	}
	var guns, loaded int
	for _, i := range r.Items {
		if i.Slot == "high" && i.TakesCharge && i.Active {
			guns++
			if i.Charge != 0 {
				loaded++
			}
		}
	}
	if guns != 2 || loaded != 2 {
		t.Errorf("%d guns, %d loaded: %+v", guns, loaded, r.Items)
	}
}

func miner(t *testing.T, r Result) Item {
	t.Helper()
	for _, i := range r.Items {
		if i.Active && i.Stats["miningAmount"] > 0 {
			return i
		}
	}
	t.Fatalf("nothing mines: %+v", r.Items)
	return Item{}
}

func TestCheck_Mining(t *testing.T) {
	t.Parallel()
	e := withData(t)
	const strip = "[Retriever, x]\nMining Laser Upgrade II\nMining Laser Upgrade II\n\nStrip Miner I\n"
	for _, c := range []struct {
		name, fit    string
		skilled      bool
		amount, time float64
	}{
		{"strip miner", strip, true, 352.25, 45000},
		{"strip miner without skills", strip, false, 196.04, 45000},
		{"crystal", "[Retriever, x]\n\nModulated Strip Miner II, Simple Asteroid Mining Crystal Type A II\n", true, 426.94, 45000},
		{"ice", "[Retriever, x]\n\nIce Harvester II\n", true, 1000, 118120},
		{"gas", "[Venture, x]\n\nGas Cloud Scoop II\n", true, 40, 30000},
	} {
		t.Run(c.name, func(t *testing.T) {
			var skills map[int32]int
			if c.skilled {
				skills = allV()
			}
			r, err := e.Check(t.Context(), Request{Fit: c.fit, Skills: skills, ItemStats: []string{"miningAmount", "duration"}})
			must(t, err)
			m := miner(t, r)
			near(t, "amount", m.Stats["miningAmount"], c.amount, .01)
			near(t, "cycle", m.Stats["duration"], c.time, 10)
		})
	}
}

func TestCheck_Implant(t *testing.T) {
	t.Parallel()
	e := withData(t)
	req := Request{Fit: "[Venture, x]\n\nMiner II\n", ItemStats: []string{"miningAmount"}}
	without, err := e.Check(t.Context(), req)
	must(t, err)
	req.Implants = []int32{22534} // Inherent Implants 'Highwall' Mining MX-1003
	with, err := e.Check(t.Context(), req)
	must(t, err)
	a, b := miner(t, without).Stats["miningAmount"], miner(t, with).Stats["miningAmount"]
	near(t, "with the implant", b, a*1.03, .01)
}

func TestCheck_Unreadable(t *testing.T) {
	t.Parallel()
	e := withData(t)
	_, err := e.Check(t.Context(), Request{Fit: "[Rifter, x]\nNo Such Thing\n"})
	var fe FitError
	if !errors.As(err, &fe) || !strings.Contains(fe.Error(), "No Such Thing") {
		t.Errorf("got %v", err)
	}
}

func TestCheck_AfterCancel(t *testing.T) {
	t.Parallel()
	e := withData(t)
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.Check(gone, Request{Fit: rifter}); err == nil {
		t.Error("a cancelled call worked")
	}
	_, err := e.Check(t.Context(), Request{Fit: rifter})
	must(t, err)
}

// A crash or a call cut short closes the instance. The next one gets a new one.
func TestCheck_AfterCrash(t *testing.T) {
	t.Parallel()
	e := withData(t)
	must(t, e.current.module.Close(t.Context()))
	if _, err := e.Check(t.Context(), Request{Fit: rifter}); err == nil {
		t.Error("a closed instance answered")
	}
	_, err := e.Check(t.Context(), Request{Fit: rifter})
	must(t, err)
}

func TestCheck_AtOnce(t *testing.T) {
	t.Parallel()
	e := withData(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			r, err := e.Check(t.Context(), Request{Fit: rifter, ShipStats: []string{"maxVelocity"}})
			if err != nil || math.Abs(r.Ship.Stats["maxVelocity"]-733.85) > .01 {
				t.Errorf("%v %v", r.Ship, err)
			}
		})
	}
	wg.Wait()
}

// Both kinds of drones don't fit in space at once.
func TestCheck_Drones(t *testing.T) {
	const miningDrone, hobgoblin = 10246, 2454
	e := withData(t)
	for _, mining := range []bool{false, true} {
		r, err := e.Check(t.Context(), Request{Fit: "[Retriever, x]\n\n\nStrip Miner I\n\n\nMining Drone I x5\nHobgoblin I x5\n", Skills: allV(), ItemStats: []string{"miningAmount"}, MiningDrones: mining})
		must(t, err)
		out := map[int32]int64{}
		for _, i := range r.Items {
			if i.Slot != "drone_bay" {
				continue
			}
			if i.Active == i.Idle {
				t.Errorf("mining %v: active and idle are both %v: %+v", mining, i.Idle, i)
			}
			if i.TypeID == miningDrone && i.Stats["miningAmount"] <= 0 {
				t.Errorf("mining drones without a yield: %+v", i)
			}
			if i.Active {
				out[i.TypeID] += i.Quantity
			}
		}
		if want := map[bool]int32{false: hobgoblin, true: miningDrone}[mining]; len(out) != 1 || out[want] != 5 {
			t.Errorf("mining %v: in space %v", mining, out)
		}
	}
}

func TestCheck_NotCounted(t *testing.T) {
	e := withData(t)
	r, err := e.Check(t.Context(), Request{Fit: "[Svipul, x]\nDamage Control II\n\n5MN Abyssal Microwarpdrive\n1MN Afterburner II\n1MN Afterburner II\n\nPrototype Cloaking Device I\n\n\n\nNanite Repair Paste x5\n", Skills: allV()})
	must(t, err)
	if r.Mode == 0 {
		t.Error("no mode")
	}
	var idle, rolls []int
	for n, i := range r.Items {
		if i.Idle {
			idle = append(idle, n)
		}
		if i.NoRolls {
			rolls = append(rolls, n)
		}
	}
	if fmt.Sprint(idle, rolls) != "[2 3 4] [1]" { // one propulsion module runs, and the first is the mutated one
		t.Errorf("idle %v, without rolls %v of %+v", idle, rolls, r.Items)
	}
}

// The engine counts a ship's bonus per level once when the skill isn't listed.
func TestCheck_UntrainedSkill(t *testing.T) {
	const hauler = 3340
	e := withData(t)
	for _, c := range []struct {
		skills map[int32]int
		want   float64
	}{{nil, 42000}, {map[int32]int{hauler: 0}, 42000}, {map[int32]int{hauler: 1}, 46200}, {map[int32]int{hauler: 5}, 63000}} {
		r, err := e.Check(t.Context(), Request{Fit: "[Miasmos, x]\n", Skills: c.skills, ShipStats: []string{"generalMiningHoldCapacity"}})
		must(t, err)
		near(t, fmt.Sprint(c.skills), r.Ship.Stats["generalMiningHoldCapacity"], c.want, 0.01)
	}
}

// What the game's own simulation showed for this fit and these skills on 2026-12-25.
func TestCheck_LikeTheGame(t *testing.T) {
	e := withData(t)
	const fit = "[Miasmos, x]\nInertial Stabilizers II\nInertial Stabilizers II\nInertial Stabilizers II\nInertial Stabilizers II\n\n" +
		"10MN Afterburner II\nMedium Shield Extender I\nMedium Shield Extender I\nMedium Shield Extender I\n\n\n" +
		"[Empty Rig slot]\n[Empty Rig slot]\nMedium Low Friction Nozzle Joints II\n"
	skills := map[int32]int{3327: 4, 3340: 1, 3341: 4, 3342: 1, 3380: 5, 3386: 5, 3392: 4, 3394: 4, 3402: 4, 3411: 5, 3412: 5, 3413: 5, 3416: 3,
		3417: 3, 3418: 4, 3420: 4, 3424: 5, 3425: 4, 3426: 5, 3427: 4, 3428: 4, 3429: 3, 3432: 5, 3435: 2, 3436: 5, 3437: 2, 3438: 5, 3449: 4,
		3450: 4, 3453: 4, 3454: 2, 3455: 4, 3551: 5, 11579: 4, 12486: 1, 22541: 1, 23566: 1, 24241: 5, 26252: 3, 33699: 2}
	want := map[string][2]float64{ // the value and half of the last digit shown
		"ehp": {6961, 1}, "shieldCapacity": {2990, .5}, "armorHP": {766, 1}, "hp": {1140, .5}, "shieldRechargeRate": {531000, 500},
		"maxVelocity": {321.5, .05}, "alignTime": {9.38, .005}, "agility": {.3765, .00005}, "mass": {17975000, 5}, "capacity": {550, .05},
		"cpuOutput": {325, .05}, "cpuLoad": {325 - 216, .05}, "powerOutput": {150, .05}, "powerLoad": {150 - 27.8, .05},
		"capacitorCapacity": {696, .05}, "rechargeRate": {235000, 1000}, "capacitorPeakDelta": {.6, .05}, "capacitorDepletesIn": {-1, 0},
		"maxTargetRange": {58500, 5}, "scanResolution": {65, .5}, "signatureRadius": {301, .5}, "scanMagnetometricStrength": {11, .005}, "maxLockedTargets": {2, 0},
	}
	r, err := e.Check(t.Context(), Request{Fit: fit, Skills: skills, ShipStats: slices.Sorted(maps.Keys(want))})
	must(t, err)
	for name, w := range want {
		near(t, name, r.Ship.Stats[name], w[0], w[1])
	}
}

func byName(t *testing.T, e *Engine) map[string]Type {
	t.Helper()
	all, err := e.Catalog(t.Context())
	must(t, err)
	out := map[string]Type{}
	for _, v := range all {
		out[v.Name] = v
	}
	return out
}

func TestCatalog(t *testing.T) {
	t.Parallel()
	e := withData(t)
	all, err := e.Catalog(t.Context())
	must(t, err)
	fitted := 0
	for _, v := range all {
		if v.Tier == "Abyssal" || !slices.Contains([]int32{7, 8, 18, 32}, v.Category) || (v.Slot == "") != (v.Category == 8) {
			t.Errorf("should not be there: %+v", v)
		}
		if v.Category != 8 {
			fitted++
		}
	}
	if fitted < 4000 {
		t.Errorf("only %d to fit", fitted)
	}
	named := byName(t, e)
	for _, want := range []struct {
		name, group, slot, tier string
		mines                   bool
		skill                   int32
	}{
		{"Mining Laser Upgrade II", "Mining Upgrade", "low", "Tech II", false, 0},
		{"Ice Harvester II", "Strip Miner", "high", "Tech II", true, 16281},
		{"Modulated Strip Miner II", "Frequency Mining Laser", "high", "Tech II", true, 3386},
		{"Hobgoblin II", "Combat Drone", "drone_bay", "Tech II", false, 0},
	} {
		v := named[want.name]
		if v.Group != want.group || v.Slot != want.slot || v.Tier != want.tier || v.Mines != want.mines || want.skill != 0 && !slices.Contains(v.Skills, want.skill) {
			t.Errorf("%s: %+v", want.name, v)
		}
	}
	gun, ammo := named["Light Neutron Blaster II"], named["Antimatter Charge S"]
	if !slices.Contains(gun.Charges, ammo.GroupID) || gun.ChargeSize != 1 || ammo.ChargeSize != 1 || ammo.Damage != 12 || ammo.Volume <= 0 || gun.Capacity < ammo.Volume {
		t.Errorf("gun %+v, ammunition %+v", gun, ammo)
	}
}

func TestCatalog_NoData(t *testing.T) {
	t.Parallel()
	if _, err := open(t, t.TempDir()).Catalog(t.Context()); !errors.Is(err, ErrNoData) {
		t.Errorf("got %v", err)
	}
}

func TestCheck_Try(t *testing.T) {
	t.Parallel()
	e := withData(t)
	named := byName(t, e)
	id := func(name string) int32 {
		v, ok := named[name]
		if !ok {
			t.Fatalf("no %q", name)
		}
		return v.ID
	}
	check := func(fit string, try *Try) (Result, error) {
		return e.Check(t.Context(), Request{Fit: fit, Skills: allV(), Try: try, ItemStats: []string{"miningAmount", "duration"},
			ShipStats: []string{"ehp", "cpuLoad", "powerLoad", "maxVelocity", "damagePerSecondWithoutReload"}})
	}
	const (
		mlu   = "Mining Laser Upgrade II"
		aoede = "'Aoede' Mining Laser Upgrade"
		strip = "[Retriever, x]\n" + mlu + "\n\nStrip Miner I\nStrip Miner I\n"
	)
	for _, c := range []struct {
		name, fit string
		try       Try
		same      string
	}{
		{"add", strip, Try{TypeID: id(mlu)}, "[Retriever, x]\n" + mlu + "\n" + mlu + "\n\nStrip Miner I\nStrip Miner I\n"},
		{"replace", strip, Try{TypeID: id(aoede), Replace: id(mlu)}, strings.Replace(strip, mlu, aoede, 1)},
		{"remove", strip, Try{Replace: id(mlu)}, "[Retriever, x]\n\nStrip Miner I\nStrip Miner I\n"},
		{"drones", "[Vexor, x]\n", Try{TypeID: id("Hobgoblin II"), Quantity: 5}, "[Vexor, x]\n\nHobgoblin II x5\n"},
		{"replace drones", "[Vexor, x]\n\nHobgoblin I x5\n", Try{TypeID: id("Hobgoblin II"), Quantity: 5, Replace: id("Hobgoblin I")}, "[Vexor, x]\n\nHobgoblin II x5\n"},
	} {
		got, err := check(c.fit, &c.try)
		must(t, err)
		want, err := check(c.same, nil)
		must(t, err)
		sum := func(r Result) (s string) {
			var items []string
			for _, i := range r.Items {
				items = append(items, fmt.Sprint(i))
			}
			slices.Sort(items)
			for _, k := range slices.Sorted(maps.Keys(r.Ship.Stats)) { // the order of items changes the last digits
				s += fmt.Sprintf("%s %.6f ", k, r.Ship.Stats[k])
			}
			return fmt.Sprint(s, items, len(r.Violations))
		}
		if sum(got) != sum(want) {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, sum(got), sum(want))
		}
	}

	var unreadable FitError
	if _, err := check(strip, &Try{TypeID: id(mlu), Replace: id(aoede)}); !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "not in the fit") {
		t.Errorf("replaced what isn't there: %v", err)
	}

	r, err := check("[Rifter, x]\n", &Try{TypeID: id("Light Neutron Blaster II"), Charge: id("Antimatter Charge S")})
	must(t, err)
	if len(r.Items) != 1 || r.Items[0].Charge != id("Antimatter Charge S") || r.Items[0].Hardpoint != "turret" || r.Ship.Stats["damagePerSecondWithoutReload"] <= 0 {
		t.Errorf("gun: %+v", r)
	}

	r, err = check("[Vexor, x]\n", &Try{TypeID: id("10MN Afterburner II"), Idle: true})
	must(t, err)
	if len(r.Items) != 1 || r.Items[0].Active || r.Ship.Stats["maxVelocity"] > 300 {
		t.Errorf("idle: %+v", r)
	}

	// The microwarpdrive stands still beside the afterburner, not without it.
	r, err = check("[Vexor, x]\n\n10MN Afterburner II\n50MN Microwarpdrive II\n", &Try{Replace: id("10MN Afterburner II")})
	must(t, err)
	if len(r.Items) != 1 || !r.Items[0].Active {
		t.Errorf("microwarpdrive: %+v", r.Items)
	}
}
