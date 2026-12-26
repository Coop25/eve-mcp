package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Skills that give slots for jobs or planets.
const (
	skillMassProduction         = 3387
	skillAdvancedMassProduction = 24625
	skillLaboratory             = 3406
	skillAdvancedLaboratory     = 24624
	skillMassReactions          = 45748
	skillAdvancedMassReactions  = 45749
	skillColonies               = 2495
)

// What takes the same slots.
const (
	manufacturing = "manufacturing"
	science       = "science"
	reactions     = "reactions"
)

const (
	original = "original"
	copied   = "copy"
)

// industryTools are about jobs, blueprints, planets and mining.
func (d *deps) industryTools() []tool {
	return []tool{
		newTool("get_industry_jobs", "Show industry jobs of my characters: running ones with when and where they end, ones ready to deliver, recently finished ones, and how many job slots are free.",
			Public, guarded(d, "get_industry_jobs", d.getIndustryJobs)),
		newTool("get_blueprints", "List the blueprints my characters own: original or copy, runs left, material and time efficiency (ME, TE), and where they are.",
			Public, guarded(d, "get_blueprints", d.getBlueprints)),
		newTool("get_planets", "Show my planetary colonies: when extractors expire, what stands still, how full the storage is, and what each colony produces. Use it to see which planets need a visit.",
			Public, guarded(d, "get_planets", d.getPlanets)),
		newTool("get_mining", "Sum up what my characters mined over some days, by ore, solar system, day and character, with estimated value.",
			Public, guarded(d, "get_mining", d.getMining)),
		newTool("blueprint_profits", "Compare what the blueprints my characters own, or items I name, would earn: material cost, job cost, fees, profit, ISK per hour and the daily trade in the product, most profitable first. "+
			"Materials can be bought, jobs run and products sold in different places; all are Jita by default. Its assumptions are in the answer. To find things to build among all blueprints, use find_manufacturing.",
			Public, guarded(d, "blueprint_profits", d.blueprintProfits)),
		newTool("build_plan", "Plan building an item: the jobs, all materials minus what my characters have in stock, a shopping list with prices (Jita's unless told another place), cost, time, and the skills each character lacks. Set depth to build components too.",
			Public, guarded(d, "build_plan", d.buildPlan)),
		newTool("find_manufacturing", "Find what is worth manufacturing among all blueprints, not only those my characters own: profit after all costs, ISK per hour of a slot, how many slots the demand supports and profit in a month, "+
			"and how to share the job slots out, also to reach a profit per month. Give the system to build in, and where to buy materials and sell products; all are Jita by default. Say what is not counted, above all blueprints, invention and hauling.",
			Public, guarded(d, "find_manufacturing", d.findManufacturing)),
		newTool("find_industry_facilities", "Find where to manufacture, research, copy or invent within some jumps of a solar system: NPC stations with what they offer, security, jumps, cost indices and tax. "+
			"Player structures are only listed when my characters know them, and their services only for my own corporation; say so when it matters.",
			Public, guarded(d, "find_industry_facilities", d.findFacilities)),
	}
}

// ownDoc is one character's document.
type ownDoc[T any] struct {
	char store.Character
	doc  T
}

// answered is what every tool over several characters says about its data.
type answered struct {
	Notes    []string `json:"notes,omitempty" jsonschema:"what is missing or uncertain, and why"`
	DataAsOf string   `json:"data_as_of" jsonschema:"age of the oldest data used, or never"`
}

func (a *answered) note(format string, args ...any) {
	a.Notes = append(a.Notes, fmt.Sprintf(format, args...))
}

// sideBySide runs functions at the same time and waits for all. A panic in one would
// end the server, as nobody recovers on its goroutine; so it goes on in the
// caller's.
func sideBySide(do ...func()) {
	var all sync.WaitGroup
	var once sync.Once
	var broken error
	for _, f := range do {
		all.Go(func() {
			defer func() {
				if x := recover(); x != nil {
					once.Do(func() { broken = panicked(x) })
				}
			}()
			f()
		})
	}
	all.Wait()
	if broken != nil {
		panic(broken)
	}
}

// panicError is a panic as text, with where it happened first.
type panicError string

func (e panicError) Error() string { return string(e) }

// panicked asks a value nothing itself: one whose Error or String panics too is
// for fmt to deal with.
func panicked(x any) error {
	if e, ok := x.(panicError); ok { // one that was passed on
		return e
	}
	return panicError(fmt.Sprintf("panic: %v\n%s", x, debug.Stack()))
}

// together does several things at once; each notes for itself, and the notes
// are in the order of the things.
func (a *answered) together(do ...func(*answered)) {
	own, fs := make([]answered, len(do)), make([]func(), len(do))
	for i, f := range do {
		fs[i] = func() { f(&own[i]) }
	}
	sideBySide(fs...)
	for _, o := range own {
		a.Notes = append(a.Notes, o.Notes...)
	}
}

// docsOf returns an endpoint's documents of the characters an argument means.
// others are brought up to date too, but may be missing.
func docsOf[T any](ctx context.Context, d *deps, arg string, a *answered, endpoint string, others ...string) ([]ownDoc[T], error) {
	chars, asOf, notes, err := d.gather(ctx, arg, endpoint)
	if err != nil {
		return nil, err
	}
	a.DataAsOf, a.Notes = asOf, append(a.Notes, notes...)
	d.freshen(ctx, chars, others...)
	var out []ownDoc[T]
	for _, c := range chars {
		v, err := storedDoc[T](ctx, d, c.ID, endpoint)
		if err != nil {
			return nil, err
		}
		out = append(out, ownDoc[T]{c, v})
	}
	return out, nil
}

func (d *deps) freshen(ctx context.Context, chars []store.Character, endpoints ...string) {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	d.refreshAll(ctx, chars, endpoints...)
}

// levels are a character's skill levels as they count now; ok is false when
// they were never synced.
func (d *deps) levels(ctx context.Context, c store.Character) (levels map[int32]int, ok bool, err error) {
	set, err := d.st.Skills(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	levels = map[int32]int{}
	for _, r := range set.Rows {
		levels[r.SkillID] = r.ActiveLevel
	}
	return levels, err == nil, err
}

// placeNames is a lookup of the names of stations, structures and systems.
func (d *deps) placeNames(ctx context.Context, c store.Character, ids []int64) func(int64) string {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	known := map[int64]place{}
	d.addPlaces(ctx, c.ID, ids, known)
	return func(id int64) string { return cmp.Or(known[id].Name, "unknown place") }
}

// activity names a kind of job and the slots it takes.
func activity(id int) (name, slots string) {
	switch id {
	case 1:
		return manufacturing, manufacturing
	case 3:
		return "time efficiency research", science
	case 4:
		return "material efficiency research", science
	case 5:
		return "copying", science
	case 7:
		return "reverse engineering", science
	case 8:
		return "invention", science
	case 9, 11: // EVE has used both
		return "reaction", reactions
	}
	return fmt.Sprintf("activity %d", id), ""
}

type jobsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Days       int    `json:"days,omitempty" jsonschema:"how many days back to list finished jobs, default 7"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most jobs in each list, default 30, at most 60"`
}

type jobOut struct {
	Character      string  `json:"character"`
	Activity       string  `json:"activity"`
	Blueprint      string  `json:"blueprint"`
	Product        string  `json:"product,omitempty"`
	Runs           int64   `json:"runs"`
	SuccessfulRuns *int64  `json:"successful_runs,omitempty"`
	Chance         float64 `json:"chance,omitempty" jsonschema:"of success per run, 0 to 1"`
	Status         string  `json:"status"`
	Ends           string  `json:"ends"`
	Remaining      string  `json:"remaining,omitempty"`
	Finished       string  `json:"finished,omitempty"`
	Location       string  `json:"location"`
	Cost           float64 `json:"cost"`
}

type slotsOut struct {
	Used  int `json:"used"`
	Total int `json:"total"`
}

type charSlots struct {
	Character     string   `json:"character"`
	Manufacturing slotsOut `json:"manufacturing"`
	Science       slotsOut `json:"science" jsonschema:"research, copying and invention"`
	Reactions     slotsOut `json:"reactions"`
}

type jobsOut struct {
	Slots          []charSlots `json:"slots"`
	Running        []jobOut    `json:"running" jsonschema:"the first to end first"`
	RunningOmitted int         `json:"running_omitted"`
	Ready          []jobOut    `json:"ready_to_deliver"`
	ReadyOmitted   int         `json:"ready_omitted"`
	Recent         []jobOut    `json:"recently_finished" jsonschema:"the newest first"`
	RecentOmitted  int         `json:"recent_omitted"`
	answered
}

func (d *deps) getIndustryJobs(ctx context.Context, in jobsIn) (out jobsOut, err error) {
	docs, err := docsOf[[]esidata.IndustryJob](ctx, d, in.Characters, &out.answered, "industry_jobs", "skills")
	if err != nil {
		return out, err
	}
	now := d.now()
	days := within(in.Days, 7, maxDays)
	out.Slots = []charSlots{}
	var running, ready, recent []jobOut
	for _, o := range docs {
		finished, err := recordsAs[esidata.IndustryJob](ctx, d, o.char.ID, "industry_jobs", now.AddDate(0, 0, -days))
		if err != nil {
			return out, err
		}
		open := slices.DeleteFunc(o.doc, func(j esidata.IndustryJob) bool {
			return j.Status != "active" && j.Status != "paused" && j.Status != "ready"
		})
		all := slices.Concat(open, finished)
		var types []int32
		var places []int64
		for _, j := range all {
			types, places = append(types, j.BlueprintTypeID, j.ProductTypeID), append(places, j.FacilityID)
		}
		item, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
		if err != nil {
			return out, err
		}
		place := d.placeNames(ctx, o.char, places)
		name := security.Sanitize(o.char.Name)
		used := map[string]int{}
		for i, j := range all {
			what, slots := activity(j.ActivityID)
			r := jobOut{Character: name, Activity: what, Blueprint: item(j.BlueprintTypeID), Runs: j.Runs, SuccessfulRuns: j.SuccessfulRuns, Chance: j.Probability,
				Status: security.Sanitize(j.Status), Ends: rfc3339(j.EndDate), Location: place(j.FacilityID), Cost: j.Cost}
			if j.ProductTypeID != 0 {
				r.Product = item(j.ProductTypeID)
			}
			if i >= len(open) {
				r.Finished = r.Ends
				if j.CompletedDate != nil {
					r.Finished = rfc3339(*j.CompletedDate)
				}
				recent = append(recent, r)
				continue
			}
			used[slots]++
			switch { // EVE calls a job active until somebody delivers it
			case j.Status == "ready", j.Status == "active" && !j.EndDate.After(now):
				r.Status = "ready"
				ready = append(ready, r)
			case j.Status == "active":
				r.Remaining = FormatDuration(j.EndDate.Sub(now))
				running = append(running, r)
			default:
				running = append(running, r)
			}
		}
		levels, ok, err := d.levels(ctx, o.char)
		if err != nil {
			return out, err
		}
		if !ok {
			out.note("the skills of %s have not been synced yet, so its number of slots is not known", name)
			continue
		}
		slots := func(kind string, skill, advanced int32) slotsOut {
			return slotsOut{Used: used[kind], Total: 1 + levels[skill] + levels[advanced]}
		}
		out.Slots = append(out.Slots, charSlots{Character: name, Manufacturing: slots(manufacturing, skillMassProduction, skillAdvancedMassProduction),
			Science: slots(science, skillLaboratory, skillAdvancedLaboratory), Reactions: slots(reactions, skillMassReactions, skillAdvancedMassReactions)})
	}
	if len(docs) > 0 {
		out.note("jobs started for a corporation take slots too, but are not counted here")
	}
	byEnd := func(a, b jobOut) int { return cmp.Compare(a.Ends, b.Ends) }
	slices.SortStableFunc(running, byEnd)
	slices.SortStableFunc(ready, byEnd)
	slices.SortStableFunc(recent, func(a, b jobOut) int { return cmp.Compare(b.Finished, a.Finished) })
	limit := within(in.Limit, 30, 60)
	out.Running, out.RunningOmitted = capped(running, limit)
	out.Ready, out.ReadyOmitted = capped(ready, limit)
	out.Recent, out.RecentOmitted = capped(recent, limit)
	return out, nil
}

// placeOf follows containers and ships to the station or structure they are
// in. It is 0 when the assets don't tell.
func placeOf(assets map[int64]esidata.Asset, location int64, flag string) (place int64, container int32) {
	for range 10 {
		a, ok := assets[location]
		if !ok {
			break
		}
		if container == 0 {
			container = a.TypeID
		}
		location, flag = a.LocationID, a.LocationFlag
	}
	if location >= playerPlace && flag != "Hangar" && flag != "Deliveries" {
		return 0, container // something not on the list, whose name must not be asked for
	}
	return location, container
}

type blueprintsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Filter     string `json:"filter,omitempty" jsonschema:"only blueprints whose name or location contains this text"`
	Kind       string `json:"kind,omitempty" jsonschema:"original or copy; both when left out"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most rows, default 100, at most 200"`
}

type blueprintOut struct {
	Character string `json:"character"`
	Blueprint string `json:"blueprint"`
	Kind      string `json:"kind"`
	Count     int64  `json:"count" jsonschema:"how many such blueprints are there"`
	Runs      int64  `json:"runs,omitempty" jsonschema:"runs left in each copy"`
	ME        int    `json:"me"`
	TE        int    `json:"te"`
	Location  string `json:"location"`
	Container string `json:"container,omitempty" jsonschema:"the container or ship it is in"`
}

type blueprintsOut struct {
	Originals  int64          `json:"originals" jsonschema:"how many match, also those omitted"`
	Copies     int64          `json:"copies"`
	Blueprints []blueprintOut `json:"blueprints"`
	Omitted    int            `json:"omitted"`
	answered
}

func (d *deps) getBlueprints(ctx context.Context, in blueprintsIn) (out blueprintsOut, err error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind != "" && kind != original && kind != copied {
		return out, userError("kind must be original or copy")
	}
	docs, err := docsOf[[]esidata.Blueprint](ctx, d, in.Characters, &out.answered, "blueprints", "assets")
	if err != nil {
		return out, err
	}
	type spot struct {
		place     int64
		container int32
	}
	rows := map[blueprintOut]int64{}
	for _, o := range docs {
		list, err := storedDoc[esidata.Assets](ctx, d, o.char.ID, "assets")
		if err != nil {
			return out, err
		}
		assets := make(map[int64]esidata.Asset, len(list.Items))
		for _, a := range list.Items {
			assets[a.ItemID] = a
		}
		spots := make([]spot, len(o.doc))
		var types []int32
		var places []int64
		for i, b := range o.doc {
			spots[i].place, spots[i].container = placeOf(assets, b.LocationID, b.LocationFlag)
			types, places = append(types, b.TypeID, spots[i].container), append(places, spots[i].place)
		}
		item, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
		if err != nil {
			return out, err
		}
		place := d.placeNames(ctx, o.char, places)
		for i, b := range o.doc {
			r := blueprintOut{Character: security.Sanitize(o.char.Name), Blueprint: item(b.TypeID), Kind: original,
				ME: b.MaterialEfficiency, TE: b.TimeEfficiency, Location: place(spots[i].place)}
			if b.Quantity == -2 {
				r.Kind, r.Runs = copied, b.Runs
			}
			if spots[i].container != 0 {
				r.Container = item(spots[i].container)
			}
			if (kind == "" || kind == r.Kind) && (contains(r.Blueprint, in.Filter) || contains(r.Location, in.Filter)) {
				rows[r] += max(1, b.Quantity) // a stack of new originals
			}
		}
	}
	list := []blueprintOut{}
	for r, n := range rows {
		if r.Kind == copied {
			out.Copies += n
		} else {
			out.Originals += n
		}
		r.Count = n
		list = append(list, r)
	}
	slices.SortFunc(list, func(a, b blueprintOut) int {
		return cmp.Or(cmp.Compare(a.Blueprint, b.Blueprint), -cmp.Compare(a.Kind, b.Kind), cmp.Compare(b.ME, a.ME), cmp.Compare(b.TE, a.TE),
			cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.Character, b.Character), cmp.Compare(a.Location, b.Location), cmp.Compare(a.Container, b.Container))
	})
	out.Blueprints, out.Omitted = capped(list, within(in.Limit, 100, 200))
	return out, nil
}
