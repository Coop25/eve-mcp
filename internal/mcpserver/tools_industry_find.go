package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	findBudget    = 38 * time.Second // for all questions to EVE in one call
	bookWait      = 12 * time.Second // for the whole region, which goes on without the call
	mostFound     = 300              // whose demand is asked for
	mostFigured   = 80               // that are computed exactly
	mostMaterials = 300
	mostSlots     = 1000
	monthDays     = 30
)

type findIn struct {
	Filter     string  `json:"filter,omitempty" jsonschema:"only products of a kind: ships, modules, ammunition, drones, components or structures, or a text in the name of the product or its group, such as Heavy Missile"`
	MaxJumps   int     `json:"max_jumps,omitempty" jsonschema:"run the jobs in the system with the lowest manufacturing index within so many jumps of system, up to 15, instead of in system itself; only systems with an NPC factory, and only high security when system is"`
	Slots      int     `json:"slots,omitempty" jsonschema:"manufacturing jobs running at once; default: all slots the characters' skills give"`
	Target     float64 `json:"target_isk_per_month,omitempty" jsonschema:"profit to reach in 30 days; the answer then says how many slots it takes and with what"`
	Share      float64 `json:"market_share_percent,omitempty" jsonschema:"how much of the daily trade in the region I can get, default 10"`
	MinSlots   float64 `json:"min_slots_supported,omitempty" jsonschema:"only products of which the demand takes what so many slots make, such as 10"`
	MinVolume  float64 `json:"min_daily_volume,omitempty" jsonschema:"only products of which the region trades so many a day"`
	MinMargin  float64 `json:"min_margin_percent,omitempty" jsonschema:"only products that earn at least this share of their cost"`
	Owned      bool    `json:"owned_only,omitempty" jsonschema:"only blueprints my characters own"`
	Trained    bool    `json:"trained_only,omitempty" jsonschema:"only what one of my characters has the skills for"`
	Invented   bool    `json:"include_invented,omitempty" jsonschema:"also tech II and others that need invention, whose cost is not counted; those owned are always there"`
	JobHours   float64 `json:"job_hours,omitempty" jsonschema:"how long one job should take, default 24, at most 720"`
	SortBy     string  `json:"sort_by,omitempty" jsonschema:"month (the default): profit in 30 days with the slots and the demand there is; isk_per_hour: of one slot; margin"`
	Limit      int     `json:"limit,omitempty" jsonschema:"most rows, default 15, at most 50"`
	Characters string  `json:"characters,omitempty" jsonschema:"whose blueprints, skills and slots count: a character name, an account label, or all (the default)"`
	assumedPrint
	costsIn

	// find_opportunities sets these.
	reacting bool               // look at reaction formulas instead
	pilots   map[int64]slotsOut // by character: only slots of those with the skills count for a product, and those in use don't
}

type foundOut struct {
	profitOut
	period         market.Period
	slots          int      // there are for it
	busy           bool     // all of them have jobs now
	unsure         bool     // EVE did not say whether its blueprint is sold
	group          int32    // category of the product
	Blueprint      string   `json:"blueprint" jsonschema:"owned, sold on the market, from invention, or unknown when EVE did not say whether it is sold: maybe nobody can buy it, so such products come last and are not in plan"`
	BlueprintPrice float64  `json:"blueprint_price,omitempty" jsonschema:"lowest sell order for one that is not owned where materials are bought or products sold; not in the costs"`
	Payback        *float64 `json:"blueprint_payback_days,omitempty" jsonschema:"until the profit has paid for the blueprint, at the me and te assumed for it and with one job at a time, as one original allows; copies for more jobs and researching it take extra time"`
	ResearchME     float64  `json:"research_days_to_me_10,omitempty" jsonschema:"for a new original from the market, in a station and without skills, which shorten it; what these jobs cost is not computed"`
	ResearchTE     float64  `json:"research_days_to_te_20,omitempty" jsonschema:"the same for time efficiency; a blueprint is in one job at a time"`
	PerUnit        float64  `json:"profit_each"`
	Average30      float64  `json:"average_price_30_days"`
	PerSlotDay     float64  `json:"made_per_slot_per_day"`
	Sellable       float64  `json:"sellable_per_day" jsonschema:"my share of what the region trades"`
	Supported      float64  `json:"slots_supported" jsonschema:"how many slots making nothing else the demand takes"`
	SlotsUsed      int      `json:"slots_used" jsonschema:"of the slots there are, how many are worth using for this product alone"`
	Month          float64  `json:"profit_per_month" jsonschema:"with these slots for this product alone, in 30 days, limited by the demand"`
	Trend          *float64 `json:"price_trend_percent_30_days,omitempty"`
}

type sharedSlots struct {
	Item  string  `json:"item"`
	Slots int     `json:"slots"`
	Units float64 `json:"units_per_month"`
	Month float64 `json:"profit_per_month"`
}

type slotPlan struct {
	Slots       int           `json:"slots"`
	Use         []sharedSlots `json:"use" jsonschema:"how to share the slots out for the most profit"`
	Month       float64       `json:"profit_per_month"`
	Target      float64       `json:"target_isk_per_month,omitempty"`
	Reached     *bool         `json:"target_reached,omitempty" jsonschema:"with the slots there are"`
	SlotsNeeded *int          `json:"slots_needed_for_target,omitempty" jsonschema:"making the products found; absent when all of them together don't reach it"`
	Most        float64       `json:"most_per_month" jsonschema:"what the demand for all products found allows, with slots for all of it"`
}

type findOut struct {
	Results     []foundOut `json:"results"`
	Omitted     int        `json:"omitted" jsonschema:"worse ones left out because of the limit"`
	Plan        *slotPlan  `json:"plan,omitempty" jsonschema:"several products together; absent when nothing was found whose blueprint can be had"`
	Considered  int        `json:"considered" jsonschema:"blueprints that match what was asked for"`
	Looked      int        `json:"checked" jsonschema:"those that looked best at rough prices and were computed exactly"`
	LeftOut     []string   `json:"left_out,omitempty" jsonschema:"why others are not there"`
	NoAnswer    int        `json:"no_answer,omitempty" jsonschema:"products left out only because EVE did not say how they are traded or what they cost; nothing is known about their profit"`
	Assumptions []string   `json:"assumptions"`
	tradePlaces
	answered
}

// categories are the kinds of items by EVE's IDs.
var categories = map[string][]int32{"ship": {6}, "module": {7, 32}, "ammunition": {8}, "charge": {8}, "drone": {18, 87}, "component": {17}, "structure": {22, 23, 40, 65, 66}}

func (d *deps) findManufacturing(ctx context.Context, in findIn) (findOut, error) {
	out := findOut{Results: []foundOut{}, Assumptions: []string{}}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	sortBy := cmp.Or(strings.ToLower(strings.TrimSpace(in.SortBy)), "month")
	switch {
	case sortBy != "month" && sortBy != profitPerHour && sortBy != "margin":
		return out, userError("sort_by must be month, isk_per_hour or margin")
	case !(in.Share >= 0 && in.Share <= 100):
		return out, userError("market_share_percent must be from 0 to 100")
	case in.Slots < 0 || in.Slots > mostSlots:
		return out, userErrorf("slots must be from 1 to %d", mostSlots)
	case !(in.JobHours >= 0 && in.JobHours <= 720):
		return out, userError("job_hours must be from 0 to 720")
	case in.MaxJumps < 0 || in.MaxJumps > mostJumps:
		return out, userErrorf("max_jumps must be from 0 to %d", mostJumps)
	case !(in.Target >= 0):
		return out, userError("target_isk_per_month must not be negative")
	}
	if err := in.check(); err != nil {
		return out, err
	}
	share, hours := cmp.Or(in.Share, defaultShare)/100, cmp.Or(in.JobHours, 24)
	people, err := d.workers(ctx, in.Characters, &out.answered)
	if err != nil {
		return out, err
	}
	chosen := ""
	if in.MaxJumps > 0 {
		if in.System, chosen, err = d.cheapestNear(ctx, cmp.Or(strings.TrimSpace(in.System), defaultSystem), in.MaxJumps); err != nil {
			return out, err
		}
	}
	c, err := d.costs(ctx, in.costsIn, people, &out.answered)
	if err != nil {
		return out, err
	}
	out.tradePlaces = c.places()
	slots := in.Slots
	if slots == 0 {
		for _, w := range people {
			if in.reacting {
				slots += 1 + w.levels[skillMassReactions] + w.levels[skillAdvancedMassReactions]
			} else {
				slots += 1 + w.levels[skillMassProduction] + w.levels[skillAdvancedMassProduction]
			}
		}
		slots = max(slots, 1)
	}
	say := func(format string, args ...any) {
		out.Assumptions = append(out.Assumptions, fmt.Sprintf(format, args...))
	}
	if chosen != "" {
		say("%s", chosen)
	}
	out.Assumptions = append(out.Assumptions, c.assumptions...)
	doing := manufacturing
	if in.reacting {
		doing = "reaction"
	}
	many := fmt.Sprintf("%d %s slots", slots, doing)
	if in.pilots != nil {
		many = "the free " + doing + " slots of those who have the skills for a product"
	}
	say("%s, always busy with jobs of about %g hours; I sell %g%% of what the region %s trades a day", many, hours, share*100, c.to.regionName)
	if !c.productBuy {
		say("a product counts at the lowest sell price or at its 30-day average in the region, whichever is lower")
	}
	say("the price of blueprints, copying and inventing are not counted, and copies are assumed not to run out")
	say("components are bought, not built")

	// Each phase may ask EVE until its share of the time is over. What is left
	// over goes to the next, so a slow one never takes the time of the last. Only
	// questions to EVE are bounded by it: what is known here is always had.
	phase, cancel := phases(ctx)
	defer cancel()
	leave := map[string]int{}
	jobs, err := d.candidates(ctx, in, c, people, leave)
	if err != nil {
		return out, err
	}
	out.Considered = len(jobs)
	for i := range jobs {
		if jobs[i].slots = slots; in.pilots != nil {
			c.slotsFor(&jobs[i], in.pilots, people)
		}
	}
	jobs, out.NoAnswer = d.shortlist(phase(.32), c, jobs, hours, leave, &out.answered)

	// What sells at all, and what that would bring in a month.
	products := make([]int32, len(jobs))
	for i, j := range jobs {
		products[i] = j.product().TypeID
	}
	histories := d.historyAt(phase(.62), c.to, products, &out.answered)
	periods := map[int32]market.Period{}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		id := j.product().TypeID
		h, ok := histories[id]
		if !ok {
			leave["EVE did not answer how much of them is traded"]++
			out.NoAnswer++
			return true
		}
		p := h.Over(demandDays, d.now())
		periods[id] = p
		if p.PerDay == 0 || p.PerDay < in.MinVolume {
			leave["too few of them are traded in the region"]++
			return true
		}
		return false
	})
	for i := range jobs {
		j := &jobs[i]
		j.most = periods[j.product().TypeID].Average
		made := float64(j.runs*j.product().Quantity) / j.hours * 24
		// The rough profit is of one hour.
		j.supported = periods[j.product().TypeID].PerDay * share / made
		j.estimate *= min(float64(j.slots), j.supported)
	}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		if j.supported < in.MinSlots {
			leave["demand is too low for min_slots_supported"]++
			return true
		}
		return false
	})
	byEstimate(jobs)
	const others = "others looked better at rough prices; use filter to see more"
	if n := len(jobs) - mostFigured*3/2; n > 0 { // some more than are figured, as not all can be had
		leave[others] += n
		jobs = jobs[:mostFigured*3/2]
	}
	owned, _ := ownPrints(people)
	var prints []int32
	for _, j := range jobs {
		if _, ok := owned[j.bp.ID]; !ok && !j.bp.Invented {
			prints = append(prints, j.bp.ID)
		}
	}
	bpPrice, unsure := d.onSale(phase(.76), c, prints)
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		if !slices.Contains(prints, j.bp.ID) || bpPrice[j.bp.ID] > 0 || unsure[j.bp.ID] {
			return false
		}
		leave["nobody sells their blueprint where materials are bought or products sold; blueprint_profits computes those named"]++
		return true
	})
	// Those that maybe nobody can make don't take the place of others.
	slices.SortStableFunc(jobs, func(a, b job) int { return lastIf(unsure[a.bp.ID], unsure[b.bp.ID]) })
	materials := map[int32]bool{}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		need := maps.Clone(materials)
		for m := range j.materials {
			need[m] = true
		}
		if out.Looked == mostFigured || len(need) > mostMaterials {
			leave[others]++
			return true
		}
		materials = need
		out.Looked++
		return false
	})
	products = products[:0]
	for _, j := range jobs {
		products = append(products, j.product().TypeID)
	}
	t, err := d.trade(ctx, phase(1), c, products, slices.Collect(maps.Keys(materials)), &out.answered)
	if err != nil {
		return out, err
	}
	item, err := d.jobNames(ctx, jobs)
	if err != nil {
		return out, err
	}
	bpIDs := make([]int32, 0, len(jobs))
	for _, j := range jobs {
		bpIDs = append(bpIDs, j.bp.ID)
	}
	firsts, err := d.ref.ResearchSeconds(ctx, bpIDs)
	if err != nil {
		return out, err
	}
	partial := 0
	for _, j := range jobs {
		if t.unanswered(j) {
			leave["EVE did not answer what the product or a material costs"]++
			out.NoAnswer++
			continue
		}
		f, ok := c.figures(j, t, item)
		if !ok {
			leave["the product or a material is not on offer"]++
			continue
		}
		p := periods[j.product().TypeID]
		f.demand(p)
		r := foundOut{profitOut: f, period: p, group: t.types[f.product].CategoryID, Blueprint: "owned", PerUnit: isk(f.Profit / float64(f.Quantity)), Average30: isk(p.Average), Trend: p.Trend}
		switch {
		case f.Owner != "":
		case j.bp.Invented:
			r.Blueprint = "from invention"
		case unsure[j.bp.ID]:
			r.Blueprint, r.unsure = "unknown: EVE did not say whether it is sold", true
		default:
			r.Blueprint, r.BlueprintPrice = "sold on the market", bpPrice[j.bp.ID]
			first := firsts[j.bp.ID]
			r.ResearchME, r.ResearchTE = researchDays(first[0]), researchDays(first[1])
		}
		r.PerSlotDay, r.Sellable = float64(f.Quantity)/j.hours*24, p.PerDay*share
		r.Supported = r.Sellable / r.PerSlotDay
		r.slots, r.busy = j.slots, j.busy
		r.SlotsUsed = min(j.slots, int(math.Ceil(r.Supported)))
		if r.Month = r.month(r.SlotsUsed); r.BlueprintPrice > 0 && r.Month > 0 {
			days := r.payback()
			r.Payback = &days
		}
		switch {
		case f.Profit <= 0:
			leave["no profit at exact prices"]++
			continue
		case f.MarginPercent < in.MinMargin:
			leave["margin below min_margin_percent"]++
			continue
		}
		if !j.complete {
			partial++
		}
		out.Results = append(out.Results, r)
	}
	if partial > 0 {
		out.note("some materials have no adjusted price, so the job cost of %d results is too low", partial)
	}
	sure := slices.DeleteFunc(slices.Clone(out.Results), func(r foundOut) bool { return r.unsure })
	if n := len(out.Results) - len(sure); n > 0 {
		kind := manufacturing
		if in.reacting {
			kind = reactions
		}
		out.note("%s: EVE did not say whether the blueprints of %d products are sold; maybe nobody can buy them, so these products are listed last whatever they earn. Ask again in a minute", kind, n)
	}
	if len(sure) > 0 && in.pilots == nil { // a slot is not one for every product
		out.Plan = shareSlots(sure, slots, in.Target)
	}
	slices.SortStableFunc(out.Results, func(a, b foundOut) int {
		if c := lastIf(a.unsure, b.unsure); c != 0 {
			return c
		}
		switch sortBy {
		case profitPerHour:
			return cmp.Compare(b.PerHour, a.PerHour)
		case "margin":
			return cmp.Compare(b.MarginPercent, a.MarginPercent)
		}
		return cmp.Compare(b.Month, a.Month)
	})
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 15, 50))
	for i := range out.Results {
		r := &out.Results[i]
		r.PerSlotDay, r.Sellable, r.Supported, r.Month = isk(r.PerSlotDay), isk(r.Sellable), isk(r.Supported), isk(r.Month)
	}
	for _, why := range slices.Sorted(maps.Keys(leave)) {
		out.LeftOut = append(out.LeftOut, fmt.Sprintf("%d: %s", leave[why], why))
	}
	return out, nil
}

// lastIf orders those that something is true of after the others.
func lastIf(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// phases shares out the time a call has for questions to EVE: phase gives a
// context until a share of it, from 0 to 1, is over. The end is before the
// call's own, so that there is time left to answer with what came.
func phases(ctx context.Context) (phase func(share float64) context.Context, cancel func()) {
	began, whole := time.Now(), findBudget
	if end, ok := ctx.Deadline(); ok {
		whole = min(whole, end.Sub(began)*9/10)
	}
	var ends []context.CancelFunc
	return func(share float64) context.Context {
			p, end := context.WithDeadline(ctx, began.Add(time.Duration(float64(whole)*share)))
			ends = append(ends, end)
			return p
		}, func() {
			for _, end := range ends {
				end()
			}
		}
}

// slotsFor gives a job the free slots of those who can do it, or all of theirs
// when none is free, and the pace of these slots together: the fastest may be
// the one who has none.
func (c costs) slotsFor(j *job, pilots map[int64]slotsOut, people []worker) {
	count := func(slots func(slotsOut) int) (n int, pace float64) {
		made := 0. // in a second by all of them
		for _, w := range people {
			if len(w.lacks(j.bp.Skills)) == 0 {
				k := slots(pilots[w.id])
				n += k
				made += float64(k) / max(c.seconds(j.bp, j.print.te, w.levels), 1e-9)
			}
		}
		if made == 0 {
			return n, 0
		}
		return n, float64(n) / made / max(c.seconds(j.bp, j.print.te, j.who.levels), 1e-9)
	}
	if j.slots, j.pace = count(func(s slotsOut) int { return max(s.Total-s.Used, 0) }); j.slots == 0 {
		j.busy = true
		j.slots, j.pace = count(func(s slotsOut) int { return s.Total })
	}
}

// month is what so many slots earn in 30 days with nothing else, as far as the
// demand goes.
func (r foundOut) month(slots int) float64 {
	return r.Profit / float64(r.Quantity) * min(float64(slots)*r.PerSlotDay, r.Sellable) * monthDays
}

// payback is after how many days the profit has paid for the blueprint: one
// original runs one job at a time, however many slots there are.
func researchDays(first int64) float64 { return math.Round(industry.Research(first)/8640) / 10 }

func (r foundOut) payback() float64 { return math.Ceil(r.BlueprintPrice / r.month(1) * monthDays) }

// paybackOfAll is the same for an original in each slot used, whose jobs
// together sell no more than the demand allows.
func (r foundOut) paybackOfAll() float64 {
	return math.Ceil(r.BlueprintPrice * float64(r.SlotsUsed) / r.month(r.SlotsUsed) * monthDays)
}

// shareSlots gives each slot to the product that earns the most with one more.
// Every further slot for a product earns the same or less, so that is the best.
func shareSlots(found []foundOut, slots int, target float64) *slotPlan {
	p := &slotPlan{Slots: slots, Use: []sharedSlots{}, Target: target}
	used := make([]int, len(found))
	var sum float64
	at := func() {
		for i, n := range used {
			if n > 0 {
				p.Use = append(p.Use, sharedSlots{found[i].Item, n, isk(min(float64(n)*found[i].PerSlotDay, found[i].Sellable) * monthDays), isk(found[i].month(n))})
			}
		}
		slices.SortStableFunc(p.Use, func(a, b sharedSlots) int { return cmp.Compare(b.Month, a.Month) })
		p.Month = isk(sum)
	}
	done := false
	for n := 1; n <= mostSlots && (n <= slots || target > sum); n++ {
		best, gain := -1, 0.0
		for i, r := range found {
			if g := r.month(used[i]+1) - r.month(used[i]); g > gain+1e-6 {
				best, gain = i, g
			}
		}
		if best < 0 {
			break
		}
		used[best]++
		if sum += gain; target > 0 && sum >= target && p.SlotsNeeded == nil {
			p.SlotsNeeded = &n
		}
		if n == slots {
			at()
			done = true
		}
	}
	if !done {
		at()
	}
	for _, r := range found {
		p.Most += r.Profit / float64(r.Quantity) * r.Sellable * monthDays
	}
	if p.Most = isk(p.Most); target > 0 {
		ok := p.SlotsNeeded != nil && *p.SlotsNeeded <= slots
		p.Reached = &ok
	}
	return p
}

// candidates are the blueprints that match what was asked for.
func (d *deps) candidates(ctx context.Context, in findIn, c costs, people []worker, leave map[string]int) ([]job, error) {
	made := d.ref.Manufactured
	if in.reacting {
		made = d.ref.Reacted
	}
	all, err := made(ctx)
	if err != nil {
		return nil, err
	}
	own, _ := ownPrints(people)
	ids := slices.Collect(maps.Keys(all))
	for _, b := range all {
		ids = append(ids, b.Products[0].TypeID)
	}
	types, err := d.ref.Types(ctx, ids)
	if err != nil {
		return nil, err
	}
	filter := strings.ToLower(strings.TrimSpace(in.Filter))
	kinds := categories[strings.TrimSuffix(filter, "s")]
	var out []job
	for id, b := range all {
		p := types[b.Products[0].TypeID]
		if kinds != nil && !slices.Contains(kinds, p.CategoryID) || kinds == nil && !contains(p.Name, filter) && !contains(p.GroupName, filter) {
			continue
		}
		j := job{bp: b}
		mine, owned := own[id]
		switch {
		case owned:
			j.print, j.who = mine, mine.owner
			j.print.runs = 0 // for a month's work there have to be more copies anyway
		case in.Owned:
			continue
		case b.Invented && !in.Invented:
			leave["they need invention; set include_invented to see them"]++
			continue
		case !b.Invented && types[id].MarketGroup == 0:
			leave["their blueprint is not sold on the market, only found, bought with loyalty points or traded in contracts"]++
			continue
		default:
			j.print, j.who = in.of(b), c.ablest(people, b)
		}
		if in.Trained && len(j.who.lacks(b.Skills)) > 0 {
			able := c.ablest(people, b)
			if len(people) == 0 || len(able.lacks(b.Skills)) > 0 {
				leave["none of my characters has the skills"]++
				continue
			}
			j.who = able
		}
		out = append(out, j)
	}
	return out, nil
}

// shortlist ranks jobs at rough prices, by what one slot earns in an hour, and
// keeps the best. blind is how many could not be ranked as EVE gave no prices
// at all.
func (d *deps) shortlist(ctx context.Context, c costs, jobs []job, hours float64, leave map[string]int, a *answered) (best []job, blind int) {
	averages := d.averages(ctx)
	if len(averages) == 0 && len(jobs) > 0 {
		a.note(noPrices)
		leave["EVE gave no average prices to choose by"] += len(jobs)
		return nil, len(jobs)
	}
	wctx, cancel := context.WithTimeout(ctx, bookWait)
	defer cancel()
	book, err := d.market.Snapshot(wctx, c.to.region)
	if err != nil {
		if errors.Is(err, market.ErrLoading) {
			a.note("all orders of %s are still being read, so what to look at was chosen by EVE's average prices; ask again in a minute for a better choice", c.to.regionName)
		} else {
			a.note("EVE did not give all orders of %s, so what to look at was chosen by EVE's average prices", c.to.regionName)
		}
	}
	offered := map[int32]float64{} // how many change hands is not known yet, only how many are on offer
	jobs = slices.DeleteFunc(jobs, func(j job) bool { return j.bp.Seconds <= 0 || j.product().Quantity <= 0 })
	for i := range jobs {
		j := &jobs[i]
		c.plan(j, 1)
		c.plan(j, max(1, int64(hours/j.hours)))
		id := j.product().TypeID
		price := averages[id]
		if book != nil {
			q := c.to.quote(book.Spots[id])
			unit := c.unitPrice(q)
			if avg := averages[id]; avg > 0 {
				unit = min(unit, oddPrice*avg)
			}
			price, offered[id] = unit, float64(q.SellVolume+q.BuyVolume)
		}
		n := float64(j.runs * j.product().Quantity)
		cost := j.cost
		for m, k := range j.materials {
			if averages[m] == 0 {
				price = 0
			}
			cost += averages[m] * float64(k)
		}
		if price == 0 {
			j.estimate = math.Inf(-1)
			continue
		}
		j.estimate = (c.afterFees(price*n) - cost) / j.hours
	}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		if math.IsInf(j.estimate, -1) {
			leave["no price for the product or a material"]++
		} else if j.estimate <= 0 {
			leave["no profit at rough prices"]++
		}
		return j.estimate <= 0
	})
	byEstimate(jobs)
	if len(jobs) <= mostFound {
		return jobs, 0
	}
	// Some by profit an hour, which are often dear things that hardly sell, and
	// most by what is on offer too: cheap things that sell in masses.
	keep, rest := jobs[:mostFound/3:mostFound/3], slices.Clone(jobs[mostFound/3:])
	worth := func(j job) float64 {
		return j.estimate * j.hours / float64(j.runs*j.product().Quantity) * offered[j.product().TypeID]
	}
	slices.SortStableFunc(rest, func(a, b job) int { return cmp.Compare(worth(b), worth(a)) })
	leave["others looked better at rough prices; use filter to see more"] += len(jobs) - mostFound
	return append(keep, rest[:mostFound-len(keep)]...), 0
}

func byEstimate(jobs []job) {
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(b.estimate, a.estimate), cmp.Compare(a.bp.ID, b.bp.ID))
	})
}

// onSale looks up what blueprints cost where materials are bought or products
// sold. A blueprint is absent when nobody sells it there; unsure are those of
// which EVE did not say. That it can be on the market says little: faction
// blueprints can, but are only traded as copies in contracts.
func (d *deps) onSale(ctx context.Context, c costs, ids []int32) (price map[int32]float64, unsure map[int32]bool) {
	price, unsure = map[int32]float64{}, map[int32]bool{}
	if len(ids) == 0 {
		return price, unsure
	}
	regions := slices.Compact([]int64{c.from.region, c.to.region})
	offers := make([]map[int32]market.Book, len(regions))
	ask := make([]func(), len(regions))
	for i, region := range regions {
		ask[i] = func() { offers[i], _ = d.market.Orders(ctx, region, ids) } // absent when EVE did not answer
	}
	sideBySide(ask...)
	for _, books := range offers {
		for _, id := range ids {
			b, ok := books[id]
			if !ok {
				unsure[id] = true
			} else if q := b.Quote(); q.Sell > 0 && (price[id] == 0 || q.Sell < price[id]) {
				price[id] = q.Sell
			}
		}
	}
	for id := range price {
		delete(unsure, id)
	}
	return price, unsure
}

// cheapestNear is the system with the lowest manufacturing index around one,
// among those with an NPC station that manufactures.
func (d *deps) cheapestNear(ctx context.Context, system string, jumps int) (name, why string, err error) {
	near, err := d.nearby(ctx, system, jumps, true)
	if err != nil {
		return "", "", err
	}
	indices, err := d.market.CostIndices(ctx)
	if err != nil {
		return "", "", userError("EVE's cost indices are not available now; try again, or leave max_jumps out")
	}
	var best store.RefSystem
	for _, y := range near.sorted() {
		x, ok := indices[y.ID]
		if ok && slices.ContainsFunc(near.stations[y.ID], func(s store.RefStation) bool { return s.Factory }) && (best.ID == 0 || x.Manufacturing < indices[best.ID].Manufacturing) {
			best = y
		}
	}
	if best.ID == 0 {
		return "", "", userErrorf("there is no NPC station with a factory within %d jumps of %s", jumps, security.Sanitize(near.start.Name))
	}
	return best.Name, fmt.Sprintf("%s has the lowest manufacturing index of the systems with an NPC factory within %d jumps of %s; it is %d jumps away", security.Sanitize(best.Name), jumps, security.Sanitize(near.start.Name), near.jumps[best.ID]), nil
}
