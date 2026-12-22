package mcpserver

import (
	"context"
	"regexp"
	"strconv"
	"strings"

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
	Items string `json:"items" jsonschema:"item names, separated by commas or one per line, each with an optional quantity such as Tritanium 1000; or a whole fit in EFT format"`
}

type priceOut struct {
	Item       string  `json:"item"`
	Quantity   int64   `json:"quantity"`
	JitaBuy    float64 `json:"jita_buy,omitempty" jsonschema:"the highest buy order in Jita 4-4, for one; absent when there is none"`
	JitaSell   float64 `json:"jita_sell,omitempty" jsonschema:"the lowest sell order in Jita 4-4, for one; absent when there is none"`
	BuyVolume  int64   `json:"jita_buy_volume,omitempty"`
	SellVolume int64   `json:"jita_sell_volume,omitempty"`
	Average    float64 `json:"average,omitempty" jsonschema:"EVE's average price, for one"`
}

type priceTotals struct {
	JitaBuy     float64 `json:"jita_buy" jsonschema:"what selling all of it at once would bring at most, before tax"`
	JitaSell    float64 `json:"jita_sell" jsonschema:"what buying all of it would cost at least"`
	Average     float64 `json:"average"`
	WithoutBuy  int     `json:"without_buy" jsonschema:"items not in the total because nobody in Jita buys them"`
	WithoutSell int     `json:"without_sell" jsonschema:"items not in the total because nobody in Jita sells them"`
}

type pricesOut struct {
	Prices       []priceOut  `json:"prices"`
	Totals       priceTotals `json:"totals" jsonschema:"quantities times prices"`
	UnknownItems []string    `json:"unknown_items"`
	UnknownMore  int         `json:"unknown_omitted"`
	Omitted      int         `json:"omitted" jsonschema:"items beyond the limit of 50, not in the totals"`
	Notes        []string    `json:"notes,omitempty"`
}

// wantedItem is a name as it may have been meant.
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

func (d *deps) getPrices(ctx context.Context, in pricesIn) (pricesOut, error) {
	out := pricesOut{Prices: []priceOut{}, UnknownItems: []string{}}
	build, err := d.ref.RefBuild(ctx)
	if err != nil {
		return out, err
	}
	if build == "" {
		return out, userError("reference data not loaded yet; try again in a few minutes")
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
	if fit, ok := skilltrain.ParseEFT(in.Items); ok {
		lines = append(lines, []wantedItem{{fit.Ship, 1}})
		for _, i := range fit.Items {
			lines = append(lines, []wantedItem{{i.Name, int64(i.Qty)}})
		}
	} else {
		text := strings.TrimSpace(in.Items)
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

	var ids []int32
	pieces := map[int32]int64{}
	names := map[int32]string{}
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
			if len(out.UnknownItems) < maxUnknownItems {
				out.UnknownItems = append(out.UnknownItems, n)
			} else {
				out.UnknownMore++
			}
			continue
		}
		if _, ok := pieces[t.ID]; !ok {
			if len(ids) == maxPriced {
				left[t.ID] = true
				continue
			}
			ids = append(ids, t.ID)
			names[t.ID] = security.Sanitize(t.Name)
		}
		pieces[t.ID] = min(pieces[t.ID]+qty, maxPieces)
	}
	out.Omitted = len(left)
	if len(ids) == 0 {
		return out, nil
	}
	averages := d.averages(ctx)
	if len(averages) == 0 {
		out.Notes = append(out.Notes, noPrices)
	}
	mctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	jita, err := d.market.Jita(mctx, ids)
	if err != nil && d.log != nil {
		d.log.Warn("no Jita prices", "err", err)
	}
	missing := 0
	for _, id := range ids {
		q, ok := jita[id]
		if !ok {
			missing++
		}
		p := priceOut{Item: names[id], Quantity: pieces[id], JitaBuy: q.Buy, JitaSell: q.Sell, BuyVolume: q.BuyVolume, SellVolume: q.SellVolume, Average: isk(averages[id])}
		out.Prices = append(out.Prices, p)
		n := float64(p.Quantity)
		out.Totals.JitaBuy += n * p.JitaBuy
		out.Totals.JitaSell += n * p.JitaSell
		out.Totals.Average += n * p.Average
		if p.JitaBuy == 0 {
			out.Totals.WithoutBuy++
		}
		if p.JitaSell == 0 {
			out.Totals.WithoutSell++
		}
	}
	if missing > 0 {
		out.Notes = append(out.Notes, "EVE did not answer for the Jita prices of "+strconv.Itoa(missing)+" items; try again in a minute")
	}
	t := &out.Totals
	t.JitaBuy, t.JitaSell, t.Average = isk(t.JitaBuy), isk(t.JitaSell), isk(t.Average)
	return out, nil
}
