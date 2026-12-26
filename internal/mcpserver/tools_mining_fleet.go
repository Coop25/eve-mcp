package mcpserver

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	usualActive = 90 // percent of the time that miners really mine
	maxMiners   = 50
	// EVE's number of the burst effect that shortens mining cycles.
	buffMiningCycle = 24
)

// askBurst are the engine's names of what a command burst gives, as pairs of
// which effect and how strong.
var askBurst = [][2]string{{"warfareBuff1ID", "warfareBuff1Value"}, {"warfareBuff2ID", "warfareBuff2Value"}, {"warfareBuff3ID", "warfareBuff3Value"}, {"warfareBuff4ID", "warfareBuff4Value"}}

type miningFleetIn struct {
	Fit         string  `json:"fit" jsonschema:"what most of them fly: a fit in EFT format with crystals and drones, or the name of a saved one"`
	Characters  string  `json:"characters,omitempty" jsonschema:"who flies it: a character name, an account label, or all (the default) but those named below"`
	SecondFit   string  `json:"second_fit,omitempty" jsonschema:"what others in the fleet fly"`
	Second      string  `json:"second_characters,omitempty" jsonschema:"who flies the second fit: a character name or an account label"`
	BoosterFit  string  `json:"booster_fit,omitempty" jsonschema:"fit of the ship that gives command bursts, with the burst charges loaded"`
	Booster     string  `json:"booster,omitempty" jsonschema:"the character who flies it"`
	CompareWith string  `json:"compare_with,omitempty" jsonschema:"another fit to try in place of the first one, for the same characters"`
	AllSkillsV  bool    `json:"all_skills_5,omitempty" jsonschema:"calculate for pilots with every skill at 5 instead of my characters; needs pilots"`
	Pilots      int     `json:"pilots,omitempty" jsonschema:"with all_skills_5: how many fly the first fit"`
	Ore         string  `json:"ore,omitempty" jsonschema:"what is mined: an ore, ice or gas by name, to get ISK an hour"`
	Active      float64 `json:"active_percent,omitempty" jsonschema:"how much of the time they really mine, default 90"`
	Trip        float64 `json:"trip_minutes,omitempty" jsonschema:"minutes each miner is away to unload a full hold; leave it out when somebody else takes the ore"`
	Belt        float64 `json:"belt_m3,omitempty" jsonschema:"how much there is to mine, to get how long it lasts"`
	Hours       float64 `json:"hours,omitempty" jsonschema:"how long they mine, to get what that yields"`
	More        int     `json:"more_ships,omitempty" jsonschema:"also work out what so many more ships of the first fit would add"`
}

type minerOut struct {
	Character string   `json:"character"`
	Ship      string   `json:"ship"`
	Role      string   `json:"role,omitempty"`
	Counted   bool     `json:"counted" jsonschema:"false when the character can't fly the fit; it is then in no total"`
	Problems  []string `json:"problems,omitempty"`
	Alone     float64  `json:"m3_per_hour_without_boosts"`
	Boosted   float64  `json:"m3_per_hour" jsonschema:"in theory, with boosts, mining all the time"`
	Practical float64  `json:"practical_m3_per_hour" jsonschema:"with the time that is lost and the trips to unload"`
	Fill      float64  `json:"minutes_to_fill_hold,omitempty"`
	Best      float64  `json:"m3_per_hour_all_skills_5,omitempty" jsonschema:"the same with every skill at 5"`
}

type fleetYield struct {
	Theoretical float64  `json:"m3_per_hour" jsonschema:"in theory"`
	Practical   float64  `json:"practical_m3_per_hour"`
	Value       *float64 `json:"isk_per_hour,omitempty" jsonschema:"in theory"`
	PracticalV  *float64 `json:"practical_isk_per_hour,omitempty"`
}

type oreOut struct {
	Name       string  `json:"name"`
	VolumeM3   float64 `json:"m3_each"`
	Buy        float64 `json:"jita_buy,omitempty" jsonschema:"for one, uncompressed"`
	Compressed float64 `json:"compressed_jita_buy,omitempty" jsonschema:"for one, compressed"`
	PerM3      float64 `json:"isk_per_m3_mined" jsonschema:"at the better of the two"`
	Sold       string  `json:"sold_as"`
	Wanted     int64   `json:"buy_wanted" jsonschema:"how many buy orders in Jita 4-4 still want"`
	AsOf       string  `json:"prices_from,omitempty"`
}

type addShipsOut struct {
	Ships    int      `json:"ships"`
	Gain     float64  `json:"practical_m3_per_hour"`
	GainISK  *float64 `json:"practical_isk_per_hour,omitempty"`
	Cost     float64  `json:"ships_and_fits_cost,omitempty" jsonschema:"at average prices, without skills, implants and Omega"`
	Payback  *float64 `json:"hours_to_pay_back,omitempty"`
	Unpriced []string `json:"without_price,omitempty"`
}

type miningCompare struct {
	Fleet   fleetYield   `json:"fleet"`
	Miners  []minerOut   `json:"miners"`
	Change  float64      `json:"practical_m3_per_hour_change"`
	Upgrade *addShipsOut `json:"switching,omitempty" jsonschema:"what it takes to fly the other fit: its whole price, without what the old ships bring"`
}

type miningFleetOut struct {
	Fleet       fleetYield     `json:"fleet"`
	Miners      []minerOut     `json:"miners"`
	Boost       float64        `json:"mining_cycle_change_percent,omitempty" jsonschema:"by command bursts; negative is faster"`
	Ore         *oreOut        `json:"ore,omitempty"`
	Compared    *miningCompare `json:"compared_fit,omitempty"`
	More        *addShipsOut   `json:"more_ships,omitempty"`
	BeltHours   *float64       `json:"hours_until_belt_is_empty,omitempty" jsonschema:"at the practical yield"`
	Session     *sessionOut    `json:"session,omitempty"`
	Bottlenecks []string       `json:"what_limits_it"`
	Assumptions []string       `json:"assumptions"`
	answered
}

type sessionOut struct {
	Hours  float64  `json:"hours"`
	Volume float64  `json:"m3"`
	Value  *float64 `json:"isk,omitempty"`
}

// perHour is what a fit mines in m³, with cycles changed by so many percent.
// Bursts don't reach drones.
func perHour(r dogma.Result, change float64) (hour float64) {
	for _, i := range r.Items {
		if i.Active && i.Stats[mined] > 0 && i.Stats[cycle] > 0 {
			took := i.Stats[cycle]
			if i.Slot == "high" {
				took *= 1 + change/100
			}
			hour += i.Stats[mined] / took * 3_600_000 * float64(i.Quantity)
		}
	}
	return hour
}

// burst is by how many percent a fit's command bursts change mining cycles.
// others is whether it has bursts whose effect is not counted.
func burst(r dogma.Result) (change float64, others bool) {
	for _, i := range r.Items {
		for _, b := range askBurst {
			switch id := i.Stats[b[0]]; {
			case id == 0 || !i.Active || i.Charge == 0:
			case id == buffMiningCycle:
				change = min(change, i.Stats[b[1]]) // only the strongest counts
			default:
				others = true
			}
		}
	}
	return max(change, -90), others
}

// oreHold is where what is mined goes.
func oreHold(stats map[string]float64) (m3 float64) {
	for _, k := range []string{"mining_hold_m3", "asteroid_hold_m3", "gas_hold_m3", "ice_hold_m3"} {
		m3 = max(m3, stats[k])
	}
	if m3 == 0 {
		return stats["cargo_m3"]
	}
	return m3
}

// miner is a pilot with the fit flown.
type miner struct {
	fitPilot
	text, role string
	out        minerOut
	hold       float64
}

func (d *deps) planMiningFleet(ctx context.Context, in miningFleetIn) (miningFleetOut, error) {
	out := miningFleetOut{Miners: []minerOut{}, Bottlenecks: []string{}, Assumptions: []string{miningAssumption}}
	active := in.Active
	if active == 0 {
		active = usualActive
		out.Assumptions = append(out.Assumptions, fmt.Sprintf("%d%% of the time is spent mining; the rest goes to locking, moving and pauses. Give active_percent for your own number", usualActive))
	}
	switch {
	case d.fits == nil:
		return out, noShipData
	case strings.TrimSpace(in.Fit) == "":
		return out, userError("fit is empty; give a fit in EFT format or the name of a saved one")
	case !(active > 0 && active <= 100):
		return out, userError("active_percent must be from 1 to 100")
	case !(in.Trip >= 0 && in.Belt >= 0 && in.Hours >= 0) || in.More < 0 || in.More > maxMiners:
		return out, userErrorf("amounts must not be negative, and more_ships at most %d", maxMiners)
	case (in.SecondFit == "") != (in.Second == "") || in.BoosterFit == "" && in.Booster != "" || in.BoosterFit != "" && in.Booster == "" && !in.AllSkillsV:
		return out, userError("second_fit goes with second_characters, and booster_fit with booster")
	case in.AllSkillsV && (in.Pilots < 1 || in.Pilots > maxMiners || in.SecondFit != ""):
		return out, userErrorf("with all_skills_5, give pilots from 1 to %d and no second fit", maxMiners)
	}
	miners, err := d.miners(ctx, in, &out)
	if err != nil {
		return out, err
	}
	perM3, err := d.oreWorth(ctx, in, &out)
	if err != nil {
		return out, err
	}

	// The booster comes first: the others' cycles depend on it.
	boost := 0.0
	for i := range miners {
		if m := &miners[i]; m.role == "booster" {
			others := false
			if boost, others, err = d.boosts(ctx, m); err != nil {
				return out, err
			}
			if boost == 0 {
				out.note("the booster's fit gives no burst that shortens mining cycles: it needs a Mining Foreman Burst with Mining Laser Optimization charges loaded")
			}
			if others {
				out.note("the booster's other bursts, such as those for range, residue or crystals, are not in the numbers")
			}
		}
	}
	out.Boost = round2(boost)
	if boost < 0 {
		out.Assumptions = append(out.Assumptions, "everybody is in range of the booster all the time; bursts do nothing for drones")
	}
	fleet := func(list []miner) (y fleetYield, rows []minerOut, err error) {
		for i := range list {
			m := &list[i]
			if err := d.mine(ctx, m, boost, active, in.Trip); err != nil {
				return y, nil, err
			}
			if m.out.Counted {
				y.Theoretical += m.out.Boosted
				y.Practical += m.out.Practical
			}
			rows = append(rows, m.out)
		}
		y.Theoretical, y.Practical = round2(y.Theoretical), round2(y.Practical)
		if perM3 > 0 {
			t, p := isk(y.Theoretical*perM3), isk(y.Practical*perM3)
			y.Value, y.PracticalV = &t, &p
		}
		return y, rows, nil
	}
	if out.Fleet, out.Miners, err = fleet(miners); err != nil {
		return out, err
	}

	paid := func(ships int, text string, gain float64) (*addShipsOut, error) {
		a := &addShipsOut{Ships: ships, Gain: round2(gain)}
		one, missing, err := d.fitCost(ctx, text)
		if err != nil {
			return nil, err
		}
		a.Cost, a.Unpriced = isk(one*float64(ships)), missing
		if perM3 > 0 {
			v := isk(gain * perM3)
			a.GainISK = &v
			if v > 0 && a.Cost > 0 {
				h := math.Round(a.Cost/v*10) / 10
				a.Payback = &h
			}
		}
		return a, nil
	}
	first := func(list []miner) (ships int, practical float64) {
		for _, m := range list {
			if m.role == "" && m.out.Counted {
				ships, practical = ships+1, practical+m.out.Practical
			}
		}
		return ships, practical
	}
	if in.CompareWith != "" {
		text, err := d.fitText(ctx, in.CompareWith)
		if err != nil {
			return out, err
		}
		others := slices.Clone(miners)
		for i := range others {
			if others[i].role == "" {
				others[i].text = text
			}
		}
		c := &miningCompare{}
		if c.Fleet, c.Miners, err = fleet(others); err != nil {
			return out, err
		}
		c.Change = round2(c.Fleet.Practical - out.Fleet.Practical)
		if ships, _ := first(others); ships > 0 {
			if c.Upgrade, err = paid(ships, text, c.Change); err != nil {
				return out, err
			}
		}
		out.Compared = c
	}
	if in.More > 0 {
		if ships, practical := first(miners); ships > 0 {
			if out.More, err = paid(in.More, miners[0].text, practical/float64(ships)*float64(in.More)); err != nil {
				return out, err
			}
			out.Assumptions = append(out.Assumptions, "more ships mine as much as yours of the first fit do on average, which takes characters trained as well; plan_finances tells what more accounts cost")
		}
	}
	if in.Belt > 0 && out.Fleet.Practical > 0 {
		h := round2(in.Belt / out.Fleet.Practical)
		out.BeltHours = &h
	}
	if in.Hours > 0 {
		s := &sessionOut{Hours: in.Hours, Volume: round2(out.Fleet.Practical * in.Hours)}
		if in.Belt > 0 {
			s.Volume = min(s.Volume, in.Belt)
		}
		if perM3 > 0 {
			v := isk(s.Volume * perM3)
			s.Value = &v
			if out.Ore.Wanted > 0 && s.Volume/out.Ore.VolumeM3 > float64(out.Ore.Wanted) {
				out.note("Jita's buy orders want only %d of it, fewer than that session yields; the rest sells for less or has to wait", out.Ore.Wanted)
			}
		}
		out.Session = s
	}
	out.Bottlenecks = slowedBy(miners, boost, in)
	return out, nil
}

// miners are the pilots of a fleet and what each flies, the first fit first.
func (d *deps) miners(ctx context.Context, in miningFleetIn, out *miningFleetOut) (all []miner, err error) {
	out.DataAsOf = never
	taken := map[string]string{}
	group := func(role, fit, who string) (list []miner, err error) {
		text, err := d.fitText(ctx, fit)
		if err != nil {
			return nil, err
		}
		pilots, asOf, notes, err := d.fitPilots(ctx, who, in.AllSkillsV)
		if err != nil {
			return nil, err
		}
		if out.DataAsOf == never || asOf < out.DataAsOf {
			out.DataAsOf = asOf
		}
		for _, n := range notes {
			out.note("%s", n)
		}
		if in.AllSkillsV && role == "" {
			pilots = slices.Repeat(pilots, in.Pilots)
		}
		for _, p := range pilots {
			if other, ok := taken[p.name]; ok && !in.AllSkillsV {
				if role == "" {
					continue // all but those named for something else
				}
				return nil, userErrorf("%s can't be both %s and %s", p.name, other, role)
			}
			taken[p.name] = role
			list = append(list, miner{fitPilot: p, text: text, role: role})
		}
		return list, nil
	}
	var rest []miner
	if in.BoosterFit != "" {
		if !in.AllSkillsV {
			c, err := d.resolveOne(ctx, in.Booster)
			if err != nil {
				return nil, err
			}
			in.Booster = c.Name
		}
		list, err := group("booster", in.BoosterFit, in.Booster)
		if err != nil {
			return nil, err
		}
		rest = append(rest, list...)
	}
	if in.SecondFit != "" {
		list, err := group("second fit", in.SecondFit, in.Second)
		if err != nil {
			return nil, err
		}
		rest = append(rest, list...)
	}
	if all, err = group("", in.Fit, in.Characters); err != nil {
		return nil, err
	}
	if all = append(all, rest...); len(all) == 0 {
		return nil, userError("nobody is left to fly the first fit")
	}
	return all, nil
}

func (d *deps) boosts(ctx context.Context, m *miner) (float64, bool, error) {
	var ask []string
	for _, b := range askBurst {
		ask = append(ask, b[0], b[1])
	}
	r, _, err := d.calculated(ctx, dogma.Request{Fit: m.text, Skills: m.skills, Implants: m.implants, ItemStats: ask})
	if err != nil {
		return 0, false, err
	}
	if wrong, missing := problems(r, func(int32) string { return "" }); len(wrong)+len(missing) > 0 {
		return 0, false, nil // it can't be flown like this, which mine reports
	}
	change, others := burst(r)
	return change, others, nil
}

// mine works out what a miner gets.
func (d *deps) mine(ctx context.Context, m *miner, boost, active, trip float64) error {
	ask := dogma.Request{Fit: m.text, Skills: m.skills, Implants: m.implants, ShipStats: askShip, ItemStats: askItem}
	r, mining, err := d.calculated(ctx, ask)
	if err != nil {
		return err
	}
	ids := []int32{r.Ship.TypeID}
	for _, i := range r.Items {
		ids = append(ids, i.TypeID)
	}
	for _, v := range r.Violations {
		ids = append(ids, v.Rule.TypeID)
	}
	typeName, err := typeNames(ctx, d.ref, ids, func(id int32) int32 { return id })
	if err != nil {
		return err
	}
	o := minerOut{Character: m.name, Ship: typeName(r.Ship.TypeID), Role: m.role}
	wrong, missing := problems(r, typeName)
	o.Problems = wrong
	for _, s := range missing {
		o.Problems = append(o.Problems, fmt.Sprintf("needs %s %d", s.Skill, s.Need))
	}
	o.Counted = len(o.Problems) == 0
	for _, n := range unloaded(r, typeName) {
		o.Problems = append(o.Problems, n+" has no charge or crystal loaded")
	}
	if m.role == "booster" {
		boost = 0 // it is not known to reach itself
	}
	hour := perHour(mining, boost)
	o.Alone, o.Boosted = round2(perHour(mining, 0)), round2(hour)
	practical := hour * active / 100
	m.hold = oreHold(statsOf(r, mining))
	if practical > 0 && m.hold > 0 {
		fill := m.hold / practical * 60
		o.Fill = round2(fill)
		practical *= fill / (fill + trip)
	}
	o.Practical = round2(practical)
	if m.name != allSkills {
		known, err := d.ref.RefSkills(ctx)
		if err != nil {
			return err
		}
		ask.Skills = map[int32]int{}
		for id := range known {
			ask.Skills[id] = 5
		}
		_, best, err := d.calculated(ctx, ask)
		if err != nil {
			return err
		}
		o.Best = round2(perHour(best, boost))
	}
	m.out = o
	return nil
}

// What can be mined: ore, moon ore and ice are asteroids to EVE, gas is not.
const (
	categoryAsteroid      = 25
	groupHarvestableCloud = 711
)

// oreWorth is what a mined m³ sells for, 0 when that is not known.
func (d *deps) oreWorth(ctx context.Context, in miningFleetIn, out *miningFleetOut) (float64, error) {
	name := strings.TrimSpace(in.Ore)
	if name == "" {
		out.note("give ore to get ISK an hour")
		return 0, nil
	}
	const small = "compressed "
	if len(name) > len(small) && strings.EqualFold(name[:len(small)], small) {
		name = strings.TrimSpace(name[len(small):])
	}
	t, ok, err := d.ref.TypeByName(ctx, name)
	if err != nil {
		return 0, err
	}
	if !ok || t.Volume <= 0 || t.CategoryID != categoryAsteroid && t.GroupID != groupHarvestableCloud || contains(t.Name, "compressed") {
		return 0, userErrorf("there is no ore, ice or gas called %q", security.Sanitize(name))
	}
	packed, has, err := d.ref.TypeByName(ctx, "Compressed "+t.Name)
	if err != nil {
		return 0, err
	}
	ids := []int32{t.ID}
	if has {
		ids = append(ids, packed.ID)
	}
	books := d.booksAt(ctx, jitaHub(), ids, &out.answered)
	quote := func(id int32) market.Quote { return books[id].Quote() }
	q := quote(t.ID)
	o := &oreOut{Name: security.Sanitize(t.Name), VolumeM3: t.Volume, Buy: q.Buy, Sold: "ore as it is", Wanted: q.BuyVolume, AsOf: optionalTime(books[t.ID].Updated)}
	best := q.Buy
	out.Assumptions = append(out.Assumptions, "the fit is one for this ore, ice or gas: whether its lasers or harvesters can mine it is not checked")
	if has {
		if c := quote(packed.ID); c.Buy > 0 {
			if o.Compressed = c.Buy; c.Buy > best {
				best, o.Sold, o.Wanted, o.AsOf = c.Buy, "compressed", c.BuyVolume, optionalTime(books[packed.ID].Updated)
				out.Assumptions = append(out.Assumptions, "one unit compresses into one compressed unit; somebody has to be there who can compress")
			}
		}
	}
	o.PerM3 = isk(best / t.Volume)
	out.Ore = o
	if best == 0 {
		out.note("nobody in Jita 4-4 buys %s, so there is no ISK an hour", o.Name)
	} else {
		out.Assumptions = append(out.Assumptions, "ISK is at Jita's highest buy order, before sales tax and without the way there; use blueprint_profits or get_prices for what reprocessing or other places bring")
	}
	return best / t.Volume, nil
}

// fitCost is a fit's price at EVE's averages, hull, modules, drones and charges.
func (d *deps) fitCost(ctx context.Context, text string) (total float64, unpriced []string, err error) {
	fit, _ := skilltrain.ParseEFT(text)
	prices := d.averages(ctx)
	add := func(name string, n int) error {
		var t store.RefType
		var ok bool
		if t, ok, err = d.ref.TypeByName(ctx, name); err != nil {
			return err
		}
		if p := prices[t.ID]; ok && p > 0 {
			total += p * float64(max(n, 1))
		} else if s := security.Sanitize(name); !slices.Contains(unpriced, s) {
			unpriced = append(unpriced, s)
		}
		return nil
	}
	if err := add(fit.Ship, 1); err != nil {
		return 0, nil, err
	}
	for _, i := range fit.Items {
		if err := add(i.Name, i.Qty); err != nil {
			return 0, nil, err
		}
	}
	return total, unpriced, nil
}

// slowedBy says what holds a fleet back, the biggest first.
func slowedBy(miners []miner, boost float64, in miningFleetIn) []string {
	type limit struct {
		lost float64 // m³ an hour
		text string
	}
	var all []limit
	var now, best, away float64
	fastest := 0.0
	for _, m := range miners {
		if !m.out.Counted {
			all = append(all, limit{math.MaxFloat64, m.out.Character + " can't fly the fit and is not counted"})
			continue
		}
		now, best = now+m.out.Boosted, best+max(m.out.Best, m.out.Boosted)
		if m.out.Fill > 0 {
			away += m.out.Practical / m.out.Fill * in.Trip
			if fastest == 0 || m.out.Fill < fastest {
				fastest = m.out.Fill
			}
		}
	}
	if lost := best - now; lost > now*.02 {
		all = append(all, limit{lost, fmt.Sprintf("skills: with all at 5 the fleet would mine %.0f%% more; rank_skills tells what to train first", lost/now*100)})
	}
	if away > 0 {
		all = append(all, limit{away, fmt.Sprintf("trips to unload cost about %.0f m³ an hour; a hauler or a ship with a fleet hangar would save most of that", away)})
	}
	if boost == 0 && now > 0 && len(miners) > 1 {
		all = append(all, limit{now * .2, "nobody gives a boost that shortens mining cycles; try it with booster_fit and booster"})
	}
	if fastest > 0 && fastest < 10 {
		all = append(all, limit{now * .05, fmt.Sprintf("the fastest hold is full after %.0f minutes, so somebody has to empty it often", fastest)})
	}
	slices.SortStableFunc(all, func(a, b limit) int {
		switch {
		case a.lost > b.lost:
			return -1
		case a.lost < b.lost:
			return 1
		}
		return 0
	})
	out := []string{}
	for _, l := range all {
		out = append(out, l.text)
	}
	return out
}
