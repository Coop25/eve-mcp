package mcpserver

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	maxPriced     = 50
	maxPriceLines = 500
	maxPieces     = 1_000_000_000_000
)

type pricesIn struct {
	Items     string `json:"items" jsonschema:"item names, separated by commas or one per line, each with an optional quantity such as Tritanium 1000; or a whole fit in EFT format"`
	Region    string `json:"region,omitempty" jsonschema:"region by name or ID, such as Sinq Laison: all orders in it count; a hub's name means the region around it"`
	System    string `json:"system,omitempty" jsonschema:"solar system by name or ID: orders in all its stations and public structures count"`
	Station   string `json:"station,omitempty" jsonschema:"station by its name, a part of it or its ID, or a player structure by its ID: only orders there count"`
	MarketHub string `json:"market_hub,omitempty" jsonschema:"Jita, Amarr, Dodixie, Rens or Hek: only orders in its main station count. Without any place it is Jita"`
}

type levelOut struct {
	Price    float64 `json:"price"`
	Quantity int64   `json:"quantity"`
	Station  string  `json:"station" jsonschema:"or player structure; not everybody may dock at one"`
	System   string  `json:"system,omitempty"`
}

type purchaseOut struct {
	Cost    float64 `json:"cost" jsonschema:"of quantity_filled, going through the sell orders from the cheapest up; buying has no fees"`
	Filled  int64   `json:"quantity_filled"`
	Short   int64   `json:"quantity_short,omitempty" jsonschema:"how many of the quantity are not on offer; the cost is without them"`
	Average float64 `json:"average_price"`
	Highest float64 `json:"highest_price" jsonschema:"of the last one bought"`
	Orders  int     `json:"orders_used"`
}

type aroundOut struct {
	LowestSell    float64   `json:"lowest_sell,omitempty"`
	SellAvailable int64     `json:"sell_available"`
	HighestBuy    float64   `json:"highest_buy,omitempty"`
	Cheapest      *levelOut `json:"cheapest,omitempty" jsonschema:"the cheapest sell order of the region"`
}

type priceOut struct {
	Item       string  `json:"item"`
	Quantity   int64   `json:"quantity"`
	JitaBuy    float64 `json:"jita_buy,omitempty" jsonschema:"the same as highest_buy when the place is Jita 4-4, else absent"`
	JitaSell   float64 `json:"jita_sell,omitempty" jsonschema:"the same as lowest_sell when the place is Jita 4-4, else absent"`
	BuyVolume  int64   `json:"jita_buy_volume,omitempty"`
	SellVolume int64   `json:"jita_sell_volume,omitempty"`
	Average    float64 `json:"average,omitempty" jsonschema:"EVE's average price for all of EVE, for one"`

	NoAnswer      bool         `json:"no_answer,omitempty" jsonschema:"EVE did not answer for it, so nothing is known about its orders"`
	LowestSell    float64      `json:"lowest_sell,omitempty" jsonschema:"for one, at the place; absent when nobody there sells it"`
	HighestBuy    float64      `json:"highest_buy,omitempty" jsonschema:"for one, of buy orders put up at the place; absent when there is none"`
	SellAvailable int64        `json:"sell_available" jsonschema:"how many are for sale at the place, at any price"`
	BuyWanted     int64        `json:"buy_wanted" jsonschema:"how many buy orders there still want"`
	SellOrders    int          `json:"sell_orders" jsonschema:"number of orders"`
	BuyOrders     int          `json:"buy_orders"`
	Purchase      *purchaseOut `json:"purchase,omitempty" jsonschema:"buying the quantity at once; absent when nobody sells it"`
	Sells         []levelOut   `json:"cheapest_sell_orders,omitempty" jsonschema:"some of them; those at one price in one place are added up"`
	Buys          []levelOut   `json:"highest_buy_orders,omitempty"`
	Reach         *levelOut    `json:"higher_buy_in_reach,omitempty" jsonschema:"a better buy order put up elsewhere that also buys at this place because of its range"`
	Region        *aroundOut   `json:"whole_region,omitempty" jsonschema:"the region around a station or system, for comparison: not prices of the place"`
	PricesFrom    string       `json:"prices_from,omitempty" jsonschema:"when EVE made this list of orders"`
	PricesUntil   string       `json:"prices_until,omitempty" jsonschema:"when EVE makes the next; the same is answered until then"`
}

type priceTotals struct {
	JitaBuy     *float64 `json:"jita_buy,omitempty" jsonschema:"the same as highest_buy when the place is Jita 4-4, else absent"`
	JitaSell    *float64 `json:"jita_sell,omitempty" jsonschema:"the same as lowest_sell when the place is Jita 4-4, else absent"`
	Average     float64  `json:"average"`
	HighestBuy  float64  `json:"highest_buy" jsonschema:"quantities times highest_buy: what selling all of it at once would bring at most, before tax"`
	LowestSell  float64  `json:"lowest_sell" jsonschema:"quantities times lowest_sell: what buying all of it would cost at least"`
	Purchase    float64  `json:"purchase_cost" jsonschema:"what buying all of it costs, going through several orders where it takes them; without what is not on offer"`
	Short       int      `json:"not_enough_on_offer" jsonschema:"items of which fewer than the quantity are for sale, or none"`
	WithoutBuy  int      `json:"without_buy" jsonschema:"items not in the total because nobody at the place buys them"`
	WithoutSell int      `json:"without_sell" jsonschema:"items not in the total because nobody at the place sells them"`
}

type pricesOut struct {
	Place        placeOut    `json:"place" jsonschema:"where the prices are from"`
	Prices       []priceOut  `json:"prices"`
	Totals       priceTotals `json:"totals"`
	UnknownItems []string    `json:"unknown_items"`
	UnknownMore  int         `json:"unknown_omitted"`
	Omitted      int         `json:"omitted" jsonschema:"items beyond the limit of 50, not in the totals"`
	Notes        []string    `json:"notes,omitempty"`
}

type wantedItem struct {
	name string
	qty  int64
}

var (
	number     = `(\d{1,3}(?:[,.']\d{3})+|\d+)`
	qtyAfter   = regexp.MustCompile(`^(.*\S)\s+[xX*]?\s?` + number + `[xX]?$`)
	qtyBefore  = regexp.MustCompile(`^` + number + `\s*[xX*]?\s+(\S.*)$`)
	thousands  = regexp.MustCompile(`(\d),(\d{3})\b`)
	wholeCount = regexp.MustCompile(`^` + number + `$`)
)

func quantity(s string) int64 {
	n, err := strconv.ParseInt(strings.NewReplacer(",", "", ".", "", "'", "").Replace(s), 10, 64)
	if err != nil {
		return maxPieces
	}
	return min(n, maxPieces)
}

// readings are the ways to read a line, the likeliest first: some items have a
// number at the end of their name.
func readings(line string) []wantedItem {
	if cells := strings.Split(line, "\t"); len(cells) > 1 { // copied from a window in the game
		w := wantedItem{strings.TrimSpace(cells[0]), 1}
		if c := strings.TrimSpace(cells[1]); wholeCount.MatchString(c) {
			w.qty = quantity(c)
		}
		return []wantedItem{w}
	}
	line = strings.TrimSpace(line)
	out := []wantedItem{{line, 1}}
	if m := qtyAfter.FindStringSubmatch(line); m != nil {
		out = append(out, wantedItem{m[1], quantity(m[2])})
	}
	if m := qtyBefore.FindStringSubmatch(line); m != nil {
		out = append(out, wantedItem{m[2], quantity(m[1])})
	}
	return out
}

// itemList is what a list of items comes to.
type itemList struct {
	ids     []int32
	pieces  map[int32]int64
	names   map[int32]string
	unknown []string
	more    int // unknown ones left out of the list
	omitted int // known ones beyond the limit
}

// wanted reads a list of items with quantities, or an EFT fit.
func (d *deps) wanted(ctx context.Context, items string, most int) (out itemList, err error) {
	out = itemList{pieces: map[int32]int64{}, names: map[int32]string{}, unknown: []string{}}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	find := func(rs []wantedItem) (store.RefType, int64, bool, error) {
		for _, r := range rs {
			if t, ok, err := d.ref.TypeByName(ctx, r.name); err != nil || ok {
				return t, r.qty, ok, err
			}
		}
		return store.RefType{}, 0, false, nil
	}
	var lines [][]wantedItem
	if fit, ok := skilltrain.ParseEFT(items); ok {
		lines = append(lines, []wantedItem{{fit.Ship, 1}})
		for _, i := range fit.Items {
			lines = append(lines, []wantedItem{{i.Name, int64(i.Qty)}})
		}
	} else {
		text := strings.TrimSpace(items)
		split := strings.Split(text, "\n")
		if len(split) == 1 && strings.Contains(text, ",") {
			// A comma can also be in a quantity or in an item's name.
			if _, _, ok, err := find(readings(text)); err != nil {
				return out, err
			} else if !ok {
				for thousands.MatchString(text) {
					text = thousands.ReplaceAllString(text, "$1$2")
				}
				split = strings.Split(text, ",")
			}
		}
		for _, l := range split {
			if strings.TrimSpace(l) != "" {
				lines = append(lines, readings(strings.Trim(l, " \r")))
			}
		}
	}
	if len(lines) == 0 {
		return out, userError("items is empty; give item names, a list with quantities or an EFT fit")
	}
	if len(lines) > maxPriceLines {
		return out, userErrorf("that is %d lines; give at most %d", len(lines), maxPriceLines)
	}

	unknown, left := map[string]bool{}, map[int32]bool{}
	for _, l := range lines {
		t, qty, ok, err := find(l)
		if err != nil {
			return out, err
		}
		if !ok {
			n := security.Sanitize(l[0].name)
			if unknown[n] {
				continue
			}
			unknown[n] = true
			if len(out.unknown) < maxUnknownItems {
				out.unknown = append(out.unknown, n)
			} else {
				out.more++
			}
			continue
		}
		if _, ok := out.pieces[t.ID]; !ok {
			if len(out.ids) == most {
				left[t.ID] = true
				continue
			}
			out.ids = append(out.ids, t.ID)
			out.names[t.ID] = security.Sanitize(t.Name)
		}
		out.pieces[t.ID] = min(out.pieces[t.ID]+qty, maxPieces)
	}
	out.omitted = len(left)
	return out, nil
}

func (d *deps) getPrices(ctx context.Context, in pricesIn) (pricesOut, error) {
	out := pricesOut{Prices: []priceOut{}, UnknownItems: []string{}}
	l, err := d.wanted(ctx, in.Items, maxPriced)
	if err != nil {
		return out, err
	}
	p, err := d.placeOf(ctx, placeAsked{in.Region, in.System, in.Station, in.MarketHub})
	if err != nil {
		return out, err
	}
	out.Place, out.UnknownItems, out.UnknownMore, out.Omitted = p.out(), l.unknown, l.more, l.omitted
	t := &out.Totals
	if p.isJita() {
		t.JitaBuy, t.JitaSell = new(float64), new(float64)
	}
	if len(l.ids) == 0 {
		return out, nil
	}
	averages := d.averages(ctx)
	if len(averages) == 0 {
		out.Notes = append(out.Notes, noPrices)
	}
	whole := p
	whole.scope = inRegion
	var a answered
	books := d.booksAt(ctx, whole, l.ids, &a)
	if n := len(l.ids) - len(books); n > 0 {
		out.Notes = append(out.Notes, "EVE did not answer for the prices of "+strconv.Itoa(n)+" items in "+p.short()+"; try again in a minute")
	}
	name, err := d.spotNames(ctx, books)
	if err != nil {
		return out, err
	}
	var reach map[int64]int
	if p.scope != inRegion && p.system != 0 {
		gates, err := d.ref.Gates(ctx)
		if err != nil {
			return out, err
		}
		reach = jumpsFrom(gates, p.system, longestRange, nil)
	}
	shown := 10
	if len(l.ids) > 20 {
		shown = 1
	} else if len(l.ids) > 5 {
		shown = 3
	}
	for _, id := range l.ids {
		r := priceOut{Item: l.names[id], Quantity: l.pieces[id], Average: isk(averages[id])}
		n := float64(r.Quantity)
		t.Average += n * r.Average
		all, ok := books[id]
		if !ok {
			r.NoAnswer = true
			t.WithoutBuy, t.WithoutSell, t.Short = t.WithoutBuy+1, t.WithoutSell+1, t.Short+1
			out.Prices = append(out.Prices, r)
			continue
		}
		b := p.part(id, all)
		q := b.Quote()
		r.LowestSell, r.HighestBuy, r.SellAvailable, r.BuyWanted = q.Sell, q.Buy, q.SellVolume, q.BuyVolume
		r.SellOrders, r.BuyOrders = len(b.Side(false)), len(b.Side(true))
		r.Sells, r.Buys = priceLevels(b.Side(false), shown, name), priceLevels(b.Side(true), min(shown, 5), name)
		r.PricesFrom, r.PricesUntil = optionalTime(b.Updated), optionalTime(b.Expires)
		if p.isJita() {
			r.JitaBuy, r.JitaSell, r.BuyVolume, r.SellVolume = q.Buy, q.Sell, q.BuyVolume, q.SellVolume
		}
		if f := b.Take(r.Quantity, false); f.Quantity > 0 {
			r.Purchase = &purchaseOut{Cost: isk(f.Total), Filled: f.Quantity, Short: r.Quantity - f.Quantity, Average: isk(f.Total / float64(f.Quantity)), Highest: f.Worst, Orders: f.Orders}
			t.Purchase += f.Total
		}
		if q.SellVolume < r.Quantity {
			t.Short++
		}
		if p.scope != inRegion && id != market.PLEX {
			w := all.Quote()
			r.Region = &aroundOut{LowestSell: w.Sell, SellAvailable: w.SellVolume, HighestBuy: w.Buy}
			if c := priceLevels(all.Side(false), 1, name); len(c) > 0 {
				r.Region.Cheapest = &c[0]
			}
			if i := slices.IndexFunc(all.Side(true), func(o market.Order) bool { return !p.has(o) && buysAt(o, p, reach) }); i >= 0 {
				if o := all.Side(true)[i]; o.Price > q.Buy {
					station, system := name(o)
					r.Reach = &levelOut{o.Price, o.Remain, station, system}
				}
			}
		}
		if id == market.PLEX {
			out.Notes = append(out.Notes, "PLEX has one market for all of EVE, so its prices are not those of a place")
		}
		out.Prices = append(out.Prices, r)
		t.HighestBuy += n * q.Buy
		t.LowestSell += n * q.Sell
		if q.Buy == 0 {
			t.WithoutBuy++
		}
		if q.Sell == 0 {
			t.WithoutSell++
		}
	}
	t.HighestBuy, t.LowestSell, t.Average, t.Purchase = isk(t.HighestBuy), isk(t.LowestSell), isk(t.Average), isk(t.Purchase)
	if p.isJita() {
		*t.JitaBuy, *t.JitaSell = t.HighestBuy, t.LowestSell
	}
	return out, nil
}

// longestRange is the most jumps a buy order can reach short of its region.
const longestRange = 40

// buysAt says whether a buy order put up elsewhere in the region can be sold to
// at a place. jumps are those from the place's system.
func buysAt(o market.Order, p marketPlace, jumps map[int64]int) bool {
	switch o.Range {
	case market.RangeRegion:
		return true
	case market.RangeStation:
		return false
	case market.RangeSystem:
		return p.system != 0 && o.System == p.system
	}
	n, ok := jumps[o.System]
	return ok && n <= o.Range
}

// priceLevels are the first prices of one side.
func priceLevels(orders []market.Order, most int, name func(market.Order) (string, string)) (out []levelOut) {
	for i, o := range orders {
		if i > 0 && len(out) > 0 && orders[i-1].Location == o.Location && orders[i-1].Price == o.Price {
			out[len(out)-1].Quantity += o.Remain
			continue
		}
		if len(out) == most {
			break
		}
		station, system := name(o)
		out = append(out, levelOut{o.Price, o.Remain, station, system})
	}
	return out
}
