package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Scopes of a market place.
const (
	inRegion    = "region"
	inSystem    = "system"
	inStation   = "station"
	inStructure = "structure"
)

// marketPlace is where orders count: a region or a part of it.
type marketPlace struct {
	scope                string
	region, system, spot int64 // spot is a station or structure; 0 for what is wider
	regionName, sysName  string
	name                 string // as an answer calls it
	hub                  string
}

// hubs are the big trade hubs. They are known without the reference data.
var hubs = map[string]marketPlace{
	"jita":    {inStation, 10000002, 30000142, 60003760, "The Forge", "Jita", "Jita IV - Moon 4 - Caldari Navy Assembly Plant", "Jita"},
	"amarr":   {inStation, 10000043, 30002187, 60008494, "Domain", "Amarr", "Amarr VIII (Oris) - Emperor Family Academy", "Amarr"},
	"dodixie": {inStation, 10000032, 30002659, 60011866, "Sinq Laison", "Dodixie", "Dodixie IX - Moon 20 - Federation Navy Assembly Plant", "Dodixie"},
	"rens":    {inStation, 10000030, 30002510, 60004588, "Heimatar", "Rens", "Rens VI - Moon 8 - Brutor Tribe Treasury", "Rens"},
	"hek":     {inStation, 10000042, 30002053, 60005686, "Metropolis", "Hek", "Hek VIII - Moon 12 - Boundless Creation Factory", "Hek"},
}

var hubOrder = []string{"jita", "amarr", "dodixie", "rens", "hek"}

func jitaHub() marketPlace { return hubs["jita"] }

func (p marketPlace) isJita() bool { return p.spot == jitaStation }

// short is what a sentence calls it.
func (p marketPlace) short() string {
	switch {
	case p.hub != "":
		return p.hub
	case p.scope == inRegion:
		return "the region " + p.name
	case p.scope == inSystem:
		return "the system " + p.name
	}
	return p.name
}

func (p marketPlace) has(o market.Order) bool {
	switch p.scope {
	case inRegion:
		return true
	case inSystem:
		return o.System == p.system
	}
	return o.Location == p.spot
}

// part is what of an item's orders in the region counts here. PLEX has one
// market for all of EVE.
func (p marketPlace) part(id int32, b market.Book) market.Book {
	if id == market.PLEX {
		return b
	}
	return b.Where(p.has)
}

// quote is the best of a snapshot's spots that count here.
func (p marketPlace) quote(spots []market.Spot) (q market.Quote) {
	for _, s := range spots {
		if !p.has(market.Order{Location: s.Location, System: s.System}) {
			continue
		}
		q.Buy, q.BuyVolume, q.SellVolume = max(q.Buy, s.Buy), q.BuyVolume+s.BuyVolume, q.SellVolume+s.SellVolume
		if s.Sell > 0 && (q.Sell == 0 || s.Sell < q.Sell) {
			q.Sell = s.Sell
		}
	}
	return q
}

type placeOut struct {
	Scope     string `json:"scope" jsonschema:"region, system, station or structure: whose orders count"`
	Name      string `json:"name"`
	Region    string `json:"region"`
	RegionID  int64  `json:"region_id"`
	System    string `json:"system,omitempty"`
	SystemID  int64  `json:"system_id,omitempty"`
	StationID int64  `json:"station_id,omitempty" jsonschema:"of the station or structure"`
}

func (p marketPlace) out() placeOut {
	return placeOut{p.scope, p.name, p.regionName, p.region, p.sysName, p.system, p.spot}
}

// placeAsked are the ways to name a place in get_prices.
type placeAsked struct{ region, system, station, hub string }

// placeOf finds the one place that is meant; the default is Jita. The narrowest
// one given counts, and the wider ones have to be around it.
func (d *deps) placeOf(ctx context.Context, a placeAsked) (marketPlace, error) {
	a = placeAsked{strings.TrimSpace(a.region), strings.TrimSpace(a.system), strings.TrimSpace(a.station), strings.TrimSpace(a.hub)}
	if a.hub != "" {
		if a.region+a.system+a.station != "" {
			return marketPlace{}, userError("give either market_hub, or region, system and station")
		}
		h, ok := hubs[strings.ToLower(a.hub)]
		if !ok {
			return h, userErrorf("unknown market_hub %q; use Jita, Amarr, Dodixie, Rens or Hek, or give a region, system or station", security.Sanitize(a.hub))
		}
		return h, nil
	}
	if a == (placeAsked{}) {
		return jitaHub(), nil
	}
	var p, region, system marketPlace
	var err error
	if a.region != "" {
		if region, err = d.regionPlace(ctx, a.region); err != nil {
			return p, err
		}
		p = region
	}
	if a.system != "" {
		if system, err = d.systemPlace(ctx, a.system); err != nil {
			return p, err
		}
		p = system
	}
	if a.station != "" {
		if h, ok := hubs[strings.ToLower(a.station)]; ok {
			p = h
		} else if p, err = d.stationPlace(ctx, a.station, system.system, region); err != nil {
			return p, err
		}
	}
	if region.region != 0 && p.region != region.region {
		return p, userErrorf("%s is in the region %s, not in %s", p.name, p.regionName, region.regionName)
	}
	if system.system != 0 && p.system != system.system {
		return p, userErrorf("%s is not in the system %s", p.name, system.sysName)
	}
	return p, nil
}

// place finds the place that a text means; the default is Jita.
func (d *deps) place(ctx context.Context, text string) (marketPlace, error) {
	text = strings.TrimSpace(text)
	if kind, name, ok := strings.Cut(text, ":"); ok {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case inRegion:
			return d.placeOf(ctx, placeAsked{region: name})
		case inSystem:
			return d.placeOf(ctx, placeAsked{system: name})
		case inStation, inStructure:
			return d.placeOf(ctx, placeAsked{station: name})
		}
	}
	if text == "" {
		return jitaHub(), nil
	}
	if h, ok := hubs[strings.ToLower(text)]; ok {
		return h, nil
	}
	if id, err := strconv.ParseInt(text, 10, 64); err == nil {
		switch {
		case id >= 10_000_000 && id < 20_000_000:
			return d.regionPlace(ctx, text)
		case id >= 30_000_000 && id < 40_000_000:
			return d.systemPlace(ctx, text)
		}
		return d.stationPlace(ctx, text, 0, marketPlace{})
	}
	if _, ok, err := d.ref.RegionByName(ctx, text); err != nil || ok {
		if err != nil {
			return marketPlace{}, err
		}
		return d.regionPlace(ctx, text)
	}
	if _, ok, err := d.ref.SystemByName(ctx, text); err != nil || ok {
		if err != nil {
			return marketPlace{}, err
		}
		return d.systemPlace(ctx, text)
	}
	return d.stationPlace(ctx, text, 0, marketPlace{})
}

func (d *deps) regionPlace(ctx context.Context, text string) (marketPlace, error) {
	if h, ok := hubs[strings.ToLower(text)]; ok { // the market it stands for
		return marketPlace{scope: inRegion, region: h.region, regionName: h.regionName, name: h.regionName}, nil
	}
	r, ok, err := d.ref.RegionByName(ctx, text)
	if id, perr := strconv.ParseInt(text, 10, 64); perr == nil {
		r, ok, err = d.ref.RegionByID(ctx, id)
	}
	if err != nil {
		return marketPlace{}, err
	}
	if !ok {
		return marketPlace{}, d.unknownPlace(ctx, "region", text)
	}
	name := security.Sanitize(r.Name)
	return marketPlace{scope: inRegion, region: r.ID, regionName: name, name: name}, nil
}

func (d *deps) systemPlace(ctx context.Context, text string) (marketPlace, error) {
	if h, ok := hubs[strings.ToLower(text)]; ok {
		return marketPlace{scope: inSystem, region: h.region, system: h.system, regionName: h.regionName, sysName: h.sysName, name: h.sysName}, nil
	}
	y, ok, err := d.ref.SystemByName(ctx, text)
	if id, perr := strconv.ParseInt(text, 10, 64); perr == nil {
		var found map[int64]store.RefSystem
		found, err = d.ref.Systems(ctx, []int64{id})
		y, ok = found[id]
	}
	if err != nil {
		return marketPlace{}, err
	}
	if !ok {
		return marketPlace{}, d.unknownPlace(ctx, "solar system", text)
	}
	return d.around(ctx, marketPlace{scope: inSystem, name: security.Sanitize(y.Name)}, y)
}

// around fills in the system and region of a place.
func (d *deps) around(ctx context.Context, p marketPlace, y store.RefSystem) (marketPlace, error) {
	r, ok, err := d.ref.RegionByID(ctx, y.RegionID)
	if err != nil {
		return p, err
	}
	if !ok {
		return p, userErrorf("the region of %s is not known yet; try again in a few minutes", security.Sanitize(y.Name))
	}
	p.region, p.regionName, p.system, p.sysName = r.ID, security.Sanitize(r.Name), y.ID, security.Sanitize(y.Name)
	return p, nil
}

// stationPlace finds an NPC station by its name, a part of it or its ID, or a
// player structure by its ID. system and region are what else was given, for
// structures nobody knows the place of.
func (d *deps) stationPlace(ctx context.Context, text string, system int64, region marketPlace) (marketPlace, error) {
	for _, h := range hubs {
		if text == strconv.FormatInt(h.spot, 10) || strings.EqualFold(text, h.name) {
			return h, nil
		}
	}
	var found []store.RefStation
	id, perr := strconv.ParseInt(text, 10, 64)
	switch {
	case perr == nil && id >= playerPlace:
		return d.structurePlace(ctx, id, system, region)
	case perr == nil:
		byID, err := d.ref.Stations(ctx, []int64{id})
		if err != nil {
			return marketPlace{}, err
		}
		if s, ok := byID[id]; ok {
			found = append(found, s)
		}
	case len([]rune(text)) >= 3:
		var err error
		if found, err = d.ref.StationsNamed(ctx, text); err != nil {
			return marketPlace{}, err
		}
	}
	if len(found) == 0 {
		return marketPlace{}, d.unknownPlace(ctx, "station", text)
	}
	if len(found) > 1 {
		var names []string
		for _, s := range found {
			names = append(names, security.Sanitize(s.Name))
		}
		return marketPlace{}, userErrorf("several stations have %q in their name, such as %s; give the whole name", security.Sanitize(text), strings.Join(names[:min(5, len(names))], "; "))
	}
	return d.at(ctx, marketPlace{scope: inStation, spot: found[0].ID, name: security.Sanitize(found[0].Name)}, found[0].SystemID)
}

func (d *deps) at(ctx context.Context, p marketPlace, system int64) (marketPlace, error) {
	found, err := d.ref.Systems(ctx, []int64{system})
	if err != nil {
		return p, err
	}
	y, ok := found[system]
	if !ok {
		return p, userErrorf("the solar system of %s is not known yet; try again in a few minutes", p.name)
	}
	return d.around(ctx, p, y)
}

func (d *deps) structurePlace(ctx context.Context, id, system int64, region marketPlace) (marketPlace, error) {
	p := marketPlace{scope: inStructure, spot: id, name: structureName(id)}
	known, err := d.st.Names(ctx, []int64{id}) // only what is stored: this asks EVE nothing
	if err != nil {
		return p, err
	}
	if n := known[id]; n.Name != "" {
		p.name = security.Sanitize(n.Name)
		system = cmp.Or(n.SystemID, system)
	}
	switch {
	case system != 0:
		return d.at(ctx, p, system)
	case region.region != 0:
		p.region, p.regionName = region.region, region.regionName
		return p, nil
	}
	return p, userErrorf("EVE does not publish where structure %d is; give its system or region too", id)
}

func structureName(id int64) string { return fmt.Sprintf("player structure %d", id) }

// unknownPlace is the error for a name that nothing has. EVE is asked in case
// the reference data is not there or older.
func (d *deps) unknownPlace(ctx context.Context, kind, text string) error {
	if err := d.needRef(ctx); err != nil {
		return err
	}
	hint := ""
	var found struct {
		Regions, Systems, Stations []struct{ Name string }
	}
	actx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	if _, err := d.esi.Public(actx, http.MethodPost, "/universe/ids", []string{text}, &found); err == nil {
		for what, l := range map[string]int{"region": len(found.Regions), "solar system": len(found.Systems), "station": len(found.Stations)} {
			if l > 0 && what != kind {
				hint = "; it is the name of a " + what
			}
		}
	}
	if kind == "station" && hint == "" {
		hint = "; give a hub, region, system or station by its name. Player structures are only found by their ID"
	}
	return userErrorf("there is no %s called %q%s", kind, security.Sanitize(text), hint)
}

// spotNames names stations and structures from what is known without asking
// EVE.
func (d *deps) spotNames(ctx context.Context, books map[int32]market.Book) (func(market.Order) (name, system string), error) {
	var spots, systems []int64
	seen := map[int64]bool{}
	for _, b := range books {
		for _, o := range b.Orders {
			if !seen[o.Location] {
				seen[o.Location] = true
				spots, systems = append(spots, o.Location), append(systems, o.System)
			}
		}
	}
	stations, err := d.ref.Stations(ctx, spots)
	if err != nil {
		return nil, err
	}
	structures, err := d.st.Names(ctx, slices.DeleteFunc(spots, func(id int64) bool { return id < playerPlace }))
	if err != nil {
		return nil, err
	}
	where, err := d.ref.Systems(ctx, systems)
	if err != nil {
		return nil, err
	}
	return func(o market.Order) (string, string) {
		name := stations[o.Location].Name
		for _, h := range hubs {
			if h.spot == o.Location {
				name = h.name
			}
		}
		if o.Location >= playerPlace {
			name = cmp.Or(structures[o.Location].Name, structureName(o.Location))
		}
		return security.Sanitize(cmp.Or(name, fmt.Sprintf("station %d", o.Location))), security.Sanitize(where[o.System].Name)
	}, nil
}

// booksAt are the orders at a place for items. Those EVE did not answer for are
// missing, with a note.
func (d *deps) booksAt(ctx context.Context, p marketPlace, ids []int32, a *answered) map[int32]market.Book {
	if len(ids) == 0 {
		return map[int32]market.Book{}
	}
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	books, err := d.market.Orders(ctx, p.region, ids)
	if err != nil && d.log != nil {
		d.log.Warn("no market orders", "err", err)
	}
	out := make(map[int32]market.Book, len(books))
	for id, b := range books {
		out[id] = p.part(id, b)
	}
	if n := len(ids) - len(out); n > 0 {
		a.note("EVE did not answer for the prices of %d items in %s; try again in a minute", n, p.short())
	}
	return out
}

// historyAt is what was traded in a place's region. Those EVE did not answer
// for are missing, with a note.
func (d *deps) historyAt(ctx context.Context, p marketPlace, ids []int32, a *answered) map[int32]market.History {
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	h, err := d.market.History(ctx, p.region, ids)
	if err != nil && d.log != nil {
		d.log.Warn("no market history", "err", err)
	}
	if n := len(ids) - len(h); n > 0 {
		a.note("EVE did not answer for the market history of %d items in %s; try again in a minute", n, p.regionName)
	}
	return h
}

// jumpsFrom counts the jumps to every solar system within so many. through says
// which systems may be entered; nil is any.
func jumpsFrom(gates map[int64][]int64, from int64, most int, through func(int64) bool) map[int64]int {
	out := map[int64]int{from: 0}
	next := []int64{from}
	for n := 1; n <= most && len(next) > 0; n++ {
		var after []int64
		for _, id := range next {
			if id == zarzakh && id != from { // its gates only lead back to where one came from
				continue
			}
			for _, to := range gates[id] {
				if _, ok := out[to]; !ok && (through == nil || through(to)) {
					out[to] = n
					after = append(after, to)
				}
			}
		}
		next = after
	}
	return out
}

const zarzakh = 30100000
