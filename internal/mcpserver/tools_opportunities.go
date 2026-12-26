package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	usualSession  = 2.0    // hours of play a day, when nothing is told
	usualCargo    = 10_000 // m³
	minutesAJump  = 1.5
	tradeFreights = 5 // items named of a load
)

// opportunityKinds are what find_opportunities looks at.
var opportunityKinds = []string{"manufacturing", "trading", "mining", "selling"}

type opportunitiesIn struct {
	Activities string  `json:"activities,omitempty" jsonschema:"which to look at, separated by commas: manufacturing, trading, mining, selling (what I own); default all that can be"`
	Characters string  `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Budget     float64 `json:"budget_isk,omitempty" jsonschema:"most ISK to tie up; default: the wallets less the stored reserve"`
	Hours      float64 `json:"hours_per_day,omitempty" jsonschema:"how long I play a day; default: the stored goal, or 2"`
	System     string  `json:"system,omitempty" jsonschema:"where I live or mine: for jobs and danger; default: the stored home system"`
	From       string  `json:"trade_from,omitempty" jsonschema:"where to buy goods, default Jita"`
	To         string  `json:"trade_to,omitempty" jsonschema:"where to sell them, default Amarr"`
	Cargo      float64 `json:"cargo_m3,omitempty" jsonschema:"what the hauler carries, default 10000"`
	MiningFit  string  `json:"mining_fit,omitempty" jsonschema:"what my characters mine with, for mining: EFT format or the name of a saved fit"`
	Ore        string  `json:"ore,omitempty" jsonschema:"what they mine"`
	Tolerance  string  `json:"risk_tolerance,omitempty" jsonschema:"low, medium or high; default: the stored goal, or medium. Riskier ones rank lower the less is accepted"`
	SortBy     string  `json:"sort_by,omitempty" jsonschema:"score (the default): ISK a day less what the risk takes from it; isk_per_day, isk_per_hour of playing, or return_on_capital"`
	Limit      int     `json:"limit,omitempty" jsonschema:"most rows, default 12, at most 40"`
}

type opportunity struct {
	Kind       string   `json:"kind"`
	What       string   `json:"what"`
	PerDay     float64  `json:"isk_per_day" jsonschema:"expected, with the time and ISK there are"`
	PerHour    *float64 `json:"isk_per_hour_played,omitempty" jsonschema:"absent for what runs by itself"`
	Profit     float64  `json:"profit" jsonschema:"in all, over days"`
	Days       float64  `json:"days" jsonschema:"until the profit is there"`
	Capital    float64  `json:"capital" jsonschema:"ISK it ties up"`
	Return     *float64 `json:"return_on_capital_percent,omitempty" jsonschema:"profit as a share of the capital"`
	Affordable bool     `json:"affordable" jsonschema:"within the budget"`
	Risk       string   `json:"risk" jsonschema:"danger in space: lower, elevated, high, unknown, or none for what never undocks"`
	Market     string   `json:"market_risk,omitempty"`
	Needs      []string `json:"needs,omitempty" jsonschema:"what is missing for it"`
	Details    string   `json:"details"`
	Score      float64  `json:"score" jsonschema:"for the order only"`
}

type opportunitiesOut struct {
	Results     []opportunity `json:"results" jsonschema:"the best first; they compete for the same time, ISK and characters, so their numbers don't add up"`
	Omitted     int           `json:"omitted"`
	Budget      float64       `json:"budget"`
	Hours       float64       `json:"hours_per_day"`
	Skipped     []string      `json:"not_looked_at,omitempty" jsonschema:"kinds left out, and what it takes to have them"`
	Assumptions []string      `json:"assumptions"`
	answered
}

// riskCost is what share of the profit a risk takes, by how much is accepted.
// It is a way to rank, not a forecast of losses.
func riskCost(level, tolerance string) float64 {
	share := map[string]float64{riskLower: .05, riskUnknown: .25, riskElevated: .3, riskHigh: .6}[level]
	return min(1, share*map[string]float64{"low": 1.6, "medium": 1, "high": .4}[tolerance])
}

func (d *deps) findOpportunities(ctx context.Context, in opportunitiesIn) (opportunitiesOut, error) {
	out := opportunitiesOut{Results: []opportunity{}, Assumptions: []string{}}
	g, err := d.goals(ctx)
	if err != nil {
		return out, err
	}
	kinds := opportunityKinds
	if strings.TrimSpace(in.Activities) != "" {
		kinds = nil
		for _, k := range strings.Split(strings.ToLower(in.Activities), ",") {
			if k = strings.TrimSpace(k); k != "" && !slices.Contains(opportunityKinds, k) {
				return out, userErrorf("activities must be of: %s", strings.Join(opportunityKinds, ", "))
			} else if k != "" && !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
	}
	tolerance := cmp.Or(strings.ToLower(strings.TrimSpace(in.Tolerance)), g.Tolerance, "medium")
	sortBy := cmp.Or(strings.ToLower(strings.TrimSpace(in.SortBy)), "score")
	switch _, ok := perRisk[tolerance]; {
	case !ok:
		return out, userError("risk_tolerance must be low, medium or high")
	case !slices.Contains([]string{"score", "isk_per_day", "isk_per_hour", "return_on_capital"}, sortBy):
		return out, userError("sort_by must be score, isk_per_day, isk_per_hour or return_on_capital")
	case !(in.Budget >= 0 && in.Cargo >= 0) || !(in.Hours >= 0 && in.Hours <= 24):
		return out, userError("amounts must not be negative, and hours_per_day at most 24")
	}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	home := cmp.Or(strings.TrimSpace(in.System), g.Home)
	if home != "" {
		p, err := d.systemPlace(ctx, home)
		if err != nil {
			return out, err
		}
		home = p.sysName
	}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "wallet")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	if out.Budget = in.Budget; in.Budget == 0 {
		for _, c := range chars {
			w, err := storedDoc[float64](ctx, d, c.ID, "wallet")
			if err != nil {
				return out, err
			}
			out.Budget += w
		}
		out.Budget = isk(max(out.Budget-g.Reserve, 0))
	}
	out.Hours = cmp.Or(in.Hours, math.Round(g.HoursPerWeek/7*10)/10, usualSession)
	if in.Hours == 0 && g.HoursPerWeek == 0 {
		out.Assumptions = append(out.Assumptions, fmt.Sprintf("%g hours of play a day; give hours_per_day or store hours_per_week with set_goals", usualSession))
	}
	in.System, in.Cargo, in.To = home, cmp.Or(in.Cargo, usualCargo), cmp.Or(strings.TrimSpace(in.To), "Amarr")

	// Each part is a tool of its own, and they wait for EVE; so all at once.
	type part struct {
		found   []opportunity
		assumed []string
		notes   []string
		err     error
	}
	parts := make([]part, len(kinds))
	var all sync.WaitGroup
	for i, k := range kinds {
		all.Go(func() {
			p := &parts[i]
			switch k {
			case "manufacturing":
				p.found, p.assumed, p.notes, p.err = d.makingOnes(ctx, in)
			case "trading":
				p.found, p.assumed, p.notes, p.err = d.tradingOnes(ctx, in, out.Budget, tolerance)
			case "mining":
				p.found, p.assumed, p.notes, p.err = d.miningOnes(ctx, in, out.Hours)
			case "selling":
				p.found, p.assumed, p.notes, p.err = d.sellingOnes(ctx, in)
			}
		})
	}
	all.Wait()
	for i, p := range parts {
		var ue userError
		if errors.As(p.err, &ue) {
			out.Skipped = append(out.Skipped, kinds[i]+": "+ue.Error())
			continue
		} else if p.err != nil {
			return out, p.err
		}
		for _, n := range p.notes {
			if !slices.Contains(out.Notes, n) {
				out.Notes = append(out.Notes, n)
			}
		}
		if len(p.found) == 0 {
			out.Skipped = append(out.Skipped, kinds[i]+": nothing that earns something was found")
			continue
		}
		for _, a := range p.assumed {
			out.Assumptions = append(out.Assumptions, kinds[i]+": "+a)
		}
		out.Results = append(out.Results, p.found...)
	}
	for i := range out.Results {
		o := &out.Results[i]
		o.PerDay, o.Profit, o.Capital, o.Affordable = isk(o.PerDay), isk(o.Profit), isk(o.Capital), o.Capital <= out.Budget
		if o.Capital > 0 {
			o.Return = percent(o.Profit / o.Capital)
		}
		o.Score = o.PerDay * (1 - riskCost(o.Risk, tolerance))
		if !o.Affordable { // it can only be done in part
			o.Score *= out.Budget / o.Capital
		}
		if len(o.Needs) > 0 {
			o.Score /= 2
		}
		o.Score = isk(o.Score)
	}
	by := func(o opportunity) float64 {
		switch sortBy {
		case "isk_per_day":
			return o.PerDay
		case "isk_per_hour":
			return deref(o.PerHour)
		case "return_on_capital":
			return deref(o.Return)
		}
		return o.Score
	}
	slices.SortStableFunc(out.Results, func(a, b opportunity) int { return cmp.Or(cmp.Compare(by(b), by(a)), cmp.Compare(a.What, b.What)) })
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 12, 40))
	out.Assumptions = append(out.Assumptions, fmt.Sprintf("score: ISK a day, less a share for the danger at %s risk tolerance, in proportion when it costs more than the budget, and half when something is missing; this server's own way to rank", tolerance))
	out.note("%s", notSafe)
	return out, nil
}

// makingOnes are the best products to manufacture.
func (d *deps) makingOnes(ctx context.Context, in opportunitiesIn) (found []opportunity, assumed, notes []string, err error) {
	r, err := d.findManufacturing(ctx, findIn{Characters: in.Characters, Trained: true, Limit: 8, costsIn: costsIn{System: in.System}})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, x := range r.Results {
		// What a day's jobs cost is back when their products are sold, after about a week.
		made := min(float64(x.SlotsUsed)*x.PerSlotDay, x.Sellable)
		o := opportunity{Kind: "manufacturing", What: "make " + x.Item, PerDay: x.Month / monthDays, Profit: x.Month, Days: monthDays, Risk: "none",
			Capital: (x.Materials+x.JobCost+x.Hauling)/float64(x.Quantity)*made*sellingDays + x.BlueprintPrice*float64(x.SlotsUsed),
			Details: fmt.Sprintf("%d slots, about %.0f a day, margin %.1f%%; runs by itself but for starting and delivering jobs", x.SlotsUsed, made, x.MarginPercent)}
		if x.Payback != nil {
			o.Details += fmt.Sprintf("; the profit pays for %d blueprints, one for each slot, after %.0f days", x.SlotsUsed, x.paybackOfAll())
		}
		if x.Blueprint != "owned" {
			o.Needs = append(o.Needs, "the blueprint: "+x.Blueprint)
		}
		if x.Trend != nil && *x.Trend < -10 {
			o.Market = fmt.Sprintf("its price fell by %.0f%% in 30 days", -*x.Trend)
		}
		found = append(found, o)
	}
	return found, append([]string{"capital is a week of materials and job costs, and where the blueprint has to be bought, one for each slot; hauling is not counted"}, r.Assumptions...), r.Notes, nil
}

// tradingOnes is one full load of the goods that earn the most for their room.
func (d *deps) tradingOnes(ctx context.Context, in opportunitiesIn, budget float64, tolerance string) (found []opportunity, assumed, notes []string, err error) {
	r, err := d.findArbitrage(ctx, arbitrageIn{From: in.From, To: in.To, Characters: in.Characters, Cargo: in.Cargo, Budget: budget, MinMargin: 5, Limit: 50})
	if err != nil {
		return nil, nil, nil, err
	}
	rows := slices.DeleteFunc(slices.Clone(r.Results), func(x arbitrageRow) bool { return x.M3 <= 0 || x.Cost <= 0 })
	// The room and the ISK are both short; what takes the least of the scarcer
	// one for its profit goes first.
	use := func(x arbitrageRow) float64 {
		u := x.M3 / in.Cargo
		if budget > 0 {
			u = max(u, x.Cost/budget)
		}
		return x.Profit / max(u, 1e-9)
	}
	slices.SortStableFunc(rows, func(a, b arbitrageRow) int { return cmp.Compare(use(b), use(a)) })
	room, left := in.Cargo, budget
	var o opportunity
	var names []string
	items := 0
	for _, x := range rows {
		share := min(1, room/x.M3, left/x.Cost)
		n := math.Floor(float64(x.Quantity) * share)
		if n < 1 {
			continue
		}
		share = n / float64(x.Quantity)
		room, left = room-x.M3*share, left-x.Cost*share
		o.Profit, o.Capital = o.Profit+x.Profit*share, o.Capital+x.Cost*share
		if items++; len(names) < tradeFreights {
			names = append(names, fmt.Sprintf("%.0f %s", n, x.Item))
		}
	}
	if items == 0 {
		return nil, nil, r.Notes, nil
	}
	o.Kind, o.What = "trading", fmt.Sprintf("haul goods from %s to %s", r.From.Name, r.To.Name)
	o.Days, o.PerDay = sellingDays, o.Profit/sellingDays
	o.Details = fmt.Sprintf("one load of %.0f m3: %s", in.Cargo-room, strings.Join(names, ", "))
	if items > len(names) {
		o.Details += fmt.Sprintf(" and %d more; find_arbitrage has them all", items-len(names))
	}
	o.Risk, notes = riskUnknown, r.Notes
	if r.From.System != "" && r.To.System != "" {
		way, err := d.compareRoutes(ctx, compareRoutesIn{From: r.From.System, To: r.To.System, Activity: hauling, Tolerance: tolerance})
		var ue userError
		if err != nil && !errors.As(err, &ue) {
			return nil, nil, nil, err
		}
		if err == nil {
			i := slices.IndexFunc(way.Routes, func(w wayOut) bool { return slices.Contains(w.Kinds, "lowest_risk") })
			w := way.Routes[i]
			o.Risk = worst(w, way.Risks)
			hour := isk(o.Profit / (float64(w.Jumps)*minutesAJump/60 + .25))
			o.PerHour = &hour
			o.Details += fmt.Sprintf("; %d jumps on the least risky way", w.Jumps)
			if len(w.Worst) > 0 {
				o.Details += ", past " + strings.Join(w.Worst[:min(3, len(w.Worst))], ", ")
			}
			for _, n := range way.Notes {
				if n != notSafe && n != howScored {
					notes = append(notes, n)
				}
			}
		}
	}
	return []opportunity{o}, append([]string{fmt.Sprintf("one load within %d days, %g minutes a jump one way, and a quarter of an hour for trading", sellingDays, minutesAJump)}, r.Assumptions...), notes, nil
}

// worst is the highest risk on a way without its start; one that is not known
// goes before a lower one.
func worst(w wayOut, risks map[string]riskOut) string {
	order := []string{riskLower, riskUnknown, riskElevated, riskHigh}
	top := 0
	for _, s := range w.Route[1:] {
		top = max(top, slices.Index(order, risks[s].Level))
	}
	return order[top]
}

func (d *deps) miningOnes(ctx context.Context, in opportunitiesIn, hours float64) (found []opportunity, assumed, notes []string, err error) {
	if strings.TrimSpace(in.MiningFit) == "" || strings.TrimSpace(in.Ore) == "" {
		return nil, nil, nil, userError("give mining_fit and ore")
	}
	r, err := d.planMiningFleet(ctx, miningFleetIn{Fit: in.MiningFit, Characters: in.Characters, Ore: in.Ore, Hours: hours})
	if err != nil {
		return nil, nil, nil, err
	}
	if r.Fleet.PracticalV == nil || *r.Fleet.PracticalV <= 0 {
		return nil, nil, r.Notes, nil
	}
	n := 0
	for _, m := range r.Miners {
		if m.Counted {
			n++
		}
	}
	o := opportunity{Kind: "mining", What: fmt.Sprintf("mine %s with %d characters", r.Ore.Name, n), PerHour: r.Fleet.PracticalV, PerDay: *r.Fleet.PracticalV * hours, Profit: *r.Fleet.PracticalV * hours, Days: 1, Risk: riskUnknown,
		Details: fmt.Sprintf("%.0f m3 an hour, sold %s", r.Fleet.Practical, r.Ore.Sold)}
	notes = r.Notes
	if in.System != "" {
		y, ok, err := d.ref.SystemByName(ctx, in.System)
		if err != nil {
			return nil, nil, nil, err
		}
		if ok {
			a := d.lookAt(ctx, []int64{y.ID}, func(f string, args ...any) { notes = append(notes, fmt.Sprintf(f, args...)) }).assess(y, mining, d.now())
			o.Risk = a.Level
			o.Details += fmt.Sprintf("; in %s", security.Sanitize(y.Name))
		}
	} else {
		notes = append(notes, "give system, or store a home system, to have the danger where you mine")
	}
	return []opportunity{o}, r.Assumptions, notes, nil
}

// sellingOnes is what lies about and could be sold at once.
func (d *deps) sellingOnes(ctx context.Context, in opportunitiesIn) (found []opportunity, assumed, notes []string, err error) {
	r, err := d.reviewAssets(ctx, reviewAssetsIn{Characters: in.Characters, Limit: 50})
	if err != nil {
		return nil, nil, nil, err
	}
	var sum float64
	var names []string
	for _, s := range r.Sell {
		if strings.HasPrefix(s.Advice, "sell at once") {
			if sum += s.Now; len(names) < tradeFreights {
				names = append(names, s.Item)
			}
		}
	}
	if sum == 0 {
		return nil, nil, r.Notes, nil
	}
	return []opportunity{{Kind: "selling", What: "sell loose goods to buy orders in Jita", PerDay: sum / monthDays, Profit: sum, Days: 1, Risk: riskUnknown,
			Details: "such as " + strings.Join(names, ", ") + "; review_assets has the list"}},
		[]string{"this turns goods into ISK once and is no new wealth, so ISK a day is a thirtieth of it; the way to Jita is not looked at"}, r.Notes, nil
}
