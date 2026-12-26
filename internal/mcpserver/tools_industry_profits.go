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

	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	defaultRuns   = 10
	mostRuns      = 1_000_000
	mostCompared  = 50
	mostUnpriced  = 10
	profitPerHour = "isk_per_hour"
)

type profitsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"whose blueprints: a character name, an account label, or all (the default)"`
	Items      string `json:"items,omitempty" jsonschema:"item or blueprint names, separated by commas or one per line, instead of all blueprints owned; also ones nobody owns"`
	Runs       int64  `json:"runs,omitempty" jsonschema:"runs per job, default 10; copies are used for no more than the runs they have"`
	SortBy     string `json:"sort_by,omitempty" jsonschema:"profit (the default) or isk_per_hour"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most rows, default 20, at most 100"`
	assumedPrint
	costsIn
}

// assumedPrint is how good the blueprints are that nobody owns.
type assumedPrint struct {
	ME *int `json:"me,omitempty" jsonschema:"material efficiency to assume for blueprints none of the characters owns, 0 to 10; default 0, or 2 for invented ones"`
	TE *int `json:"te,omitempty" jsonschema:"time efficiency to assume for them, 0 to 20; default 0, or 4 for invented ones"`
}

func (a assumedPrint) check() error {
	if a.ME != nil && (*a.ME < 0 || *a.ME > 10) || a.TE != nil && (*a.TE < 0 || *a.TE > 20) {
		return userError("me must be from 0 to 10 and te from 0 to 20")
	}
	return nil
}

func (a assumedPrint) of(b store.RefBlueprint) usedPrint {
	p := unowned(b)
	if a.ME != nil {
		p.me = *a.ME
	}
	if a.TE != nil {
		p.te = *a.TE
	}
	return p
}

type profitOut struct {
	Item          string   `json:"item"`
	Owner         string   `json:"owner,omitempty" jsonschema:"absent when none of the characters has the blueprint"`
	Kind          string   `json:"kind,omitempty" jsonschema:"original or copy"`
	ME            int      `json:"me"`
	TE            int      `json:"te"`
	Runs          int64    `json:"runs"`
	Quantity      int64    `json:"quantity"`
	Materials     float64  `json:"materials_cost"`
	JobCost       float64  `json:"job_cost"`
	Hauling       float64  `json:"hauling_cost,omitempty" jsonschema:"absent when no price for hauling was given"`
	Revenue       float64  `json:"revenue" jsonschema:"before fees"`
	Fees          float64  `json:"fees" jsonschema:"sales tax and broker's fee"`
	Profit        float64  `json:"profit"`
	MarginPercent float64  `json:"margin_percent" jsonschema:"profit as a share of the costs"`
	Time          string   `json:"time" jsonschema:"of the whole job"`
	PerHour       float64  `json:"isk_per_hour"`
	Lacks         []string `json:"missing_skills,omitempty" jsonschema:"the character running it, the owner or else the ablest, needs these first"`
	Scarce        []string `json:"not_enough_on_offer,omitempty" jsonschema:"materials of which fewer than needed are for sale; the rest counts at the highest price there"`
	Unsold        int64    `json:"unsold,omitempty" jsonschema:"products that no buy order takes, which count as worth nothing"`
	DailyVolume   *float64 `json:"daily_volume_of_region,omitempty" jsonschema:"how many are traded a day in the whole region where they are sold, over 30 days; absent when EVE did not answer"`
	DaysToSell    *float64 `json:"days_of_trade,omitempty" jsonschema:"the quantity divided by daily_volume_of_region: how long the whole region takes to trade that many"`

	product int32
	uses    map[int32]used // materials
}

// used is how many of a material a job takes, and what they cost.
type used struct {
	n    int64
	cost float64
}

type profitsOut struct {
	Results     []profitOut `json:"results"`
	Omitted     int         `json:"omitted" jsonschema:"worse ones left out because of the limit"`
	NotCompared int         `json:"not_compared" jsonschema:"left out before asking for prices, since they looked worst at EVE's average prices"`
	Unpriced    []string    `json:"without_price" jsonschema:"left out because the product or a material is not on offer where it is bought or sold; some of them if there are many"`
	Assumptions []string    `json:"assumptions"`
	tradePlaces
	answered
}

// job is one candidate.
type job struct {
	bp        store.RefBlueprint
	print     usedPrint
	who       worker
	runs      int64
	materials map[int32]int64
	hours     float64
	cost      float64
	complete  bool
	estimate  float64
	slots     int     // there are for it
	busy      bool    // all of them have jobs now
	pace      float64 // how much longer than who the owners of the slots take on average; 0 for who alone
	supported float64 // slots whose product the demand takes
	most      float64 // that a product is counted at; 0 for no limit
}

func (j job) product() store.RefProduct { return j.bp.Products[0] }

func (d *deps) blueprintProfits(ctx context.Context, in profitsIn) (profitsOut, error) {
	out := profitsOut{Results: []profitOut{}, Unpriced: []string{}}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	sortBy := cmp.Or(strings.ToLower(strings.TrimSpace(in.SortBy)), "profit")
	if sortBy != "profit" && sortBy != profitPerHour {
		return out, userError("sort_by must be profit or isk_per_hour")
	}
	if in.Runs < 0 || in.Runs > mostRuns {
		return out, userErrorf("runs must be from 1 to %d", mostRuns)
	}
	if err := in.check(); err != nil {
		return out, err
	}
	people, err := d.workers(ctx, in.Characters, &out.answered)
	if err != nil {
		return out, err
	}
	c, err := d.costs(ctx, in.costsIn, people, &out.answered)
	if err != nil {
		return out, err
	}
	out.Assumptions = append(c.assumptions, "a blueprint itself costs nothing, neither a copy nor inventing it")
	out.tradePlaces = c.places()
	own, _ := ownPrints(people)
	blueprints, err := d.compared(ctx, in.Items, own, &out.answered)
	if err != nil {
		return out, err
	}

	averages := d.averages(ctx)
	var jobs []job
	for id, b := range blueprints {
		j := job{bp: b}
		if p, ok := own[id]; ok {
			j.print, j.who = p, p.owner
		} else {
			j.print, j.who = in.of(b), c.ablest(people, b)
		}
		c.plan(&j, cmp.Or(in.Runs, defaultRuns))
		for m, n := range j.materials {
			j.estimate -= float64(n) * averages[m]
		}
		j.estimate += c.afterFees(float64(j.runs*j.product().Quantity)*averages[j.product().TypeID]) - j.cost
		if sortBy == profitPerHour {
			j.estimate /= max(j.hours, 1./3600)
		}
		jobs = append(jobs, j)
	}
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(b.estimate, a.estimate), cmp.Compare(a.bp.ID, b.bp.ID))
	})

	// Prices are asked for one item at a time, so only for the likeliest.
	ask := map[int32]bool{}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		need := maps.Clone(ask)
		need[j.product().TypeID] = true
		for m := range j.materials {
			need[m] = true
		}
		if len(need) > market.MaxTypes {
			out.NotCompared++
			return true
		}
		ask = need
		return false
	})
	var products, materials []int32
	for _, j := range jobs {
		products = append(products, j.product().TypeID)
		materials = slices.AppendSeq(materials, maps.Keys(j.materials))
	}
	t, err := d.trade(ctx, ctx, c, products, materials, &out.answered)
	if err != nil {
		return out, err
	}
	item, err := d.jobNames(ctx, jobs)
	if err != nil {
		return out, err
	}
	partial := 0
	for _, j := range jobs {
		r, ok := c.figures(j, t, item)
		if !ok {
			out.Unpriced = append(out.Unpriced, r.Item)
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
	slices.Sort(out.Unpriced)
	out.Unpriced, _ = capped(out.Unpriced, mostUnpriced)
	slices.SortStableFunc(out.Results, func(a, b profitOut) int {
		if sortBy == profitPerHour {
			return cmp.Compare(b.PerHour, a.PerHour)
		}
		return cmp.Compare(b.Profit, a.Profit)
	})
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 20, 100))
	var shown []int32
	for _, r := range out.Results {
		shown = append(shown, r.product)
	}
	histories := d.historyAt(ctx, c.to, shown, &out.answered)
	for i := range out.Results {
		r := &out.Results[i]
		if h, ok := histories[r.product]; ok {
			r.demand(h.Over(demandDays, d.now()))
		}
	}
	return out, nil
}

// demand notes what a region trades of the product.
func (r *profitOut) demand(p market.Period) {
	v := isk(p.PerDay)
	r.DailyVolume = &v
	if p.PerDay > 0 {
		days := isk(float64(r.Quantity) / p.PerDay)
		r.DaysToSell = &days
	}
}

// plan works out what so many runs take, or as many as a copy has.
func (c costs) plan(j *job, runs int64) {
	if j.runs = runs; j.print.runs > 0 {
		j.runs = min(j.runs, j.print.runs)
	}
	f, _ := c.facility(j.bp.Activity == store.Reaction)
	j.materials = map[int32]int64{}
	for m, n := range j.bp.Materials {
		j.materials[m] = industry.Material(n, j.runs, j.print.me, f.Material)
	}
	j.hours = float64(j.runs) * c.seconds(j.bp, j.print.te, j.who.levels) / 3600 * cmp.Or(j.pace, 1)
	j.cost, j.complete = c.jobCost(j.bp, j.runs)
}

// traded is what is needed to know about items to compute with.
type traded struct {
	materials, products map[int32]market.Book
	types               map[int32]store.RefType
}

// trade asks for the orders for materials and products where they are traded.
// ask bounds only what is asked of EVE: when that takes too long, books are
// missing, but what is known here must still be had.
func (d *deps) trade(ctx, ask context.Context, c costs, products, materials []int32, a *answered) (t traded, err error) {
	if t.types, err = d.ref.Types(ctx, slices.Concat(products, materials)); err != nil {
		return t, err
	}
	unique := func(ids []int32) []int32 { return slices.Compact(slices.Sorted(slices.Values(ids))) }
	a.together(
		func(a *answered) { t.materials = d.booksAt(ask, c.from, unique(materials), a) },
		func(a *answered) { t.products = d.booksAt(ask, c.to, unique(products), a) })
	return t, nil
}

// unanswered is whether EVE did not say what the product or a material costs,
// which is not the same as that nobody offers it.
func (t traded) unanswered(j job) bool {
	if _, ok := t.products[j.product().TypeID]; !ok {
		return true
	}
	for m := range j.materials {
		if _, ok := t.materials[m]; !ok {
			return true
		}
	}
	return false
}

// jobNames names the products and skills of jobs.
func (d *deps) jobNames(ctx context.Context, jobs []job) (func(int32) string, error) {
	var types []int32
	for _, j := range jobs {
		types = append(types, j.product().TypeID)
		types = slices.AppendSeq(types, maps.Keys(j.bp.Skills))
		types = slices.AppendSeq(types, maps.Keys(j.materials))
	}
	return typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
}

// figures is what a job costs and earns. ok is false when the product or a
// material has no price.
func (c costs) figures(j job, t traded, item func(int32) string) (r profitOut, ok bool) {
	p := j.product()
	r = profitOut{Item: item(p.TypeID), Owner: j.print.owner.name, Kind: j.print.kind, ME: j.print.me, TE: j.print.te, Runs: j.runs, Quantity: j.runs * p.Quantity, JobCost: j.cost, product: p.TypeID, uses: make(map[int32]used, len(j.materials))}
	revenue, unsold, priced := c.revenue(t.products[p.TypeID], r.Quantity)
	if j.most > 0 && !c.productBuy {
		revenue = min(revenue, j.most*float64(r.Quantity))
	}
	r.Unsold = unsold
	var m3 float64
	for _, m := range slices.Sorted(maps.Keys(j.materials)) {
		n := j.materials[m]
		cost, short, offered := c.materialsCost(t.materials[m], n)
		priced = priced && offered
		if short > 0 {
			r.Scarce = append(r.Scarce, item(m))
		}
		r.Materials += cost
		r.uses[m] = used{n, cost}
		m3 += packaged(t.types[m]) * float64(n)
	}
	if !priced {
		return r, false
	}
	r.Hauling = isk(c.hauled(c.from, m3) + c.hauled(c.to, packaged(t.types[p.TypeID])*float64(r.Quantity)))
	r.Revenue = isk(revenue)
	r.Fees = isk(r.Revenue - c.afterFees(r.Revenue))
	r.Materials = isk(r.Materials)
	r.Profit = isk(r.Revenue - r.Fees - r.Materials - r.JobCost - r.Hauling)
	if spent := r.Materials + r.JobCost + r.Hauling; spent > 0 {
		r.MarginPercent = math.Round(r.Profit/spent*1000) / 10
	}
	r.Time = FormatDuration(industry.Duration(j.hours * 3600))
	if j.hours > 0 {
		r.PerHour = isk(r.Profit / j.hours)
	}
	for _, id := range j.who.lacks(j.bp.Skills) {
		r.Lacks = append(r.Lacks, fmt.Sprintf("%s %d", item(id), j.bp.Skills[id]))
	}
	return r, true
}

// compared are the blueprints to compare, by ID: those named, or else all own.
func (d *deps) compared(ctx context.Context, items string, own map[int32]usedPrint, a *answered) (map[int32]store.RefBlueprint, error) {
	names := strings.FieldsFunc(items, func(r rune) bool { return r == ',' || r == '\n' })
	names = slices.DeleteFunc(names, func(n string) bool { return strings.TrimSpace(n) == "" })
	if len(names) == 0 {
		return d.ref.Blueprints(ctx, slices.Collect(maps.Keys(own)))
	}
	if len(names) > mostCompared {
		return nil, userErrorf("that is %d items; give at most %d", len(names), mostCompared)
	}
	out := map[int32]store.RefBlueprint{}
	for _, n := range names {
		b, err := d.blueprintFor(ctx, n)
		var ue userError
		if errors.As(err, &ue) {
			a.note("%v", ue)
			continue
		}
		if err != nil {
			return nil, err
		}
		out[b.ID] = b
	}
	return out, nil
}
