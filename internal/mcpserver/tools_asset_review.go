package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	marketdata "github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	blueprintCategory = 9
	mostSellChecked   = 60
	smallPlace        = 50_000_000 // ISK, below which a place is worth clearing
)

type reviewAssetsIn struct {
	Characters string  `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Keep       string  `json:"keep,omitempty" jsonschema:"items not to suggest selling, by a part of their name or group, separated by commas, such as Tritanium, Mineral"`
	SellIn     string  `json:"sell_in,omitempty" jsonschema:"where things would be sold, default Jita: a trade hub, region, solar system or station"`
	MinValue   float64 `json:"min_value,omitempty" jsonschema:"leave out what is worth less ISK, default 1000000"`
	Limit      int     `json:"limit,omitempty" jsonschema:"most rows in each list, default 15, at most 50"`

	onlySell bool // leave out the way round to scattered things, which takes asking about danger
}

type sellRow struct {
	Item      string   `json:"item"`
	Quantity  int64    `json:"quantity"`
	Where     []string `json:"where"`
	Now       float64  `json:"sell_now" jsonschema:"ISK from today's buy orders, after sales tax; 0 when nobody buys"`
	Unsold    int64    `json:"not_wanted_now,omitempty" jsonschema:"of the quantity, how many no buy order takes"`
	Order     float64  `json:"sell_order" jsonschema:"ISK with sell orders at the lowest price there, after tax and broker's fee"`
	Days      *float64 `json:"days_to_sell,omitempty" jsonschema:"with sell orders, at 10% of the region's trade"`
	Liquidity string   `json:"liquidity,omitempty"`
	Advice    string   `json:"advice"`
}

type spareShip struct {
	Ship   string   `json:"ship"`
	Count  int      `json:"count"`
	Unfit  int      `json:"without_modules" jsonschema:"how many of them have nothing fitted"`
	Value  float64  `json:"value" jsonschema:"of the hulls"`
	Owners []string `json:"where"`
}

type clearRow struct {
	Location string  `json:"location"`
	System   string  `json:"system,omitempty"`
	Value    float64 `json:"value"`
	M3       float64 `json:"m3" jsonschema:"packaged"`
	Stacks   int     `json:"stacks"`
	Jumps    *int    `json:"jumps_from_last,omitempty" jsonschema:"from the place before it, the first from the base"`
	Risk     string  `json:"risk,omitempty" jsonschema:"of the system itself; compare_routes tells about the way"`
}

type reviewAssetsOut struct {
	Wallet        float64     `json:"liquid_isk" jsonschema:"in the wallets"`
	Assets        float64     `json:"assets_value" jsonschema:"at EVE's average prices, which is not what selling it all would bring"`
	LiquidPercent *float64    `json:"liquid_percent,omitempty"`
	SellNow       float64     `json:"sell_list_brings_now" jsonschema:"all that was checked, from today's buy orders"`
	Sell          []sellRow   `json:"could_be_sold" jsonschema:"loose in hangars, the most valuable first; nothing is known about what the user wants to keep"`
	Ships         []spareShip `json:"spare_ships" jsonschema:"hulls owned more than once, or with nothing fitted"`
	Blueprints    []string    `json:"duplicate_blueprint_originals,omitempty"`
	Base          string      `json:"base,omitempty" jsonschema:"where most is, or the home system told"`
	Scattered     []clearRow  `json:"scattered" jsonschema:"places with little in them, in an order that makes for a short way round from the base"`
	Omitted       int         `json:"omitted"`
	NoAnswer      int         `json:"no_answer,omitempty" jsonschema:"items left out because EVE did not say what they are worth"`
	answered

	unchecked int // kinds of items beyond the limit
	unsure    int // rows whose advice is without what the region trades, as EVE did not say
}

// tradeFees are the lowest share lost by selling at once and by a sell order.
// Each is that of one character: nobody has the skills of two.
func (d *deps) tradeFees(ctx context.Context, chars []store.Character) (now, order float64, err error) {
	d.freshen(ctx, chars, "skills")
	now, order = 1, 1
	for _, c := range chars {
		levels, _, err := d.levels(ctx, c)
		if err != nil {
			return 0, 0, err
		}
		tax := industry.SalesTax(levels[industry.SkillAccounting])
		now, order = min(now, tax), min(order, tax+industry.BrokerFee(levels[industry.SkillBrokerRelations]))
	}
	return now, order, nil
}

func (d *deps) reviewAssets(ctx context.Context, in reviewAssetsIn) (reviewAssetsOut, error) {
	out := reviewAssetsOut{Sell: []sellRow{}, Ships: []spareShip{}, Scattered: []clearRow{}}
	if !(in.MinValue >= 0) {
		return out, userError("min_value must not be negative")
	}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	market, err := d.place(ctx, in.SellIn)
	if err != nil {
		return out, err
	}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "assets")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	d.freshen(ctx, chars, "wallet")
	prices := d.averages(ctx)
	if len(prices) == 0 {
		out.note(noPrices)
	}
	all, err := d.stacks(ctx, chars, prices)
	if err != nil {
		return out, err
	}
	// The same order as stacks.
	fitted, i := map[int]bool{}, 0
	for _, c := range chars {
		a, err := storedDoc[esidata.Assets](ctx, d, c.ID, "assets")
		if err != nil {
			return out, err
		}
		at := map[int64]int{}
		for n, x := range a.Items {
			at[x.ItemID] = i + n
		}
		for _, x := range a.Items {
			if n, ok := at[x.LocationID]; ok && bayOf(x.LocationFlag) == "fitted" {
				fitted[n] = true
			}
		}
		i += len(a.Items)
		w, err := storedDoc[float64](ctx, d, c.ID, "wallet")
		if err != nil {
			return out, err
		}
		out.Wallet += w
	}
	ids := map[int32]bool{}
	for _, s := range all {
		ids[s.typeID] = true
	}
	var typeIDs []int32
	for id := range ids {
		typeIDs = append(typeIDs, id)
	}
	types, err := d.ref.Types(ctx, typeIDs)
	if err != nil {
		return out, err
	}
	limit := within(in.Limit, 15, 50)
	least := cmp.Or(in.MinValue, 1e6)
	var keep []string
	for _, k := range strings.Split(in.Keep, ",") {
		if k = strings.TrimSpace(k); k != "" {
			keep = append(keep, k)
		}
	}

	type pile struct {
		qty    int64
		value  float64
		priced bool // has an average; without one, the orders have to tell
		where  map[string]int64
	}
	loose, ships, originals := map[int32]*pile{}, map[int32]*spareShip{}, map[string]int64{}
	places := map[int64]*clearRow{}
	for n, s := range all {
		out.Assets += s.value
		t := types[s.typeID]
		if s.at > 0 && s.at != assetSafety && s.place.Kind != "solar_system" {
			p := places[s.at]
			if p == nil {
				p = &clearRow{Location: s.place.Name, System: s.place.System}
				places[s.at] = p
			}
			p.Value += s.value
			p.M3 += packaged(t) * float64(s.qty)
			p.Stacks++
		}
		where := s.place.Name + " (" + s.char + ")"
		switch {
		case s.isCopy:
		case t.CategoryID == blueprintCategory:
			originals[s.item] += s.qty
		case t.CategoryID == 6:
			x := ships[s.typeID]
			if x == nil {
				x = &spareShip{Ship: s.item}
				ships[s.typeID] = x
			}
			x.Count += int(s.qty)
			x.Value += s.value
			if !fitted[n] {
				x.Unfit += int(s.qty)
			}
			if !slices.Contains(x.Owners, where) && len(x.Owners) < 5 {
				x.Owners = append(x.Owners, where)
			}
		case s.in == "" && s.bay == "":
			if slices.ContainsFunc(keep, func(k string) bool { return contains(s.item, k) || contains(t.GroupName, k) }) {
				continue
			}
			p := loose[s.typeID]
			if p == nil {
				p = &pile{where: map[string]int64{}}
				loose[s.typeID] = p
			}
			p.qty, p.value, p.priced = p.qty+s.qty, p.value+s.value, prices[s.typeID] > 0
			p.where[where] += s.qty
		}
	}

	var sell []int32
	for id, p := range loose {
		if p.value >= least || !p.priced && types[id].MarketGroup > 0 {
			sell = append(sell, id)
		}
	}
	slices.SortFunc(sell, func(a, b int32) int { return cmp.Or(cmp.Compare(loose[b].value, loose[a].value), cmp.Compare(a, b)) })
	if n := len(sell) - mostSellChecked; n > 0 {
		out.Omitted, out.unchecked = out.Omitted+n, n
		out.note("%d kinds of items were not checked, as no more than %d are, the most valuable first and those without an average price last; name what you keep in keep to make room", n, mostSellChecked)
		sell = sell[:mostSellChecked]
	}
	tax, orderFees, err := d.tradeFees(ctx, chars)
	if err != nil {
		return out, err
	}
	name, err := typeNames(ctx, d.ref, sell, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	var books map[int32]marketdata.Book
	var histories map[int32]marketdata.History
	phase, cancel := phases(ctx)
	defer cancel()
	ask := phase(1)
	out.together(
		func(a *answered) { books = d.booksAt(ask, market, sell, a) },
		func(a *answered) { histories = d.historyAt(ask, market, sell, a) })
	for _, id := range sell {
		b, ok := books[id]
		if !ok {
			out.NoAnswer++
			continue
		}
		p := loose[id]
		r := sellRow{Item: name(id), Quantity: p.qty}
		for w, n := range p.where {
			r.Where = append(r.Where, fmt.Sprintf("%d in %s", n, w))
		}
		slices.Sort(r.Where)
		if len(r.Where) > 5 {
			r.Where = append(r.Where[:5], fmt.Sprintf("%d more places", len(p.where)-5))
		}
		f := b.Take(p.qty, true)
		r.Now, r.Unsold = isk(f.Total*(1-tax)), p.qty-f.Quantity
		r.Order = isk(b.Quote().Sell * float64(p.qty) * (1 - orderFees))
		if !p.priced && max(r.Now, r.Order) < least {
			continue
		}
		days := math.Inf(1)
		h, traded := histories[id]
		if traded {
			x := h.Over(demandDays, d.now())
			r.Liquidity = liquidity(x)
			if x.PerDay > 0 {
				days = math.Ceil(float64(p.qty) / (x.PerDay * defaultShare / 100))
				v := days
				r.Days = &v
			}
		}
		switch {
		case r.Order == 0 && r.Now == 0:
			r.Advice = "nobody trades it there now"
		case r.Unsold == 0 && r.Now >= .9*r.Order:
			r.Advice = "sell at once: buy orders pay nearly as much"
		case !traded && r.Order > 0:
			r.Advice = "EVE did not say how much of it is traded, so a sell order may take long; buy orders pay less"
			out.unsure++
		case days <= 30:
			r.Advice = "put up a sell order"
		case r.Now > 0:
			r.Advice = "hard to sell: a sell order may take long, buy orders pay less"
		default:
			r.Advice = "hard to sell: few are traded"
		}
		out.SellNow += r.Now
		out.Sell = append(out.Sell, r)
	}
	out.SellNow = isk(out.SellNow)
	var cut int
	if !in.onlySell { // who asks for only that looks through all of it
		out.Sell, cut = capped(out.Sell, limit)
		out.Omitted += cut
	}

	for _, s := range ships {
		if s.Count > 1 || s.Unfit > 0 {
			s.Value = isk(s.Value)
			out.Ships = append(out.Ships, *s)
		}
	}
	slices.SortFunc(out.Ships, func(a, b spareShip) int { return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Ship, b.Ship)) })
	out.Ships, cut = capped(out.Ships, limit)
	out.Omitted += cut
	for item, n := range originals {
		if n > 1 {
			out.Blueprints = append(out.Blueprints, fmt.Sprintf("%d x %s", n, item))
		}
	}
	slices.Sort(out.Blueprints)
	if !in.onlySell {
		if err := d.clearing(ctx, places, limit, &out); err != nil {
			return out, err
		}
	}
	out.Wallet, out.Assets = isk(out.Wallet), isk(out.Assets)
	if sum := out.Wallet + out.Assets; sum > 0 {
		out.LiquidPercent = percent(out.Wallet / sum)
	}
	out.note("nothing is sold, moved or changed. Whether a thing is unused can't be known from EVE's data; ask the user before calling it that. Hauling to %s is not counted", market.short())
	return out, nil
}

// clearing orders the places with little in them into a way round.
func (d *deps) clearing(ctx context.Context, places map[int64]*clearRow, limit int, out *reviewAssetsOut) error {
	var ids []int64
	for id := range places {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	stations, err := d.ref.Stations(ctx, ids)
	if err != nil {
		return err
	}
	system := map[int64]int64{}
	best, base := 0.0, int64(0)
	for _, id := range ids {
		if s, ok := stations[id]; ok {
			system[id] = s.SystemID
		} else if places[id].System != "" {
			y, ok, err := d.ref.SystemByName(ctx, places[id].System)
			if err != nil {
				return err
			}
			if ok {
				system[id] = y.ID
			}
		}
		if places[id].Value > best && system[id] != 0 {
			best, base = places[id].Value, system[id]
		}
	}
	g, err := d.goals(ctx)
	if err != nil {
		return err
	}
	if g.Home != "" {
		if y, ok, err := d.ref.SystemByName(ctx, g.Home); err != nil {
			return err
		} else if ok {
			base = y.ID
		}
	}
	if base == 0 {
		return nil
	}
	known := []int64{base}
	left := map[int64]bool{}
	for _, id := range ids {
		if system[id] != base && places[id].Value < smallPlace {
			left[id] = true
			if system[id] != 0 {
				known = append(known, system[id])
			}
		}
	}
	names, err := d.ref.Systems(ctx, known)
	if err != nil {
		return err
	}
	out.Base = security.Sanitize(names[base].Name)
	if len(left) == 0 {
		return nil
	}
	seen := d.lookAt(ctx, known, out.note)
	gates, err := d.ref.Gates(ctx)
	if err != nil {
		return err
	}
	for at := base; len(left) > 0 && len(out.Scattered) < limit; { // each looks over the whole map
		if err := ctx.Err(); err != nil {
			return err
		}
		jumps := jumpsFrom(gates, at, 200, nil)
		next, far := int64(0), math.MaxInt
		for _, id := range ids {
			if n, ok := jumps[system[id]]; left[id] && ok && n < far {
				next, far = id, n
			}
		}
		if next == 0 { // no way there, or it is not known where it is
			for _, id := range ids {
				if left[id] {
					next = id
					break
				}
			}
		}
		delete(left, next)
		r := places[next]
		r.Value, r.M3 = isk(r.Value), isk(r.M3)
		if y, ok := names[system[next]]; ok {
			r.System, r.Risk = security.Sanitize(y.Name), seen.assess(y, hauling, d.now()).Level
		}
		if far < math.MaxInt {
			n := far
			r.Jumps, at = &n, system[next]
		}
		out.Scattered = append(out.Scattered, *r)
	}
	out.Omitted += len(left)
	return nil
}

type shoppingIn struct {
	Items      string `json:"items" jsonschema:"what is needed: a whole fit in EFT format, or items with quantities such as Tritanium 1000, one per line or separated by commas"`
	Times      int    `json:"times,omitempty" jsonschema:"how many of the fit or list, default 1"`
	Characters string `json:"characters,omitempty" jsonschema:"whose assets count: a character name, an account label, or all (the default)"`
	BuyIn      string `json:"buy_in,omitempty" jsonschema:"where the rest would be bought, default Jita: a trade hub, region, solar system or station"`
}

type shoppingRow struct {
	Item   string   `json:"item"`
	Needed int64    `json:"needed"`
	Owned  int64    `json:"owned_loose" jsonschema:"not fitted to a ship"`
	Fitted int64    `json:"owned_fitted,omitempty" jsonschema:"in ships already; not counted as there"`
	Where  []string `json:"where,omitempty"`
	Buy    int64    `json:"to_buy"`
	Cost   float64  `json:"cost,omitempty" jsonschema:"of what is to be bought, from the cheapest sell orders up"`
	Short  int64    `json:"not_on_offer,omitempty"`
}

type shoppingOut struct {
	Items    []shoppingRow `json:"items"`
	Complete bool          `json:"complete" jsonschema:"all of it is owned already"`
	Cost     float64       `json:"total_cost"`
	M3       float64       `json:"to_buy_m3"`
	List     string        `json:"multibuy" jsonschema:"what is to be bought, to paste into the game's Multibuy window"`
	Unknown  []string      `json:"unknown_items"`
	Omitted  int           `json:"omitted"`
	answered
}

func (d *deps) shoppingList(ctx context.Context, in shoppingIn) (shoppingOut, error) {
	out := shoppingOut{Items: []shoppingRow{}, Unknown: []string{}}
	if strings.TrimSpace(in.Items) == "" {
		return out, userError("items is empty; give a fit or items with quantities")
	}
	if in.Times < 0 || in.Times > 10000 {
		return out, userError("times must be from 1 to 10000")
	}
	market, err := d.place(ctx, in.BuyIn)
	if err != nil {
		return out, err
	}
	l, err := d.wanted(ctx, in.Items, maxPriced*2)
	if err != nil {
		return out, err
	}
	out.Unknown, out.Omitted = append(out.Unknown, l.unknown...), l.omitted
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "assets")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	all, err := d.stacks(ctx, chars, nil)
	if err != nil {
		return out, err
	}
	have, fitted, where := map[int32]int64{}, map[int32]int64{}, map[int32]map[string]int64{}
	for _, s := range all {
		switch {
		case l.pieces[s.typeID] == 0 || s.isCopy:
		case s.bay == "fitted":
			fitted[s.typeID] += s.qty
		default:
			have[s.typeID] += s.qty
			if where[s.typeID] == nil {
				where[s.typeID] = map[string]int64{}
			}
			at := s.place.Name
			if s.in != "" {
				at += " > " + s.in
			}
			where[s.typeID][at+" ("+s.char+")"] += s.qty
		}
	}
	times := int64(max(in.Times, 1))
	var buy []int32
	for _, id := range l.ids {
		if l.pieces[id]*times > have[id] {
			buy = append(buy, id)
		}
	}
	books := d.booksAt(ctx, market, buy, &out.answered)
	types, err := d.ref.Types(ctx, buy)
	if err != nil {
		return out, err
	}
	var lines []string
	for _, id := range l.ids {
		r := shoppingRow{Item: l.names[id], Needed: l.pieces[id] * times, Owned: have[id], Fitted: fitted[id]}
		for w, n := range where[id] {
			r.Where = append(r.Where, fmt.Sprintf("%d in %s", n, w))
		}
		slices.Sort(r.Where)
		if n := len(r.Where); n > 5 {
			r.Where = append(r.Where[:5], fmt.Sprintf("%d more places", n-5))
		}
		if r.Buy = max(r.Needed-r.Owned, 0); r.Buy > 0 {
			f := books[id].Take(r.Buy, false)
			r.Cost, r.Short = isk(f.Total), r.Buy-f.Quantity
			out.Cost += f.Total
			out.M3 += packaged(types[id]) * float64(r.Buy)
			lines = append(lines, fmt.Sprintf("%s %d", r.Item, r.Buy))
		}
		out.Items = append(out.Items, r)
	}
	out.Complete = len(lines) == 0 && len(out.Items) > 0 && len(out.Unknown) == 0 && out.Omitted == 0
	out.Cost, out.M3, out.List = isk(out.Cost), isk(out.M3), strings.Join(lines, "\n")
	return out, nil
}
