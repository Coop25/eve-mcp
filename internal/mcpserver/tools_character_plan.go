package mcpserver

import (
	"context"
	"errors"
	"regexp"

	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	skillCategory  = 16
	maxTargetLines = 300
)

type planIn struct {
	Target     string `json:"target" jsonschema:"a ship or item name, a whole fit in EFT format, or skills with levels, such as Gunnery 5, one on each line or separated by commas"`
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
}

type stepOut struct {
	Skill        string `json:"skill"`
	Level        int    `json:"level"`
	SP           int64  `json:"sp"`
	TrainingTime string `json:"training_time"`
}

type remapOut struct {
	Attributes   attributesOut `json:"attributes" jsonschema:"to choose in the remap, without implants"`
	TrainingTime string        `json:"training_time"`
	Saves        string        `json:"saves"`
	AvailableNow *bool         `json:"available_now,omitempty"`
	AvailableOn  string        `json:"available_on,omitempty"`
}

type planOut struct {
	Character     string    `json:"character"`
	Steps         []stepOut `json:"steps" jsonschema:"in the order to train them"`
	Omitted       int       `json:"omitted" jsonschema:"later steps left out; the totals include them"`
	SP            int64     `json:"sp"`
	TrainingTime  string    `json:"training_time"`
	DoneOn        string    `json:"done_on,omitempty" jsonschema:"if training began now"`
	UnallocatedSP int64     `json:"unallocated_sp" jsonschema:"could be put into these skills at once"`
	Injectors     int       `json:"large_skill_injectors" jsonschema:"needed to have it all now, after using the unallocated SP"`
	BestRemap     *remapOut `json:"best_remap,omitempty"`
	AlphaLimited  bool      `json:"alpha_limited" jsonschema:"some of it is trained, but a clone in Alpha state cannot use it"`
}

type plansOut struct {
	UnknownItems []string  `json:"unknown_items" jsonschema:"not recognised and not part of the plan"`
	Plans        []planOut `json:"plans"`
	Notes        charNotes `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf     string    `json:"data_as_of"`
}

var (
	skillLevel = regexp.MustCompile(`(?i)^(.+?)[\s:]+(?:level\s+)?([1-5]|I{1,3}|IV|V)$`)
	levels     = map[string]int{"1": 1, "2": 2, "3": 3, "4": 4, "5": 5, "I": 1, "II": 2, "III": 3, "IV": 4, "V": 5}
)

// planTarget reads what to plan for as the skills it needs directly.
func (d *deps) planTarget(ctx context.Context, target string) (direct map[int32]int, unknown []string, err error) {
	direct = map[int32]int{}
	need := func(id int32, level int) { direct[id] = max(direct[id], level) }
	// use reports whether a line is a type, and adds what it needs.
	use := func(line string) (bool, error) {
		t, ok, err := d.ref.TypeByName(ctx, line)
		if err != nil {
			return false, err
		}
		if ok && t.CategoryID == skillCategory {
			need(t.ID, 1)
			return true, nil
		}
		if ok {
			for id, level := range t.RequiredSkills {
				need(id, level)
			}
			return true, nil
		}
		m := skillLevel.FindStringSubmatch(line)
		if m == nil {
			return false, nil
		}
		if t, ok, err = d.ref.TypeByName(ctx, m[1]); err != nil || !ok || t.CategoryID != skillCategory {
			return false, err
		}
		need(t.ID, levels[strings.ToUpper(m[2])])
		return true, nil
	}

	lines := []string{strings.TrimSpace(target)}
	if fit, ok := skilltrain.ParseEFT(target); ok {
		lines = []string{fit.Ship}
		for _, i := range fit.Items {
			lines = append(lines, i.Name)
		}
	} else if ok, err := use(lines[0]); err != nil || ok { // a name may have a comma in it
		return direct, nil, err
	} else {
		lines = strings.FieldsFunc(target, func(r rune) bool { return r == '\n' || r == ',' || r == ';' })
	}
	seen := map[string]bool{"": true}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if seen[strings.ToLower(line)] {
			continue
		}
		if seen[strings.ToLower(line)] = true; len(seen) > maxTargetLines {
			return nil, nil, userErrorf("that is too much for one plan; give at most %d different items or skills", maxTargetLines-1)
		}
		ok, err := use(line)
		if err != nil {
			return nil, nil, err
		}
		if !ok && len(unknown) < maxUnknownItems {
			unknown = append(unknown, security.Sanitize(line))
		}
	}
	return direct, unknown, nil
}

func (d *deps) planSkills(ctx context.Context, in planIn) (plansOut, error) {
	out := plansOut{UnknownItems: []string{}, Plans: []planOut{}, DataAsOf: never}
	build, err := d.ref.RefBuild(ctx)
	if err != nil {
		return out, err
	}
	if build == "" {
		return out, userError("reference data not loaded yet; try again in a few minutes")
	}
	if strings.TrimSpace(in.Target) == "" {
		return out, userError("target is empty; give a ship, an item, an EFT fit or skills with levels")
	}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	direct, unknown, err := d.planTarget(ctx, in.Target)
	if err != nil {
		return out, err
	}
	out.UnknownItems = append(out.UnknownItems, unknown...)
	if len(direct) == 0 {
		if len(unknown) == 0 {
			out.Notes.add("this needs no skills")
		}
		return out, nil
	}
	var lookupErr error
	reqs := skilltrain.Expand(direct, func(id int32) map[int32]int {
		t, _, err := d.ref.TypeByID(ctx, id)
		lookupErr = errors.Join(lookupErr, err)
		return t.RequiredSkills
	})
	if lookupErr != nil {
		return out, lookupErr
	}
	skills, err := d.ref.RefSkills(ctx)
	if err != nil {
		return out, err
	}
	skillName, err := typeNames(ctx, d.ref, reqs, func(r skilltrain.Requirement) int32 { return r.SkillID })
	if err != nil {
		return out, err
	}
	d.charFresh(ctx, chars, "skills", "attributes", "implants", "remaps")
	if out.DataAsOf, err = d.charAsOf(ctx, chars, "skills", "attributes", "implants", "remaps"); err != nil {
		return out, err
	}
	limit := min(100, max(10, 400/max(1, len(chars))))
	for _, c := range chars {
		p, ok, err := d.planFor(ctx, c, reqs, skills, skillName, limit, &out.Notes)
		if err != nil {
			return out, err
		}
		if ok {
			out.Plans = append(out.Plans, p)
		}
	}
	return out, nil
}

func (d *deps) planFor(ctx context.Context, c store.Character, reqs []skilltrain.Requirement, skills map[int32]store.RefSkill, skillName func(int32) string, limit int, notes *charNotes) (planOut, bool, error) {
	out := planOut{Character: security.Sanitize(c.Name), Steps: []stepOut{}}
	set, err := d.st.Skills(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return out, false, notes.take(d.missing(ctx, c, "skills"))
	}
	if err != nil {
		return out, false, err
	}
	trained, active, sp := map[int32]int{}, map[int32]int{}, map[int32]int64{}
	for _, r := range set.Rows {
		trained[r.SkillID], active[r.SkillID], sp[r.SkillID] = r.TrainedLevel, r.ActiveLevel, r.SP
	}
	for _, r := range reqs {
		out.AlphaLimited = out.AlphaLimited || active[r.SkillID] < min(r.Level, trained[r.SkillID])
	}
	steps := skilltrain.Steps(reqs, trained, sp, skills)
	for _, s := range steps {
		out.SP += s.SP
	}
	out.UnallocatedSP = set.UnallocatedSP
	out.Injectors = skilltrain.Injectors(set.TotalSP+set.UnallocatedSP, out.SP-set.UnallocatedSP)
	out.TrainingTime = "0m"
	if len(steps) == 0 {
		return out, true, nil
	}

	attrs, err := d.st.Attributes(ctx, c.ID)
	known := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return out, false, err
	}
	bonus, split := store.Attributes{}, false
	if known {
		var base store.Attributes
		implants, ok, err := d.implantBonus(ctx, c)
		if err != nil {
			return out, false, err
		}
		if base, bonus, split = skilltrain.Split(attrs, implants); ok && split {
			attrs = skilltrain.With(base, bonus)
		} else {
			split = false
			notes.add("no remap for %s: what its implants add to its attributes is not known", out.Character)
		}
	} else {
		notes.add("no training times for %s: its attributes have not been synced yet", out.Character)
	}
	duration := func(t time.Duration) string {
		if !known {
			return "unknown"
		}
		return FormatDuration(t)
	}
	for _, s := range first(steps, limit, &out.Omitted) {
		out.Steps = append(out.Steps, stepOut{Skill: skillName(s.SkillID), Level: s.Level, SP: s.SP, TrainingTime: duration(s.Duration(skills, attrs))})
	}
	total := skilltrain.Total(steps, skills, attrs)
	out.TrainingTime = duration(total)
	if known {
		out.DoneOn = rfc3339(d.now().Add(total))
	}
	if !split || out.SP == 0 {
		return out, true, nil
	}
	best, bestTotal := skilltrain.BestRemap(steps, skills, bonus)
	out.BestRemap = &remapOut{Attributes: attributesOut{best.Charisma, best.Intelligence, best.Memory, best.Perception, best.Willpower},
		TrainingTime: FormatDuration(bestTotal), Saves: FormatDuration(total - bestTotal)}
	remaps, err := charDoc[esidata.Remaps](ctx, d, c, "remaps")
	if err := notes.take(err); err != nil {
		return out, false, err
	}
	if err == nil {
		now := remaps.Bonus > 0 || remaps.NextFree == nil || !remaps.NextFree.After(d.now())
		if out.BestRemap.AvailableNow = &now; !now {
			out.BestRemap.AvailableOn = timeText(remaps.NextFree)
		}
	}
	return out, true, nil
}

// implantBonus is what a character's implants add to its attributes. ok is
// false when that is not known.
func (d *deps) implantBonus(ctx context.Context, c store.Character) (a store.Attributes, ok bool, err error) {
	implants, err := charDoc[[]int32](ctx, d, c, "implants")
	var ue userError
	if errors.As(err, &ue) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	ids := make([]int64, len(implants))
	for i, id := range implants {
		ids[i] = int64(id)
	}
	types := itemTypes.get(ctx, d, ids)
	for _, id := range ids {
		t, ok := types[id]
		if !ok {
			return a, false, nil
		}
		for _, v := range t.Dogma {
			switch n := int(v.Value); v.ID {
			case 175:
				a.Charisma += n
			case 176:
				a.Intelligence += n
			case 177:
				a.Memory += n
			case 178:
				a.Perception += n
			case 179:
				a.Willpower += n
			}
		}
	}
	return a, true, nil
}
