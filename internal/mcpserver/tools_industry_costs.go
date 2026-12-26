package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	defaultSystem = "Jita"
	defaultTax    = 0.25 // percent, of NPC stations
)

// costsIn is what a person can assume about costs.
type costsIn struct {
	System      string   `json:"system,omitempty" jsonschema:"solar system the jobs run in, for its cost index; default Jita. It does not change where things are bought and sold"`
	Facility    string   `json:"facility,omitempty" jsonschema:"where the jobs run, for its bonuses: station (the default), raitaru, azbel or sotiyo for manufacturing, athanor or tatara for reactions"`
	RigMaterial float64  `json:"rig_material_percent,omitempty" jsonschema:"material saved by the rigs of that structure, in percent, with the bonus of its security space; default 0"`
	RigTime     float64  `json:"rig_time_percent,omitempty" jsonschema:"time saved by its rigs, in percent; default 0"`
	FacilityTax *float64 `json:"facility_tax_percent,omitempty" jsonschema:"default 0.25, as in NPC stations"`
	MaterialsAt string   `json:"materials_at,omitempty" jsonschema:"sell (the default): bought at once from sell orders; buy: with buy orders"`
	ProductAt   string   `json:"product_at,omitempty" jsonschema:"sell (the default): sold with sell orders; buy: at once to buy orders"`
	SalesTax    *float64 `json:"sales_tax_percent,omitempty" jsonschema:"default: from the best Accounting skill of the characters"`
	BrokerFee   *float64 `json:"broker_fee_percent,omitempty" jsonschema:"for orders; default: from the best Broker Relations skill, without standings"`
	BuyIn       string   `json:"buy_materials_in,omitempty" jsonschema:"where materials are bought, default Jita: a trade hub (Jita, Amarr, Dodixie, Rens or Hek, which mean their main station), a region, solar system or station by name or ID; write region:, system: or station: before a name to say which is meant"`
	SellIn      string   `json:"sell_products_in,omitempty" jsonschema:"where products are sold, default Jita; like buy_materials_in"`
	HaulPerM3   float64  `json:"haul_isk_per_m3,omitempty" jsonschema:"what hauling costs per m3, for materials and products that are not traded in the system the jobs run in; default 0"`
}

// costs are costsIn made ready to compute with. Shares are of 1.
type costs struct {
	making, reacting        industry.Facility
	index                   market.CostIndex
	adjusted                map[int32]float64
	tax, salesTax, broker   float64
	materialBuy, productBuy bool
	skills                  map[int32]store.RefSkill
	system                  store.RefSystem // where the jobs run
	from, to                marketPlace     // where materials are bought and products sold
	haul                    float64         // ISK per m3
	assumptions             []string
}

func (d *deps) costs(ctx context.Context, in costsIn, people []worker, a *answered) (c costs, err error) {
	for name, p := range map[string]float64{"rig_material_percent": in.RigMaterial, "rig_time_percent": in.RigTime,
		"facility_tax_percent": deref(in.FacilityTax), "sales_tax_percent": deref(in.SalesTax), "broker_fee_percent": deref(in.BrokerFee)} {
		if !(p >= 0 && p <= 100) {
			return c, userErrorf("%s must be from 0 to 100", name)
		}
	}
	for name, at := range map[string]struct {
		text string
		buy  *bool
	}{"materials_at": {in.MaterialsAt, &c.materialBuy}, "product_at": {in.ProductAt, &c.productBuy}} {
		switch strings.ToLower(strings.TrimSpace(at.text)) {
		case "", "sell":
		case "buy":
			*at.buy = true
		default:
			return c, userErrorf("%s must be sell or buy", name)
		}
	}
	if !(in.HaulPerM3 >= 0) {
		return c, userError("haul_isk_per_m3 must not be negative")
	}
	c.haul = in.HaulPerM3
	if c.from, err = d.place(ctx, in.BuyIn); err != nil {
		return c, err
	}
	if c.to, err = d.place(ctx, in.SellIn); err != nil {
		return c, err
	}
	facility := cmp.Or(strings.ToLower(strings.TrimSpace(in.Facility)), "station")
	making, ok := industry.Facilities(false)[facility]
	if !ok {
		return c, userError("facility must be station, raitaru, azbel, sotiyo, athanor or tatara")
	}
	c.making, c.reacting = making, industry.Facilities(true)[facility]
	rigged := &c.making
	if facility == "athanor" || facility == "tatara" {
		rigged = &c.reacting
	}
	if in.RigMaterial > 0 || in.RigTime > 0 {
		if facility == "station" {
			return c, userError("stations have no rigs; name the facility")
		}
		rigged.Material *= 1 - in.RigMaterial/100
		rigged.Time *= 1 - in.RigTime/100
	}

	system, ok, err := d.ref.SystemByName(ctx, cmp.Or(strings.TrimSpace(in.System), defaultSystem))
	if err != nil {
		return c, err
	}
	if !ok {
		return c, userError("unknown solar system; give its full name")
	}
	c.system = system
	name := security.Sanitize(system.Name)
	indices, err := d.market.CostIndices(ctx)
	if err != nil {
		a.note("EVE's cost indices are not available now, so job costs are too low")
	} else if c.index, ok = indices[system.ID]; !ok {
		a.note("EVE gives no cost index for %s, so job costs are too low", name)
	}
	if c.adjusted, err = d.market.Adjusted(ctx); err != nil {
		a.note("EVE's adjusted prices are not available now, so there are no job costs")
	}
	if c.skills, err = d.ref.RefSkills(ctx); err != nil {
		return c, err
	}

	accounting, relations := 0, 0
	for _, p := range people {
		accounting, relations = max(accounting, p.levels[industry.SkillAccounting]), max(relations, p.levels[industry.SkillBrokerRelations])
	}
	c.tax, c.salesTax, c.broker = defaultTax/100, industry.SalesTax(accounting), industry.BrokerFee(relations)
	for _, o := range []struct {
		given *float64
		to    *float64
	}{{in.FacilityTax, &c.tax}, {in.SalesTax, &c.salesTax}, {in.BrokerFee, &c.broker}} {
		if o.given != nil {
			*o.to = *o.given / 100
		}
	}
	say := func(format string, args ...any) { c.assumptions = append(c.assumptions, fmt.Sprintf(format, args...)) }
	say("jobs run in %s (cost index: manufacturing %.2f%%, reactions %.2f%%) in a %s, rigs save %g%% material and %g%% time", name, c.index.Manufacturing*100, c.index.Reaction*100, facility, in.RigMaterial, in.RigTime)
	say("facility tax %.3g%%, SCC surcharge %.3g%%; Alpha clones pay a little more", c.tax*100, industry.SCCSurcharge*100)
	say("sales tax %.4g%%, broker's fee %.3g%% for orders", c.salesTax*100, c.broker*100)
	how := map[bool]string{false: "sell", true: "buy"}
	say("materials at the %s price in %s, products at the %s price in %s", how[c.materialBuy], c.from.short(), how[c.productBuy], c.to.short())
	if c.haul > 0 {
		say("hauling %g ISK per m3 for what is not traded in %s", c.haul, name)
	} else {
		say("hauling is not counted")
	}
	return c, nil
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func (c costs) facility(reaction bool) (industry.Facility, float64) {
	if reaction {
		return c.reacting, c.index.Reaction
	}
	return c.making, c.index.Manufacturing
}

// unitCost is what one of a material costs, 0 when nobody offers it.
func (c costs) unitCost(q market.Quote) float64 {
	if c.materialBuy {
		return q.Buy * (1 + c.broker)
	}
	return q.Sell
}

// unitPrice is what one of a product brings, 0 when nobody wants it.
func (c costs) unitPrice(q market.Quote) float64 {
	if c.productBuy {
		return q.Buy
	}
	return q.Sell
}

// afterFees is what is left of a sale.
func (c costs) afterFees(revenue float64) float64 {
	if c.productBuy {
		return revenue * (1 - c.salesTax)
	}
	return revenue * (1 - c.salesTax - c.broker)
}

// seconds is how long one run of a blueprint takes somebody.
func (c costs) seconds(b store.RefBlueprint, te int, levels map[int32]int) float64 {
	reaction := b.Activity == store.Reaction
	f, _ := c.facility(reaction)
	return industry.Seconds(b.Seconds, te, f.Time, industry.SkillTime(reaction, levels, b.Skills, func(id int32) float64 { return c.skills[id].JobTimeBonus }))
}

// jobCost is what starting these runs costs. complete is false when a material
// has no adjusted price.
func (c costs) jobCost(b store.RefBlueprint, runs int64) (cost float64, complete bool) {
	value, missing := industry.Value(b.Materials, runs, c.adjusted)
	f, index := c.facility(b.Activity == store.Reaction)
	return industry.JobCost(value, index, f.Cost, c.tax), len(missing) == 0
}

// worker is a character who can run jobs.
type worker struct {
	id     int64
	name   string
	levels map[int32]int
	known  bool // whether the levels are
	prints []esidata.Blueprint
}

// workers are the characters an argument means, with skills and blueprints as
// far as they are known.
func (d *deps) workers(ctx context.Context, arg string, a *answered) ([]worker, error) {
	docs, err := docsOf[[]esidata.Blueprint](ctx, d, arg, a, "blueprints")
	if err != nil {
		return nil, err
	}
	chars, err := d.resolve(ctx, arg)
	if err != nil {
		return nil, err
	}
	d.freshen(ctx, chars, "skills")
	var out []worker
	for _, c := range chars {
		w := worker{id: c.ID, name: security.Sanitize(c.Name)}
		if i := slices.IndexFunc(docs, func(o ownDoc[[]esidata.Blueprint]) bool { return o.char.ID == c.ID }); i >= 0 {
			w.prints = docs[i].doc
		}
		if w.levels, w.known, err = d.levels(ctx, c); err != nil {
			return nil, err
		}
		if !w.known {
			a.note("the skills of %s have not been synced yet; its jobs are computed as without any", w.name)
		}
		out = append(out, w)
	}
	return out, nil
}

// lacks are the skills that somebody does not have for a job.
func (w worker) lacks(need map[int32]int) (out []int32) {
	for _, id := range slices.Sorted(maps.Keys(need)) {
		if w.levels[id] < need[id] {
			out = append(out, id)
		}
	}
	return out
}

// ablest is who lacks the fewest skills for a blueprint, then who is fastest.
func (c costs) ablest(people []worker, b store.RefBlueprint) worker {
	if len(people) == 0 {
		return worker{}
	}
	return slices.MinFunc(people, func(x, y worker) int {
		return cmp.Or(cmp.Compare(len(x.lacks(b.Skills)), len(y.lacks(b.Skills))), cmp.Compare(c.seconds(b, 0, x.levels), c.seconds(b, 0, y.levels)))
	})
}

// usedPrint is a blueprint as a job would use it.
type usedPrint struct {
	me, te int
	runs   int64 // of a copy, else 0
	kind   string
	owner  worker
}

// better is the one that needs less, or else is no copy, or else is faster.
func better(a, b usedPrint) int {
	return cmp.Or(cmp.Compare(b.me, a.me), cmp.Compare(min(1, a.runs), min(1, b.runs)), cmp.Compare(b.te, a.te), cmp.Compare(b.runs, a.runs), cmp.Compare(a.owner.name, b.owner.name))
}

// ownPrints are the best of the blueprints of each type these people have, and
// how many runs the copies have if there is no original.
func ownPrints(people []worker) (best map[int32]usedPrint, runs map[int32]int64) {
	best, runs = map[int32]usedPrint{}, map[int32]int64{}
	originals := map[int32]bool{}
	for _, w := range people {
		for _, b := range w.prints {
			p := usedPrint{me: b.MaterialEfficiency, te: b.TimeEfficiency, kind: original, owner: w}
			if b.Quantity == -2 {
				p.kind, p.runs = copied, b.Runs
				runs[b.TypeID] += b.Runs
			} else {
				originals[b.TypeID] = true
			}
			if old, ok := best[b.TypeID]; !ok || better(p, old) < 0 {
				best[b.TypeID] = p
			}
		}
	}
	for id := range originals {
		delete(runs, id)
	}
	return best, runs
}

// unowned is a blueprint nobody has, as it can be had: bought unresearched, or
// invented without a decryptor.
func unowned(b store.RefBlueprint) usedPrint {
	if b.Invented {
		return usedPrint{me: 2, te: 4}
	}
	return usedPrint{}
}

// materialsCost is what so many of a material cost, going through several sell
// orders where it takes them. What is not on offer counts at the price of the
// last one; short is how many that are. ok is false when nobody offers any.
func (c costs) materialsCost(b market.Book, n int64) (cost float64, short int64, ok bool) {
	if c.materialBuy {
		unit := c.unitCost(b.Quote())
		return unit * float64(n), 0, unit > 0
	}
	f := b.Take(n, false)
	short = n - f.Quantity
	return f.Total + float64(short)*f.Worst, short, f.Quantity > 0
}

// revenue is what so many of a product bring before fees. unsold are those that
// no buy order takes, and bring nothing; sell orders are assumed to sell.
func (c costs) revenue(b market.Book, n int64) (sum float64, unsold int64, ok bool) {
	if !c.productBuy {
		unit := c.unitPrice(b.Quote())
		return unit * float64(n), 0, unit > 0
	}
	f := b.Take(n, true)
	return f.Total, n - f.Quantity, f.Quantity > 0
}

// hauled is what bringing something between its market and the jobs costs.
func (c costs) hauled(at marketPlace, m3 float64) float64 {
	if at.system != 0 && at.system == c.system.ID {
		return 0
	}
	return m3 * c.haul
}

// tradePlaces says where everything happens.
type tradePlaces struct {
	MadeIn madeIn   `json:"jobs_run_in"`
	BuyIn  placeOut `json:"materials_bought_in"`
	SellIn placeOut `json:"products_sold_in"`
}

type madeIn struct {
	System        string  `json:"system"`
	SystemID      int64   `json:"system_id"`
	Security      float64 `json:"security"`
	Manufacturing float64 `json:"manufacturing_index_percent" jsonschema:"system cost index; 0 when EVE gives none"`
	Reaction      float64 `json:"reaction_index_percent"`
}

func (c costs) places() tradePlaces {
	return tradePlaces{madeIn{security.Sanitize(c.system.Name), c.system.ID, shownSecurity(c.system.Security), isk(c.index.Manufacturing * 100), isk(c.index.Reaction * 100)}, c.from.out(), c.to.out()}
}

func packaged(t store.RefType) float64 { return cmp.Or(t.PackagedVolume, t.Volume) }

func (d *deps) needRef(ctx context.Context) error {
	build, err := d.ref.RefBuild(ctx)
	if err == nil && build == "" {
		err = userError("reference data not loaded yet; try again in a few minutes")
	}
	return err
}

// blueprintFor finds what makes an item, named itself or by its blueprint. A
// userError says why there is nothing.
func (d *deps) blueprintFor(ctx context.Context, name string) (store.RefBlueprint, error) {
	t, ok, err := d.ref.TypeByName(ctx, name)
	if err != nil {
		return store.RefBlueprint{}, err
	}
	if !ok {
		return store.RefBlueprint{}, userErrorf("unknown item %q", security.Sanitize(name))
	}
	found, err := d.ref.MadeBy(ctx, []int32{t.ID})
	if err == nil && len(found) == 0 {
		found, err = d.ref.Blueprints(ctx, []int32{t.ID})
	}
	if err != nil {
		return store.RefBlueprint{}, err
	}
	b, ok := found[t.ID]
	if !ok {
		return b, userErrorf("%s cannot be manufactured or made in a reaction", security.Sanitize(t.Name))
	}
	return b, nil
}
