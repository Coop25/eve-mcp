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
	"sync/atomic"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	usualSession  = 2.0    // hours of play a day, when nothing is told
	usualCargo    = 10_000 // m³
	minutesAJump  = 1.5
	tradeFreights = 5 // items named of a load
)

// opportunityKinds are what find_opportunities looks at.
var opportunityKinds = []string{manufacturing, reactions, "trading", mining, "selling"}

// What became of a kind. That nothing earns is only said when all answered.
const (
	kindOK      = "ok"
	kindPartly  = "partly"
	kindNothing = "nothing_profitable"
	kindLimited = "limit_reached"
	kindUnable  = "not_able"
	kindInput   = "needs_input"
	kindMissing = "missing_data"
	kindLate    = "timed_out"
	kindFailed  = "failed"
)

type opportunitiesIn struct {
	Activities string  `json:"activities,omitempty" jsonschema:"which to look at, separated by commas: manufacturing, reactions, trading, mining (also ice and gas), selling (what I own); default all"`
	Characters string  `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Budget     float64 `json:"budget_isk,omitempty" jsonschema:"most ISK to tie up; default: the wallets less the stored reserve"`
	Hours      float64 `json:"hours_per_day,omitempty" jsonschema:"how long I play a day; default: the stored goal, or 2"`
	System     string  `json:"system,omitempty" jsonschema:"where I live or mine: for jobs and danger; default: the stored home system"`
	Filter     string  `json:"filter,omitempty" jsonschema:"for manufacturing and reactions, only products of a kind: ships, modules, ammunition, drones, components or structures, or a text in the name of the product or its group"`
	BuyIn      string  `json:"buy_materials_in,omitempty" jsonschema:"where materials for jobs are bought, default Jita: a trade hub, region, solar system or station"`
	SellIn     string  `json:"sell_in,omitempty" jsonschema:"where products and what I own are sold, default Jita; like buy_materials_in"`
	HaulPerM3  float64 `json:"haul_isk_per_m3,omitempty" jsonschema:"what hauling costs per m3, taken off the profit of jobs and trades; default 0"`
	From       string  `json:"trade_from,omitempty" jsonschema:"where to buy goods, default Jita"`
	To         string  `json:"trade_to,omitempty" jsonschema:"where to sell them, default Amarr"`
	Cargo      float64 `json:"cargo_m3,omitempty" jsonschema:"what the hauler carries, default 10000"`
	MiningFit  string  `json:"mining_fit,omitempty" jsonschema:"what my characters mine with, for mining: EFT format or the name of a saved fit; default: my saved fits of mining ships"`
	Ore        string  `json:"ore,omitempty" jsonschema:"what they mine: an ore, ice or gas; default: what they mined in the last 30 days"`
	Tolerance  string  `json:"risk_tolerance,omitempty" jsonschema:"low, medium or high; default: the stored goal, or medium. Riskier ones rank lower the less is accepted"`
	SortBy     string  `json:"sort_by,omitempty" jsonschema:"score (the default): ISK a day less what the risk takes from it; isk_per_day, isk_per_hour of playing, or return_on_capital"`
	Limit      int     `json:"limit,omitempty" jsonschema:"most rows, default 12, at most 40"`
}

type opportunity struct {
	Kind       string   `json:"kind"`
	What       string   `json:"what"`
	PerDay     float64  `json:"isk_per_day" jsonschema:"an estimate from today's orders and the trade of the last 30 days, when all of capital is there; never a promise"`
	PerHour    *float64 `json:"isk_per_hour_played,omitempty" jsonschema:"absent for what runs by itself"`
	Profit     float64  `json:"profit" jsonschema:"in all, over days"`
	Days       float64  `json:"days" jsonschema:"until the profit is there"`
	Capital    float64  `json:"capital" jsonschema:"ISK it ties up"`
	Return     *float64 `json:"return_on_capital_percent,omitempty" jsonschema:"profit as a share of the capital"`
	Affordable bool     `json:"affordable" jsonschema:"within the budget"`
	InBudget   float64  `json:"isk_per_day_within_budget" jsonschema:"isk_per_day in proportion to what of the capital the budget covers"`
	Goal       *float64 `json:"percent_of_income_goal,omitempty" jsonschema:"what isk_per_day_within_budget is of the stored monthly_income_goal_isk"`
	Risk       string   `json:"risk" jsonschema:"danger in space: lower, elevated, high, unknown, or none for what never undocks"`
	Market     string   `json:"market_risk,omitempty"`
	Liquidity  string   `json:"liquidity,omitempty" jsonschema:"how much of the product is traded in the region where it is sold: high, medium, low or none"`
	Stock      float64  `json:"materials_owned_isk,omitempty" jsonschema:"what those of the materials for a week that I own would cost; the capital is without them, the profit is not higher for it as they could be sold"`
	Lost       *int     `json:"destroyed_in_region_7d,omitempty" jsonschema:"for ships: how many of them are among the newest kills of the region where it is sold, so at least so many. It hints at demand for replacements and is in no other number here"`
	Needs      []string `json:"needs,omitempty" jsonschema:"what is missing for it"`
	Details    string   `json:"details"`
	Score      float64  `json:"score" jsonschema:"for the order only"`
	unsure     bool     // whether it can be done at all: EVE did not say whether the blueprint is sold
}

// kindOut is what became of one kind.
type kindOut struct {
	Kind      string `json:"kind"`
	State     string `json:"state" jsonschema:"ok; partly: results, but a source did not answer for everything; nothing_profitable: all answered, nothing earns; limit_reached: nothing earns among those looked at, but there are more than are looked at; not_able: my characters lack skills or ships for it; needs_input: reason says what I have to give; missing_data: a source did not answer, so nothing is known about the profit; timed_out; failed"`
	Found     int    `json:"found"`
	Reason    string `json:"reason,omitempty"`
	NoAnswer  int    `json:"no_answer,omitempty" jsonschema:"items left out because a source did not answer"`
	DataAsOf  string `json:"data_as_of,omitempty" jsonschema:"age of the oldest character data used"`
	Reference string `json:"reference,omitempty" jsonschema:"finds the cause of a failure in the server's log"`
}

// providerOut is how an outside source did.
type providerOut struct {
	Provider string `json:"provider" jsonschema:"eve_market: orders, histories and prices from EVE; the others as in check_data_sources"`
	State    string `json:"state" jsonschema:"ok, gaps, failing, not_configured, not_asked_yet, or unknown when what asks it failed"`
	LastOK   string `json:"last_answer,omitempty"`
	Until    string `json:"data_until,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

type opportunitiesOut struct {
	Results     []opportunity `json:"results" jsonschema:"the best first; they compete for the same time, ISK and characters, so their numbers don't add up"`
	Omitted     int           `json:"omitted"`
	Budget      float64       `json:"budget"`
	Hours       float64       `json:"hours_per_day"`
	Kinds       []kindOut     `json:"kinds" jsonschema:"what became of each kind that was asked for; one that failed leaves the others as they are"`
	Providers   []providerOut `json:"providers"`
	Skipped     []string      `json:"not_looked_at,omitempty" jsonschema:"kinds without results, and why"`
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
	case !(in.Budget >= 0 && in.Cargo >= 0 && in.HaulPerM3 >= 0) || !(in.Hours >= 0 && in.Hours <= 24):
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
	sellIn, err := d.place(ctx, in.SellIn)
	if err != nil {
		return out, err
	}
	if _, err := d.place(ctx, in.BuyIn); err != nil {
		return out, err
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
		if len(chars) == 0 {
			out.note("no wallet is known, so the budget counts as 0; give budget_isk")
		}
	}
	out.Hours = cmp.Or(in.Hours, math.Round(g.HoursPerWeek/7*10)/10, usualSession)
	if in.Hours == 0 && g.HoursPerWeek == 0 {
		out.Assumptions = append(out.Assumptions, fmt.Sprintf("%g hours of play a day; give hours_per_day or store hours_per_week with set_goals", usualSession))
	}
	if home == "" {
		out.Assumptions = append(out.Assumptions, "no system given and no home system stored: jobs are computed for "+defaultSystem)
	}
	if in.Cargo == 0 {
		out.Assumptions = append(out.Assumptions, fmt.Sprintf("a hauler that carries %d m3; whether a character has one is not checked. Give cargo_m3", usualCargo))
	}
	in.System, in.Cargo, in.To = home, cmp.Or(in.Cargo, usualCargo), cmp.Or(strings.TrimSpace(in.To), "Amarr")

	// Each part is a tool of its own, and they wait for EVE; so all at once. They
	// end before the call does, so that one that is late costs only itself.
	pctx := ctx
	if end, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		pctx, cancel = context.WithTimeout(ctx, time.Until(end)*95/100)
		defer cancel()
	}
	parts, errs, asked := make([]part, len(kinds)), make([]error, len(kinds)), make([]atomic.Bool, len(kinds))
	var all sync.WaitGroup
	for i, k := range kinds {
		all.Go(func() {
			began := time.Now()
			defer func() {
				if x := recover(); x != nil {
					errs[i] = panicked(x)
				}
				if d.log != nil {
					d.log.Debug("looked for opportunities", "kind", k, "took", time.Since(began).Round(time.Millisecond))
				}
			}()
			d := *d
			d.market = watched{d.market, &asked[i]}
			switch k {
			case manufacturing, reactions:
				parts[i], errs[i] = d.makingOnes(pctx, in, k, sellIn)
			case "trading":
				parts[i], errs[i] = d.tradingOnes(pctx, in, out.Budget, tolerance)
			case mining:
				parts[i], errs[i] = d.miningOnes(pctx, in, out.Hours)
			case "selling":
				parts[i], errs[i] = d.sellingOnes(pctx, in, sellIn)
			}
		})
	}
	all.Wait()
	if errors.Is(ctx.Err(), context.Canceled) { // nobody waits for the answer
		return out, ctx.Err()
	}
	out.Kinds = make([]kindOut, len(kinds))
	for i, p := range parts {
		k := d.became(kinds[i], p, errs[i])
		out.Kinds[i] = k
		for _, n := range p.notes {
			if !slices.Contains(out.Notes, n) {
				out.Notes = append(out.Notes, n)
			}
		}
		if k.Found == 0 {
			out.Skipped = append(out.Skipped, k.Kind+": "+k.Reason)
			continue
		}
		for _, a := range p.assumed {
			out.Assumptions = append(out.Assumptions, kinds[i]+": "+a)
		}
		out.Results = append(out.Results, p.found...)
	}
	out.Providers = d.providers(out.Kinds, asked)
	for i := range out.Results {
		o := &out.Results[i]
		o.PerDay, o.Profit, o.Capital, o.Stock = isk(o.PerDay), isk(o.Profit), isk(o.Capital), isk(o.Stock)
		if o.Affordable = o.Capital <= out.Budget; o.Capital > 0 {
			o.Return = percent(o.Profit / o.Capital)
		}
		if o.InBudget = o.PerDay; !o.Affordable { // it can only be done in part
			o.InBudget = isk(o.PerDay * out.Budget / o.Capital)
		}
		if g.MonthlyIncome > 0 {
			o.Goal = percent(o.InBudget * monthDays / g.MonthlyIncome)
		}
		o.Score = o.InBudget * (1 - riskCost(o.Risk, tolerance))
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
	slices.SortStableFunc(out.Results, func(a, b opportunity) int {
		return cmp.Or(lastIf(a.unsure, b.unsure), cmp.Compare(by(b), by(a)), cmp.Compare(a.What, b.What))
	})
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 12, 40))
	out.Assumptions = append(out.Assumptions, fmt.Sprintf("score: ISK a day, less a share for the danger at %s risk tolerance, in proportion when it costs more than the budget, and half when something is missing; what needs a blueprint that is maybe not sold comes last; this server's own way to rank", tolerance))
	out.note("these are estimates: prices, demand and competition change, and nobody is sure to sell at them")
	out.note("%s", notSafe)
	return out, nil
}

// part is what one kind found.
type part struct {
	found    []opportunity
	assumed  []string
	notes    []string
	asOf     string
	noAnswer int    // items a source did not answer for
	state    string // when nothing was found, if it is not that nothing earns
	why      string // nothing was found
}

// became says how it went with a kind.
func (d *deps) became(kind string, p part, err error) kindOut {
	k := kindOut{Kind: kind, State: kindOK, Found: len(p.found), NoAnswer: p.noAnswer, DataAsOf: p.asOf, Reason: p.why}
	var ue userError
	var nd noData
	switch {
	case errors.As(err, &nd):
		k.State, k.Reason = kindMissing, nd.Error()
	case errors.As(err, &ue):
		k.State, k.Reason = kindInput, ue.Error()
	case err != nil:
		f := d.failure("find_opportunities: "+kind, err)
		if k.State = kindFailed; f.TimedOut {
			k.State = kindLate
		}
		k.Reason, k.Reference = f.Reason, f.Reference
	case k.Found > 0 && p.noAnswer > 0:
		k.State, k.Reason = kindPartly, fmt.Sprintf("a source did not answer for %d items, so better ones may be missing; ask again in a minute", p.noAnswer)
	case k.Found > 0:
	case p.noAnswer > 0:
		k.State, k.Reason = kindMissing, fmt.Sprintf("nothing was found, but a source did not answer for %d items, so that does not mean that nothing earns; ask again in a minute", p.noAnswer)
	default:
		k.State, k.Reason = cmp.Or(p.state, kindNothing), cmp.Or(p.why, "nothing that earns something was found")
	}
	return k
}

// providers tells how the outside sources did. That of the market is what this
// call saw of it.
func (d *deps) providers(kinds []kindOut, asked []atomic.Bool) []providerOut {
	m := providerOut{Provider: "eve_market", State: "not_asked_yet"}
	answered := false
	for i, k := range kinds {
		switch {
		case !asked[i].Load(): // so whatever went wrong was not the market
			continue
		case k.State == kindFailed: // what the market had to do with it is not known
			if m.State == "not_asked_yet" {
				m.State = "unknown"
			}
		case k.State != kindMissing && k.State != kindLate:
			if answered = true; m.State != "gaps" {
				m.State = kindOK
			}
		}
		if k.State == kindMissing || k.State == kindPartly || k.State == kindLate {
			m.State, m.Problem = "gaps", "EVE did not answer for everything in time"
		}
	}
	if m.State == "gaps" && !answered {
		m.State = "failing"
	}
	out := []providerOut{m}
	if d.intel == nil {
		return out
	}
	for _, h := range d.intel.Health() {
		if h.Source == intel.EVEScout { // no part asks it
			continue
		}
		p := providerOut{Provider: h.Source, State: healthState(h), LastOK: optionalTime(h.LastOK), Problem: h.Problem}
		if c := h.Coverage; c != nil {
			if p.Until = timeText(c.CaughtUpAt); p.State == kindOK && !(c.Complete && c.Live) {
				p.State = "gaps"
			}
		}
		out = append(out, p)
	}
	return out
}

// watched is the market, and notes that it was asked.
type watched struct {
	Market
	asked *atomic.Bool
}

func (w watched) Averages(ctx context.Context) (map[int32]float64, error) {
	w.asked.Store(true)
	return w.Market.Averages(ctx)
}

func (w watched) Jita(ctx context.Context, types []int32) (map[int32]market.Quote, error) {
	w.asked.Store(true)
	return w.Market.Jita(ctx, types)
}

func (w watched) Adjusted(ctx context.Context) (map[int32]float64, error) {
	w.asked.Store(true)
	return w.Market.Adjusted(ctx)
}

func (w watched) CostIndices(ctx context.Context) (map[int64]market.CostIndex, error) {
	w.asked.Store(true)
	return w.Market.CostIndices(ctx)
}

func (w watched) Orders(ctx context.Context, region int64, types []int32) (map[int32]market.Book, error) {
	w.asked.Store(true)
	return w.Market.Orders(ctx, region, types)
}

func (w watched) History(ctx context.Context, region int64, types []int32) (map[int32]market.History, error) {
	w.asked.Store(true)
	return w.Market.History(ctx, region, types)
}

func (w watched) Snapshot(ctx context.Context, region int64) (*market.Snapshot, error) {
	w.asked.Store(true)
	return w.Market.Snapshot(ctx, region)
}

// amount writes a number of things, also a small one, as people do.
func amount(n float64) string {
	if n >= 10 {
		return fmt.Sprintf("%.0f", n)
	}
	return fmt.Sprintf("%.2g", n)
}

func countOf(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// makingOnes are the best products to manufacture, or to make by reactions.
func (d *deps) makingOnes(ctx context.Context, in opportunitiesIn, kind string, sellIn marketPlace) (p part, err error) {
	ask := findIn{Characters: in.Characters, Trained: true, Limit: 8, Filter: in.Filter, reacting: kind == reactions,
		costsIn: costsIn{System: in.System, BuyIn: in.BuyIn, SellIn: in.SellIn, HaulPerM3: in.HaulPerM3}}
	if ask.reacting {
		ask.Facility = "athanor"
	}
	var slotNotes []string
	if ask.pilots, slotNotes, err = d.slotsInUse(ctx, in.Characters, kind); err != nil {
		return p, err
	}
	free, total := 0, 0
	for _, s := range ask.pilots {
		free, total = free+max(s.Total-s.Used, 0), total+s.Total
	}
	var needs []string
	// What I own is read meanwhile, and some time is kept for what comes after.
	var owned map[int32]int64
	var stockNote string
	var stockErr error
	var r findOut
	fctx, cancel := mostOfTime(ctx)
	defer cancel()
	sideBySide(func() { owned, stockNote, stockErr = d.inStock(ctx, in.Characters) }, func() { r, err = d.findManufacturing(fctx, ask) })
	if err = cmp.Or(err, stockErr); err != nil {
		return p, err
	}
	p.notes, p.asOf, p.noAnswer = append(r.Notes, slotNotes...), r.DataAsOf, r.NoAnswer
	if len(r.Results) == 0 {
		p.why = strings.Join(r.LeftOut, "; ")
		if r.Considered == 0 && len(r.LeftOut) > 0 {
			p.state = kindUnable
		} else if r.Considered == 0 && strings.TrimSpace(in.Filter) == "" {
			p.state, p.why = kindUnable, "no blueprints for it are known"
		} else if r.Considered == 0 {
			p.state, p.why = kindInput, "nothing that can be made has filter in its name or group"
		}
		return p, nil
	}
	p.assumed = append([]string{"capital is a week of materials and job costs without the materials owned, wherever those are, and where the blueprint has to be bought, one for each slot",
		fmt.Sprintf("%d of %d slots are free; of these, a product gets those of the characters with the skills for it", free, total)}, r.Assumptions...)
	if ask.reacting {
		where := "a refinery with a reactor that lets me in, in low or null security or wormhole space"
		if y, ok, err := d.ref.SystemByName(ctx, in.System); err != nil {
			return p, err
		} else if ok && y.Security >= .45 {
			where += "; " + security.Sanitize(y.Name) + " is in high security, where there are no reactions, so job costs differ too"
		}
		needs = append(needs, where)
	}
	if stockNote != "" {
		p.notes = append(p.notes, stockNote)
	}
	var lost map[int32]int
	if slices.ContainsFunc(r.Results, func(x foundOut) bool { return x.group == shipCategory }) {
		var note string
		if lost, note, err = d.shipsLost(ctx, sellIn); err != nil {
			return p, err
		}
		if note != "" {
			p.notes = append(p.notes, note)
		}
	}
	for _, x := range r.Results {
		// What a day's jobs cost is back when their products are sold, after about a week.
		made := min(float64(x.SlotsUsed)*x.PerSlotDay, x.Sellable)
		jobs := made * sellingDays / float64(x.Quantity)
		o := opportunity{Kind: kind, What: "make " + x.Item, PerDay: x.Month / monthDays, Profit: x.Month, Days: monthDays, Risk: "none", Needs: slices.Clone(needs), Liquidity: liquidity(x.period), unsure: x.unsure,
			Details: fmt.Sprintf("%s, about %s made and sold a day, margin %.1f%%; runs by itself but for starting and delivering jobs", countOf(x.SlotsUsed, "slot"), amount(made), x.MarginPercent)}
		if x.busy {
			o.Needs = append(o.Needs, fmt.Sprintf("a free slot: all %d of those who can make it have jobs now, and the numbers are for all of them", x.slots))
		}
		if ask.reacting {
			o.Risk = riskUnknown
		}
		for id, u := range x.uses {
			if have := float64(owned[id]); have > 0 && u.n > 0 {
				o.Stock += u.cost * min(jobs, have/float64(u.n))
			}
		}
		o.Capital = (x.Materials+x.JobCost+x.Hauling)*jobs - o.Stock + x.BlueprintPrice*float64(x.SlotsUsed)
		if x.Payback != nil {
			o.Details += fmt.Sprintf("; the profit pays for %s, one for each slot, after %s", countOf(x.SlotsUsed, "blueprint"), countOf(int(x.paybackOfAll()), "day"))
		}
		if len(x.Scarce) > 0 {
			o.Market = "too few are on offer of " + strings.Join(x.Scarce[:min(3, len(x.Scarce))], ", ")
		}
		if x.Blueprint != "owned" {
			o.Needs = append(o.Needs, "the blueprint: "+x.Blueprint)
		}
		if x.Trend != nil && *x.Trend < -10 {
			if o.Market != "" {
				o.Market += "; "
			}
			o.Market += fmt.Sprintf("its price fell by %.0f%% in 30 days", -*x.Trend)
		}
		if lost != nil && x.group == shipCategory {
			n := lost[x.product]
			o.Lost = &n
		}
		p.found = append(p.found, o)
	}
	return p, nil
}

// mostOfTime is a context with three quarters of the time that ctx has left.
func mostOfTime(ctx context.Context) (context.Context, context.CancelFunc) {
	if end, ok := ctx.Deadline(); ok {
		return context.WithTimeout(ctx, time.Until(end)*3/4)
	}
	return context.WithCancel(ctx)
}

const (
	shipCategory = 6
	lossWait     = 8 * time.Second // for a hint, so not long
)

// slotsInUse are each character's slots for a kind of job. Without known jobs
// all count as free, with a note.
func (d *deps) slotsInUse(ctx context.Context, arg, kind string) (pilots map[int64]slotsOut, notes []string, err error) {
	var a answered
	docs, err := docsOf[[]esidata.IndustryJob](ctx, d, arg, &a, "industry_jobs", "skills")
	var ue userError
	if err != nil && !errors.As(err, &ue) {
		return nil, nil, err
	}
	chars, err := d.resolve(ctx, arg)
	if err != nil {
		return nil, nil, err
	}
	pilots = map[int64]slotsOut{}
	for _, c := range chars {
		levels, _, err := d.levels(ctx, c)
		if err != nil {
			return nil, nil, err
		}
		s := slotsOut{Total: 1 + levels[skillMassProduction] + levels[skillAdvancedMassProduction]}
		if kind == reactions {
			s.Total = 1 + levels[skillMassReactions] + levels[skillAdvancedMassReactions]
		}
		for _, o := range docs {
			if o.char.ID != c.ID {
				continue
			}
			for _, j := range o.doc {
				if _, takes := activity(j.ActivityID); takes == kind && (j.Status == "active" || j.Status == "paused" || j.Status == "ready") {
					s.Used++
				}
			}
		}
		pilots[c.ID] = s
	}
	if n := len(chars) - len(docs); n > 0 {
		a.note("the industry jobs of %s are not known, so all their slots count as free", countOf(n, "character"))
	}
	return pilots, a.Notes, nil
}

// inStock is how many of each item these characters own and have not fitted.
func (d *deps) inStock(ctx context.Context, arg string) (owned map[int32]int64, note string, err error) {
	var a answered
	docs, err := docsOf[esidata.Assets](ctx, d, arg, &a, "assets")
	var ue userError
	if err != nil && !errors.As(err, &ue) {
		return nil, "", err
	}
	if len(docs) == 0 {
		return nil, "no assets are known, so all materials count as bought", nil
	}
	owned = map[int32]int64{}
	for _, o := range docs {
		for _, x := range o.doc.Items {
			if bayOf(x.LocationFlag) != "fitted" {
				owned[x.TypeID] += x.Quantity
			}
		}
	}
	return owned, "", nil
}

// shipsLost counts ships by type among the newest kills of the region where
// they would be sold. It is nil when no source answered.
func (d *deps) shipsLost(ctx context.Context, at marketPlace) (lost map[int32]int, note string, err error) {
	const unknown = "how many of the ships were destroyed lately is not known: "
	if d.intel == nil {
		return nil, unknown + "no EVE Threat Server is configured", nil
	}
	systems, err := d.ref.SystemsOf(ctx, at.region)
	if err != nil {
		return nil, "", err
	}
	tctx, cancel := mostOfTime(ctx)
	defer cancel()
	tctx, stop := context.WithTimeout(tctx, lossWait)
	defer stop()
	threats, err := d.intel.Threats(tctx, systems)
	if errors.Is(err, intel.ErrOff) {
		return nil, unknown + "no EVE Threat Server is configured", nil
	}
	known := 0
	lost = map[int32]int{}
	for _, t := range threats {
		if !t.Known {
			continue
		}
		known++
		for _, k := range t.RecentKills {
			lost[k.ShipTypeID]++
		}
	}
	if known == 0 {
		return nil, unknown + "the EVE Threat Server did not answer", nil
	}
	return lost, fmt.Sprintf("destroyed_in_region_7d counts the newest kills the EVE Threat Server has of %d of the %d systems of %s. It is a hint only: who lost a ship may not buy a new one there", known, len(systems), at.regionName), nil
}

// tradingOnes is one full load of the goods that earn the most for their room.
func (d *deps) tradingOnes(ctx context.Context, in opportunitiesIn, budget float64, tolerance string) (p part, err error) {
	if budget <= 0 { // which find_arbitrage would take for no limit
		return p, userError("there is no ISK to trade with: the wallets hold no more than the reserve, or are not known. Give budget_isk to see what more ISK would allow")
	}
	// The way has to be looked at too.
	actx, cancel := mostOfTime(ctx)
	defer cancel()
	r, err := d.findArbitrage(actx, arbitrageIn{From: in.From, To: in.To, Characters: in.Characters, Cargo: in.Cargo, Budget: budget, HaulPerM3: in.HaulPerM3, MinMargin: 5, Limit: 50})
	if err != nil {
		return p, err
	}
	p.notes, p.noAnswer = r.Notes, r.NoAnswer
	rows := slices.DeleteFunc(slices.Clone(r.Results), func(x arbitrageRow) bool { return x.M3 <= 0 || x.Cost <= 0 })
	// The room and the ISK are both short; what takes the least of the scarcer
	// one for its profit goes first.
	use := func(x arbitrageRow) float64 {
		return x.Profit / max(x.M3/in.Cargo, x.Cost/budget, 1e-9)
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
		p.why = fmt.Sprintf("none of %d items checked earns 5%% or more between %s and %s within the budget and the cargo", r.Checked, r.From.Name, r.To.Name)
		return p, nil
	}
	o.Kind, o.What = "trading", fmt.Sprintf("haul goods from %s to %s", r.From.Name, r.To.Name)
	o.Days, o.PerDay = sellingDays, o.Profit/sellingDays
	o.Details = fmt.Sprintf("one load of %.0f m3: %s", in.Cargo-room, strings.Join(names, ", "))
	if items > len(names) {
		o.Details += fmt.Sprintf(" and %d more; find_arbitrage has them all", items-len(names))
	}
	o.Risk = riskUnknown
	if r.From.System != "" && r.To.System != "" {
		way, err := d.compareRoutes(ctx, compareRoutesIn{From: r.From.System, To: r.To.System, Activity: hauling, Tolerance: tolerance})
		var ue userError
		switch {
		case errors.As(err, &ue):
			p.notes = append(p.notes, "the danger on the way of the trade is not known: "+ue.Error())
		case err != nil: // the trade itself is known
			p.notes = append(p.notes, "the danger on the way of the trade is not known: "+d.failure("find_opportunities: way of the trade", err).Reason)
		default:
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
					p.notes = append(p.notes, n)
				}
			}
		}
	}
	p.found = []opportunity{o}
	p.assumed = append([]string{fmt.Sprintf("one load within %d days, %g minutes a jump one way, and a quarter of an hour for trading", sellingDays, minutesAJump)}, r.Assumptions...)
	return p, nil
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

// miningOnes is what mining earns, with each fit and ore that go together.
func (d *deps) miningOnes(ctx context.Context, in opportunitiesIn, hours float64) (p part, err error) {
	fits, ores := []string{in.MiningFit}, []string{in.Ore}
	if strings.TrimSpace(in.MiningFit) == "" {
		if fits, err = d.miningFits(ctx, in.Characters); err != nil {
			return p, err
		}
		if len(fits) == 0 {
			return p, userError("give mining_fit: no saved fit of a mining ship is known")
		}
		p.assumed = append(p.assumed, "saved fits of mining ships are tried; whether a character owns such a ship is not checked")
	}
	if strings.TrimSpace(in.Ore) == "" {
		m, err := d.getMining(ctx, miningIn{Characters: in.Characters, Limit: mostOres})
		if err != nil {
			return p, err
		}
		if ores = nil; len(m.ByOre) == 0 {
			return p, userError("give ore: nothing is known to have been mined in the last 30 days")
		}
		for _, x := range m.ByOre {
			ores = append(ores, x.Name)
		}
		p.assumed = append(p.assumed, "ores are those mined in the last 30 days; whether there still are any is not known")
	}
	system, risk, where := in.System, riskUnknown, ""
	if system != "" {
		y, ok, err := d.ref.SystemByName(ctx, system)
		if err != nil {
			return p, err
		}
		if ok {
			risk = d.lookAt(ctx, []int64{y.ID}, func(f string, args ...any) { p.notes = append(p.notes, fmt.Sprintf(f, args...)) }).assess(y, mining, d.now()).Level
			where = "; danger is that of " + security.Sanitize(y.Name)
		}
	} else {
		p.notes = append(p.notes, "give system, or store a home system, to have the danger where you mine")
	}
	var able bool
	best := map[string]opportunity{} // by ore
	for _, fit := range fits {
		for _, ore := range ores {
			text, ok, err := d.fitFor(ctx, fit, ore)
			if err != nil {
				return p, err
			} else if !ok {
				continue
			}
			r, err := d.planMiningFleet(ctx, miningFleetIn{Fit: text, Characters: in.Characters, Ore: ore, Hours: hours})
			if err != nil {
				return p, err
			}
			p.asOf = r.DataAsOf
			for _, n := range r.Notes {
				if !slices.Contains(p.notes, n) {
					p.notes = append(p.notes, n)
				}
			}
			n, ship := 0, ""
			for _, m := range r.Miners {
				if m.Counted {
					n, ship = n+1, m.Ship
				} else if p.why == "" && len(m.Problems) > 0 {
					p.why = m.Character + ": " + strings.Join(m.Problems[:min(3, len(m.Problems))], ", ")
				}
			}
			if n == 0 {
				continue
			}
			if able = true; r.Fleet.PracticalV == nil || *r.Fleet.PracticalV <= 0 {
				if r.Ore != nil && r.Ore.AsOf == "" { // no book of it at all
					p.noAnswer++
				}
				continue
			}
			v := *r.Fleet.PracticalV
			for _, a := range r.Assumptions {
				if !slices.Contains(p.assumed, a) {
					p.assumed = append(p.assumed, a)
				}
			}
			if v*hours > best[r.Ore.Name].PerDay {
				best[r.Ore.Name] = opportunity{Kind: mining, What: fmt.Sprintf("mine %s with %s in a %s each", r.Ore.Name, countOf(n, "character"), ship), PerHour: &v, PerDay: v * hours, Profit: v * hours, Days: 1, Risk: risk,
					Details: fmt.Sprintf("%.0f m3 an hour, sold %s in Jita%s", r.Fleet.Practical, r.Ore.Sold, where)}
			}
		}
	}
	for _, o := range best {
		p.found = append(p.found, o)
	}
	switch {
	case len(p.found) > 0:
		p.why = ""
	case !able && p.why != "":
		p.state, p.why = kindUnable, "nobody can fly the fits: "+p.why
	case !able:
		p.state, p.why = kindInput, "no fit has modules for what is to be mined: ore, ice and gas each take their own; give a mining_fit and an ore that go together"
	default:
		p.why = "nobody buys the ore in Jita, or the fit mines nothing"
	}
	return p, nil
}

const (
	mostOres       = 3
	mostMiningFits = 3
)

// miningShips are the groups of ships that mine, and those of other groups.
var miningShips = []string{"Mining Barge", "Exhumer", "Expedition Frigate", "Mining Frigate", "Venture"}

// miningFits are saved fits of mining ships, as EFT text.
func (d *deps) miningFits(ctx context.Context, who string) (fits []string, err error) {
	saved, err := d.getFittings(ctx, fittingsIn{Characters: who, texts: true})
	if err != nil {
		return nil, err
	}
	for _, f := range saved.Fittings {
		t, ok, err := d.ref.TypeByName(ctx, f.Ship)
		if err != nil {
			return nil, err
		}
		if !ok || !slices.Contains(miningShips, t.GroupName) && !slices.Contains(miningShips, t.Name) {
			continue
		}
		if fits = append(fits, f.EFT); len(fits) == mostMiningFits {
			break
		}
	}
	return fits, nil
}

// harvested says what a module or drone takes: ore, ice or gas, or "" for one
// that takes nothing.
func harvested(name string) string {
	for _, no := range []string{"Upgrade", "Accelerator", "Charge", "Crystal"} { // which only help
		if contains(name, no) {
			return ""
		}
	}
	for _, k := range [][2]string{{"Gas Cloud", "gas"}, {"Ice Harvest", "ice"}, {"Ice Mining", "ice"}, {"Mining Laser", "ore"}, {"Mining Drone", "ore"}, {"Strip Miner", "ore"}, {"Miner", "ore"}} {
		if contains(name, k[0]) {
			return k[1]
		}
	}
	return ""
}

// fitFor is a fit without the modules and drones that take something else than
// what is to be mined, whose yield would count as that. ok is false when it has
// none that do.
func (d *deps) fitFor(ctx context.Context, fit, ore string) (text string, ok bool, err error) {
	t, known, err := d.ref.TypeByName(ctx, ore)
	if err != nil {
		return "", false, err
	}
	if text, err = d.fitText(ctx, fit); err != nil || !known { // plan_mining_fleet tells of an unknown one
		return text, err == nil, err
	}
	want := "ore"
	switch {
	case t.GroupID == groupHarvestableCloud:
		want = "gas"
	case t.GroupName == "Ice":
		want = "ice"
	}
	right, wrong := 0, 0
	var keep []string
	header := true // whose name says nothing
	for _, line := range strings.Split(text, "\n") {
		module, _, _ := strings.Cut(line, ",")
		takes := ""
		if !header {
			takes = harvested(module)
		}
		if strings.TrimSpace(line) != "" {
			header = false
		}
		switch takes {
		case "":
		case want:
			right++
		default:
			wrong++
			continue
		}
		keep = append(keep, line)
	}
	// Without any that is known by name, the engine still may know what it mines.
	return strings.Join(keep, "\n"), right > 0 || wrong == 0 && want == "ore", nil
}

// sellingOnes is what lies about and could be sold, at once or with orders.
func (d *deps) sellingOnes(ctx context.Context, in opportunitiesIn, at marketPlace) (p part, err error) {
	r, err := d.reviewAssets(ctx, reviewAssetsIn{Characters: in.Characters, SellIn: in.SellIn, onlySell: true})
	if err != nil {
		return p, err
	}
	p.notes, p.asOf, p.noAnswer = r.Notes, r.DataAsOf, r.NoAnswer+r.unsure
	if r.DataAsOf == never {
		// The last note is about sales in general.
		return p, userError("no assets are known: " + cmp.Or(strings.Join(r.Notes[:max(len(r.Notes)-1, 0)], "; "), "none were read yet"))
	}
	for _, way := range []struct {
		advice, what string
		worth        func(sellRow) float64
	}{
		{"sell at once", "sell loose goods to buy orders in ", func(s sellRow) float64 { return s.Now }},
		{"put up a sell order", "put up sell orders for loose goods in ", func(s sellRow) float64 { return s.Order }},
	} {
		var sum float64
		var names []string
		days := 1.
		for _, s := range r.Sell {
			if !strings.HasPrefix(s.Advice, way.advice) {
				continue
			}
			if sum += way.worth(s); len(names) < tradeFreights {
				names = append(names, s.Item)
			}
			if way.advice != "sell at once" {
				days = max(days, deref(s.Days))
			}
		}
		if sum > 0 {
			p.found = append(p.found, opportunity{Kind: "selling", What: way.what + at.short(), PerDay: sum / monthDays, Profit: sum, Days: days, Risk: riskUnknown,
				Details: "such as " + strings.Join(names, ", ") + "; review_assets has the list"})
		}
	}
	p.assumed = []string{"this turns goods into ISK once and is no new wealth, so ISK a day is a thirtieth of it; the way to " + at.short() + " is not looked at"}
	if len(p.found) == 0 {
		p.why = "nothing loose in the hangars is worth a million ISK or more and sells well in " + at.short()
		if r.unchecked > 0 {
			p.state = kindLimited
			p.why += fmt.Sprintf(", among the %d kinds of items checked; %d more were not. review_assets with keep checks others", mostSellChecked, r.unchecked)
		}
	}
	return p, nil
}
