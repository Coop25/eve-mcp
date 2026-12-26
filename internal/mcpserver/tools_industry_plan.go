package mcpserver

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	mostBuilt = 1_000_000
	mostDepth = 10
	longJob   = 30 * 24 * 3600 // seconds; EVE starts no longer one, unless of a single run
)

type buildPlanIn struct {
	Item        string `json:"item" jsonschema:"the item to build, or its blueprint"`
	Quantity    int64  `json:"quantity,omitempty" jsonschema:"how many, default 1"`
	Characters  string `json:"characters,omitempty" jsonschema:"whose blueprints, stock and skills count: a character name, an account label, or all (the default)"`
	ME          *int   `json:"me,omitempty" jsonschema:"material efficiency of the item's blueprint, 0 to 10; default: the best one owned, else 0, or 2 when it is invented"`
	TE          *int   `json:"te,omitempty" jsonschema:"time efficiency of it, 0 to 20; default like me, or 4 when it is invented"`
	Depth       int    `json:"depth,omitempty" jsonschema:"0 (the default): buy all components; 1: build those the item is made of; up to 10: theirs too"`
	Reactions   bool   `json:"reactions,omitempty" jsonschema:"also run reactions for components, not only manufacturing; default false"`
	IgnoreStock bool   `json:"ignore_stock,omitempty" jsonschema:"plan as if nothing were in stock; default false"`
	costsIn
}

type planJob struct {
	Item      string  `json:"item"`
	Activity  string  `json:"activity"`
	Runs      int64   `json:"runs" jsonschema:"in all"`
	Jobs      int64   `json:"jobs" jsonschema:"how many jobs they are split into"`
	Quantity  int64   `json:"quantity" jsonschema:"how many are made"`
	Spare     int64   `json:"spare,omitempty" jsonschema:"how many of them are not needed"`
	ME        int     `json:"me"`
	TE        int     `json:"te"`
	Blueprint string  `json:"blueprint" jsonschema:"original, copy, assumed as given, or none owned"`
	Owner     string  `json:"owner,omitempty"`
	JobCost   float64 `json:"job_cost"`
	Time      string  `json:"time" jsonschema:"of all its jobs one after the other"`
}

type planItem struct {
	Item      string  `json:"item"`
	Quantity  int64   `json:"quantity"`
	UnitPrice float64 `json:"unit_price,omitempty" jsonschema:"on average, going through several orders where it takes them; absent when it is not on offer where materials are bought"`
	Total     float64 `json:"total,omitempty"`
	VolumeM3  float64 `json:"volume_m3"`
	CanBuild  bool    `json:"can_be_built,omitempty" jsonschema:"a greater depth, or reactions, would make it instead"`
}

type planSkill struct {
	Skill string `json:"skill"`
	Have  int    `json:"have"`
	Need  int    `json:"need"`
}

type planWorker struct {
	Character string      `json:"character"`
	Missing   []planSkill `json:"missing"`
}

type planSums struct {
	ToBuy        float64 `json:"to_buy"`
	ToBuyM3      float64 `json:"to_buy_m3"`
	FromStock    float64 `json:"from_stock" jsonschema:"what the stock used would cost to buy"`
	JobCosts     float64 `json:"job_costs"`
	Hauling      float64 `json:"hauling,omitempty" jsonschema:"of what is to buy and of the product; absent when no price for hauling was given"`
	Cost         float64 `json:"cost" jsonschema:"all of the above"`
	CostEach     float64 `json:"cost_each"`
	ProductValue float64 `json:"product_value,omitempty" jsonschema:"where products are sold, after fees; absent when it has no price there"`
	Profit       float64 `json:"profit,omitempty" jsonschema:"product_value less cost; absent when a price is missing"`
}

type buildPlanOut struct {
	Item          string       `json:"item"`
	Quantity      int64        `json:"quantity" jsonschema:"how many are made; blueprints that give several per run can make more than asked"`
	Jobs          []planJob    `json:"jobs" jsonschema:"the item first; what it needs comes after it and is made before it"`
	JobsOmitted   int          `json:"jobs_omitted"`
	Shopping      []planItem   `json:"shopping_list" jsonschema:"the most expensive first"`
	ShopOmitted   int          `json:"shopping_omitted"`
	Stock         []planItem   `json:"from_stock"`
	StockOmitted  int          `json:"stock_omitted"`
	Sums          planSums     `json:"sums"`
	TimeFor       string       `json:"time_for" jsonschema:"the character whose skills the times are for"`
	JobTime       string       `json:"job_time" jsonschema:"of all jobs one after the other"`
	ShortestTime  string       `json:"shortest_time" jsonschema:"with a free slot for every job"`
	MissingSkills []planWorker `json:"missing_skills" jsonschema:"for all jobs of the plan; empty for who can run them all"`
	Assumptions   []string     `json:"assumptions"`
	tradePlaces
	answered
}

func (d *deps) buildPlan(ctx context.Context, in buildPlanIn) (buildPlanOut, error) {
	out := buildPlanOut{Jobs: []planJob{}, Shopping: []planItem{}, Stock: []planItem{}, MissingSkills: []planWorker{}}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	quantity := cmp.Or(in.Quantity, 1)
	switch {
	case quantity < 1 || quantity > mostBuilt:
		return out, userErrorf("quantity must be from 1 to %d", mostBuilt)
	case in.Depth < 0 || in.Depth > mostDepth:
		return out, userErrorf("depth must be from 0 to %d", mostDepth)
	case in.ME != nil && (*in.ME < 0 || *in.ME > 10), in.TE != nil && (*in.TE < 0 || *in.TE > 20):
		return out, userError("me must be from 0 to 10 and te from 0 to 20")
	}
	root, err := d.blueprintFor(ctx, in.Item)
	if err != nil {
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
	blueprints, err := d.recipes(ctx, root, in.Depth, in.Reactions)
	if err != nil {
		return out, err
	}
	stock := map[int32]int64{}
	if !in.IgnoreStock {
		if stock, err = d.stock(ctx, in.Characters, &out.answered); err != nil {
			return out, err
		}
	}

	product := root.Products[0].TypeID
	who := c.ablest(people, root)
	own, copyRuns := ownPrints(people)
	prints := map[int32]usedPrint{} // by product
	recipes := map[int32]industry.Recipe{}
	for id, b := range blueprints {
		p, ok := own[b.ID]
		if !ok {
			p = unowned(b)
			p.kind = "none owned"
		}
		if id == product && (in.ME != nil || in.TE != nil) {
			if in.ME != nil {
				p.me = *in.ME
			}
			if in.TE != nil {
				p.te = *in.TE
			}
			p.kind, p.runs, p.owner = "assumed as given", 0, worker{}
		}
		prints[id] = p
		recipes[id] = industry.Recipe{Blueprint: b.ID, Reaction: b.Activity == store.Reaction, Product: id, PerRun: b.Products[0].Quantity, Materials: b.Materials}
	}
	plan := industry.Make(product, quantity, recipes, stock, func(r industry.Recipe) industry.How {
		p := prints[r.Product]
		f, _ := c.facility(r.Reaction)
		return industry.How{ME: p.me, MaxRuns: p.runs, Material: f.Material, Seconds: c.seconds(blueprints[r.Product], p.te, who.levels)}
	})

	// Names, volumes and prices of everything in it.
	need := map[int32]int{}
	ids := []int32{product}
	for _, j := range plan.Jobs {
		ids = append(ids, j.Product)
		for id, level := range blueprints[j.Product].Skills {
			need[id] = max(need[id], level)
		}
	}
	bought := slices.Concat(slices.Collect(maps.Keys(plan.Buy)), slices.Collect(maps.Keys(plan.Stock)))
	ids = slices.Concat(ids, bought, slices.Collect(maps.Keys(need)))
	types, err := d.ref.Types(ctx, ids)
	if err != nil {
		return out, err
	}
	item, err := typeNames(ctx, d.ref, ids, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	makeable, err := d.ref.MadeBy(ctx, bought)
	if err != nil {
		return out, err
	}
	averages := d.averages(ctx)
	worth := func(id int32) float64 { return float64(plan.Buy[id]+plan.Stock[id]) * averages[id] }
	slices.SortFunc(bought, func(a, b int32) int { return cmp.Or(cmp.Compare(worth(b), worth(a)), cmp.Compare(a, b)) })
	ask := slices.Compact(bought)
	if n := len(ask) - (market.MaxTypes - 1); n > 0 {
		out.note("prices are only given for the %d most expensive materials", market.MaxTypes-1)
		ask = ask[:market.MaxTypes-1]
	}
	prices := d.booksAt(ctx, c.from, ask, &out.answered)
	sold := d.booksAt(ctx, c.to, []int32{product}, &out.answered)

	out.Item, out.Assumptions, out.tradePlaces = item(product), c.assumptions, c.places()
	var short, long, partial int
	var total float64
	for _, j := range plan.Jobs {
		b, p := blueprints[j.Product], prints[j.Product]
		made := j.Runs * j.PerRun
		cost, complete := c.jobCost(b, j.Runs)
		if !complete {
			partial++
		}
		if runs, limited := copyRuns[b.ID]; limited && p.kind == copied && runs < j.Runs {
			short++
		}
		if j.PerJob > 1 && j.Longest > longJob {
			long++
		}
		out.Jobs = append(out.Jobs, planJob{Item: item(j.Product), Activity: b.Activity, Runs: j.Runs, Jobs: j.Jobs, Quantity: made, Spare: made - j.Needed,
			ME: p.me, TE: p.te, Blueprint: p.kind, Owner: p.owner.name, JobCost: cost, Time: FormatDuration(industry.Duration(j.Seconds))})
		out.Sums.JobCosts += cost
		total += j.Seconds
	}
	out.Quantity = out.Jobs[0].Quantity
	unpriced, scarce := 0, 0
	items := func(from map[int32]int64) (rows []planItem, sum, volume float64) {
		for id, n := range from {
			total, less, ok := c.materialsCost(prices[id], n)
			if !ok {
				unpriced++
			} else if less > 0 {
				scarce++
			}
			unit := total / float64(n)
			_, more := makeable[id]
			r := planItem{Item: item(id), Quantity: n, UnitPrice: isk(unit), Total: isk(total), VolumeM3: isk(packaged(types[id]) * float64(n)), CanBuild: more}
			sum, volume = sum+r.Total, volume+r.VolumeM3
			rows = append(rows, r)
		}
		slices.SortFunc(rows, func(a, b planItem) int { return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(a.Item, b.Item)) })
		return rows, sum, volume
	}
	s := &out.Sums
	out.Shopping, s.ToBuy, s.ToBuyM3 = items(plan.Buy)
	out.Stock, s.FromStock, _ = items(plan.Stock)
	s.ToBuy, s.ToBuyM3, s.FromStock = isk(s.ToBuy), isk(s.ToBuyM3), isk(s.FromStock)
	s.Hauling = isk(c.hauled(c.from, s.ToBuyM3) + c.hauled(c.to, packaged(types[product])*float64(out.Quantity)))
	s.Cost = isk(s.ToBuy + s.FromStock + s.JobCosts + s.Hauling)
	s.CostEach = isk(s.Cost / float64(out.Quantity))
	revenue, unsold, _ := c.revenue(sold[product], out.Quantity)
	s.ProductValue = isk(c.afterFees(revenue))
	if unsold > 0 {
		out.note("the buy orders in %s do not take %d of the products; those count as worth nothing", c.to.short(), unsold)
	}
	if scarce > 0 {
		out.note("%d materials are not on offer in %s in that quantity; the rest counts at the highest price there", scarce, c.from.short())
	}
	if unpriced > 0 {
		out.note("%d materials have no price, so the cost is too low", unpriced)
	} else if s.ProductValue > 0 {
		s.Profit = isk(s.ProductValue - s.Cost)
	}
	if short > 0 {
		out.note("the copies owned do not have enough runs for %d of the items; their jobs are planned as if there were more copies", short)
	}
	if long > 0 {
		out.note("%d of the jobs would take over 30 days, which EVE does not allow: split them, which can take a little more material", long)
	}
	if partial > 0 {
		out.note("some materials have no adjusted price, so the job cost of %d items is too low", partial)
	}
	out.Jobs, out.JobsOmitted = capped(out.Jobs, 60)
	out.Shopping, out.ShopOmitted = capped(out.Shopping, 100)
	out.Stock, out.StockOmitted = capped(out.Stock, 60)

	out.TimeFor = who.name
	out.JobTime, out.ShortestTime = FormatDuration(industry.Duration(total)), FormatDuration(industry.Duration(plan.Shortest))
	for _, w := range people {
		if !w.known {
			continue
		}
		p := planWorker{Character: w.name, Missing: []planSkill{}}
		for _, id := range w.lacks(need) {
			p.Missing = append(p.Missing, planSkill{Skill: item(id), Have: w.levels[id], Need: need[id]})
		}
		out.MissingSkills = append(out.MissingSkills, p)
	}
	return out, nil
}

// recipes are the blueprints, by product, for an item and so many levels of
// what it is made of.
func (d *deps) recipes(ctx context.Context, root store.RefBlueprint, depth int, reactions bool) (map[int32]store.RefBlueprint, error) {
	out := map[int32]store.RefBlueprint{root.Products[0].TypeID: root}
	next := slices.Collect(maps.Keys(root.Materials))
	for ; depth > 0 && len(next) > 0; depth-- {
		found, err := d.ref.MadeBy(ctx, next)
		if err != nil {
			return nil, err
		}
		next = nil
		for id, b := range found {
			if _, ok := out[id]; ok || b.Activity == store.Reaction && !reactions {
				continue
			}
			out[id] = b
			next = slices.AppendSeq(next, maps.Keys(b.Materials))
		}
	}
	return out, nil
}

// stock is what characters have lying around, wherever it is.
func (d *deps) stock(ctx context.Context, arg string, a *answered) (map[int32]int64, error) {
	var of answered
	docs, err := docsOf[esidata.Assets](ctx, d, arg, &of, "assets")
	if err != nil {
		return nil, err
	}
	a.Notes = append(a.Notes, of.Notes...)
	if of.DataAsOf != never && (a.DataAsOf == never || of.DataAsOf < a.DataAsOf) {
		a.DataAsOf = of.DataAsOf // both of the same format, so text compares like time
	}
	out := map[int32]int64{}
	for _, o := range docs {
		for _, i := range o.doc.Items {
			// Assembled ships and the like cannot go into a job.
			if !i.Singleton && (i.BlueprintCopy == nil || !*i.BlueprintCopy) && i.LocationFlag != "AssetSafety" {
				out[i.TypeID] += i.Quantity
			}
		}
	}
	if len(docs) > 0 {
		a.note("stock counts wherever it is, at the time of data_as_of; search_assets tells where")
	}
	return out, nil
}
