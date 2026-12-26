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

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
	"github.com/Coop25/eve-mcp/internal/store"
)

// planningTools are those that calculate with fits and skills together.
func (d *deps) planningTools() []tool {
	return []tool{
		newTool("plan_mining_fleet", "Calculate what several of my characters mine together: each one's yield with their own skills, implants, fit, crystals and drones, the booster's command bursts, time lost, trips to unload, ISK an hour, "+
			"how long a belt lasts, what limits the fleet, whether another fit does better, and what more ships would add and cost. Use it for every question about a mining fleet; get_mining tells what was really mined.",
			Public, guarded(d, "plan_mining_fleet", d.planMiningFleet)),
		newTool("rank_skills", "Find what a character should train next for a goal, by what each level brings for a day of training: with a fit for mining, tank, damage, speed, align time, capacitor or a hold, or without one for industry, trading or planets. "+
			"Leaves out what is trained or queued, and tells which queued skills do nothing for the goal. Changes nothing in the queue. plan_skills has the best remap and injectors for a chosen plan.",
			Public, guarded(d, "rank_skills", d.rankSkills)),
		newTool("review_assets", "Look through what I own for what could be sold and for how much, spare and unfitted ships, duplicate blueprint originals, how much of my wealth is liquid ISK, and places with little in them with a short way round to collect it. Sells and moves nothing. search_assets finds single things.",
			Public, guarded(d, "review_assets", d.reviewAssets)),
		newTool("shopping_list", "Compare a fit or a list of materials with what my characters own: what is there and where, what is missing, what that costs, and a list to paste into the game's Multibuy window.",
			Public, guarded(d, "shopping_list", d.shoppingList)),
		newTool("find_opportunities", "Compare ways to earn ISK with what I have: manufacturing, reactions, trading between hubs, mining with my characters, and selling what I own, ranked by ISK a day with risk, capital, time, liquidity and what is missing for each. "+
			"Use it for questions like what is the most profitable thing to do today. Uses my stored goals. "+
			"kinds says for each whether it worked: missing_data and failed are no sign that nothing earns, so pass them on. The numbers are estimates, not promises. Takes up to 45 seconds.",
			Public, guarded(d, "find_opportunities", d.findOpportunities)),
	}
}

// levelEffects are skills whose use no fit shows, by what a level brings.
var levelEffects = map[string][][2]string{
	"industry": {
		{"Mass Production", "1 more manufacturing job at once"}, {"Advanced Mass Production", "1 more manufacturing job at once"},
		{"Laboratory Operation", "1 more research or copying job at once"}, {"Advanced Laboratory Operation", "1 more research or copying job at once"},
		{"Mass Reactions", "1 more reaction job at once"}, {"Advanced Mass Reactions", "1 more reaction job at once"},
		{"Industry", "manufacturing takes 4% less time"}, {"Advanced Industry", "manufacturing and research take 3% less time"},
		{"Science", "copying takes 5% less time"}, {"Research", "time efficiency research takes 5% less time"}, {"Metallurgy", "material efficiency research takes 5% less time"},
	},
	"trading": {
		{"Accounting", "11% less sales tax"}, {"Broker Relations", "0.3 percentage points less broker fee in stations"},
		{"Trade", "4 more market orders at once"}, {"Retail", "8 more market orders at once"}, {"Wholesale", "16 more market orders at once"}, {"Tycoon", "32 more market orders at once"},
	},
	"planets": {{"Interplanetary Consolidation", "1 more planet"}, {"Command Center Upgrades", "more CPU and powergrid on every planet"}},
}

type rankSkillsIn struct {
	Goal      string `json:"goal" jsonschema:"with a fit: mining, tank, damage, speed, align time, capacitor, or a hold as check_fit names it, such as mining_hold_m3. Without one: industry, trading or planets"`
	Fit       string `json:"fit,omitempty" jsonschema:"what the character flies: a fit in EFT format with charges and drones, or the name of a saved one"`
	Character string `json:"character,omitempty" jsonschema:"may be left out when only one is signed in"`
	Limit     int    `json:"limit,omitempty" jsonschema:"most skills to list, default 15, at most 50"`
}

type rankedSkill struct {
	Skill   string   `json:"skill"`
	Level   int      `json:"to_level"`
	Brings  string   `json:"brings,omitempty"`
	Change  *float64 `json:"change,omitempty" jsonschema:"of the stat, by this level and what it requires first"`
	Percent *float64 `json:"change_percent,omitempty"`
	PerDay  *float64 `json:"change_percent_per_training_day,omitempty"`
	Time    string   `json:"training_time" jsonschema:"with what it requires first"`
	SP      int64    `json:"sp"`
	First   []string `json:"requires_first,omitempty"`

	days, gain float64
}

type rankSkillsOut struct {
	Character   string        `json:"character"`
	Goal        string        `json:"goal"`
	Stat        string        `json:"stat,omitempty" jsonschema:"what is measured, as check_fit names it"`
	Now         *float64      `json:"now,omitempty"`
	NowStat     string        `json:"now_stat,omitempty" jsonschema:"what now is, when that is another stat than after the queue: a capacitor that lasted for a time and will be stable, or the other way round"`
	AfterQueue  *float64      `json:"after_the_queue,omitempty" jsonschema:"when all that is queued is trained; the ranking starts from there"`
	Skills      []rankedSkill `json:"skills" jsonschema:"the most for a day of training first; without a fit the quickest first"`
	Omitted     int           `json:"omitted"`
	Useless     []string      `json:"queued_without_effect,omitempty" jsonschema:"queued levels that do nothing for this goal by themselves; they may serve another one or be required for something"`
	Unallocated int64         `json:"unallocated_sp" jsonschema:"can be put into skills at once"`
	Assumptions []string      `json:"assumptions"`
	answered
}

func (d *deps) rankSkills(ctx context.Context, in rankSkillsIn) (rankSkillsOut, error) {
	out := rankSkillsOut{Skills: []rankedSkill{}, Assumptions: []string{}}
	out.DataAsOf = never
	name := strings.ToLower(strings.TrimSpace(in.Goal))
	table, fixed := levelEffects[name]
	fit := strings.TrimSpace(in.Fit)
	switch {
	case name == "":
		return out, userError("goal is empty; ask the user what the character is for")
	case !fixed && fit == "":
		return out, userError("give fit for this goal: what the character flies, in EFT format or the name of a saved fit. Without a fit the goals are industry, trading and planets")
	case !fixed && d.fits == nil:
		return out, noShipData
	}
	c, err := d.resolveOne(ctx, in.Character)
	if err != nil {
		return out, err
	}
	out.Character, out.Goal = security.Sanitize(c.Name), security.Sanitize(name)
	one := []store.Character{c}
	d.charFresh(ctx, one, "skills", "attributes", "skillqueue", "implants")
	if out.DataAsOf, err = d.charAsOf(ctx, one, "skills", "attributes", "skillqueue"); err != nil {
		return out, err
	}
	set, err := d.st.Skills(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return out, d.missing(ctx, c, "skills")
	} else if err != nil {
		return out, err
	}
	attrs, err := d.st.Attributes(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return out, d.missing(ctx, c, "attributes")
	} else if err != nil {
		return out, err
	}
	queue, _, err := d.st.Queue(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		out.note("the skill queue is not known, so queued skills may be in the list")
	} else if err != nil {
		return out, err
	}
	known, err := d.ref.RefSkills(ctx)
	if err != nil {
		return out, err
	}
	if len(known) == 0 {
		return out, userError("reference data not loaded yet; try again in a few minutes")
	}
	out.Unallocated = set.UnallocatedSP
	// What the character has after the queue, and what counts of it.
	trained, usable, sp := map[int32]int{}, map[int32]int{}, map[int32]int64{}
	limited := map[int32]bool{} // by a clone in Alpha state
	for _, r := range set.Rows {
		trained[r.SkillID], sp[r.SkillID] = r.TrainedLevel, r.SP
		if r.ActiveLevel > 0 {
			usable[r.SkillID] = r.ActiveLevel
		}
		limited[r.SkillID] = r.ActiveLevel < r.TrainedLevel
	}
	if slices.ContainsFunc(set.Rows, func(r store.SkillRow) bool { return r.ActiveLevel < r.TrainedLevel }) {
		out.note("the clone is in Alpha state, which can't use all its skills; those are left out, and others may be capped as well")
	}
	ids := make([]int32, 0, len(known))
	for id := range known {
		ids = append(ids, id)
	}
	types, err := d.ref.Types(ctx, ids)
	if err != nil {
		return out, err
	}
	skillName := func(id int32) string { return cmp.Or(security.Sanitize(types[id].Name), "unknown skill") }

	// value is the stat with these skills, and whether it is another stat than
	// now: the capacitor that lasted for a time is stable, or the other way round.
	var value func(ctx context.Context, skills map[int32]int) (v float64, other bool, err error)
	var base float64
	better := 1.0
	if !fixed {
		text, err := d.fitText(ctx, fit)
		if err != nil {
			return out, err
		}
		implants, err := charDoc[[]int32](ctx, d, c, "implants")
		var ue userError
		if errors.As(err, &ue) {
			out.note("calculated without implants, which are not known")
		} else if err != nil {
			return out, err
		}
		stats := func(ctx context.Context, skills map[int32]int) (map[string]float64, error) {
			r, mining, err := d.calculated(ctx, dogma.Request{Fit: text, Skills: skills, Implants: implants, ShipStats: askShip, ItemStats: askItem})
			if err != nil {
				return nil, err
			}
			return statsOf(r, mining), nil
		}
		now, err := stats(ctx, usable)
		if err != nil {
			return out, err
		}
		g, err := goalOf(name, now)
		if err != nil {
			return out, err
		}
		if out.Stat, base = g.shown(now); out.Stat == "align_seconds" {
			better = -1
		}
		out.NowStat = out.Stat
		first := base
		out.Now = &first
		value = func(ctx context.Context, skills map[int32]int) (float64, bool, error) {
			s, err := stats(ctx, skills)
			if err != nil {
				return 0, false, err
			}
			stat, v := g.shown(s)
			return v, stat != out.Stat, nil
		}
		out.Assumptions = append(append(out.Assumptions, fitAssumptions...), "a level counts by itself: some skills only pay off together with others, or by letting the character use better modules, which find_modules tells")
		if out.Stat == minedHour {
			out.Assumptions = append(out.Assumptions, miningAssumption)
		}
	}

	// The queue, one level after the other.
	for _, q := range queue {
		if q.FinishedLevel <= trained[q.SkillID] {
			continue
		}
		trained[q.SkillID] = q.FinishedLevel
		if limited[q.SkillID] {
			continue
		}
		usable[q.SkillID] = q.FinishedLevel
		says := skillLevelText(skillName(q.SkillID), q.FinishedLevel)
		if fixed {
			if !slices.ContainsFunc(table, func(e [2]string) bool { return e[0] == types[q.SkillID].Name }) {
				out.Useless = append(out.Useless, says)
			}
			continue
		}
		v, other, err := value(ctx, usable)
		if err != nil {
			return out, err
		}
		if other {
			out.Stat = map[bool]string{true: "cap_stable_percent", false: "cap_lasts_seconds"}[out.Stat == "cap_lasts_seconds"]
		} else if v == base {
			out.Useless = append(out.Useless, says)
		}
		base = v
		after := v
		out.AfterQueue = &after
	}

	if out.NowStat == out.Stat {
		out.NowStat = ""
	}

	// Every next level that is left, with what it requires.
	row := func(id int32) (r rankedSkill, with map[int32]int) {
		level := trained[id] + 1
		steps := skilltrain.Steps(skilltrain.Expand(map[int32]int{id: level}, func(id int32) map[int32]int { return types[id].RequiredSkills }), trained, sp, known)
		with = maps.Clone(usable)
		r = rankedSkill{Skill: skillName(id), Level: level}
		for _, s := range steps {
			with[s.SkillID] = max(with[s.SkillID], s.Level)
			r.SP += s.SP
			if s.SkillID != id {
				r.First = append(r.First, skillLevelText(skillName(s.SkillID), s.Level))
			}
		}
		total := skilltrain.Total(steps, known, attrs)
		r.Time, r.days = FormatDuration(total), max(total.Hours()/24, 1.0/1440)
		return r, with
	}
	open := func(id int32) bool { return types[id].Published && trained[id] < 5 && !limited[id] }
	all := []rankedSkill{}
	if fixed {
		for _, e := range table {
			for id, t := range types {
				if t.Name == e[0] && open(id) {
					r, _ := row(id)
					r.Brings = e[1]
					all = append(all, r)
				}
			}
		}
		out.Assumptions = append(out.Assumptions, "these bring different things, so they are only in the order of how fast they train")
		if len(all) == 0 {
			out.note("all skills for this are trained or queued")
		}
	} else {
		began := time.Now()
		for i, id := range slices.SortedFunc(maps.Keys(known), func(a, b int32) int {
			// What is trained already matters most, should the time not suffice.
			return cmp.Or(cmp.Compare(trained[b], trained[a]), cmp.Compare(a, b))
		}) {
			if !open(id) {
				continue
			}
			if time.Since(began) > findTime {
				out.note("the server is busy: only %d of %d skills were tried, those with the most levels first", i, len(known))
				break
			}
			r, with := row(id)
			v, other, err := value(ctx, with)
			if err != nil {
				return out, err
			}
			if len(r.First) > 0 {
				// What it requires is in the list by itself. This one has to add to it.
				if with[id] = usable[id]; with[id] == 0 {
					delete(with, id)
				}
				before, same, err := value(ctx, with)
				if err != nil {
					return out, err
				}
				if same == other && round2(v-before)*better <= 0 {
					continue
				}
			}
			change := round2(v - base)
			switch {
			case other && out.Stat == "cap_lasts_seconds":
				r.Brings, r.gain = "makes the capacitor stable", 1e9/r.days
			case other || change*better <= 0:
				continue
			default:
				r.Change, r.gain = &change, change*better/r.days
				if base != 0 {
					percent, day := round2(change/base*100), math.Round(change/base*100/r.days*1000)/1000
					r.Percent, r.PerDay = &percent, &day
				}
			}
			all = append(all, r)
		}
		if len(all) == 0 {
			out.note("no single level improves this for the fit; its modules may matter more")
		}
	}
	slices.SortStableFunc(all, func(a, b rankedSkill) int {
		return cmp.Or(cmp.Compare(b.gain, a.gain), cmp.Compare(a.days, b.days), cmp.Compare(a.Skill, b.Skill))
	})
	out.Skills, out.Omitted = capped(all, within(in.Limit, 15, 50))
	return out, nil
}

func skillLevelText(name string, level int) string { return fmt.Sprintf("%s %d", name, level) }
