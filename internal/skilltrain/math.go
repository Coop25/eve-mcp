// Package skilltrain computes skill points and training times, and parses
// EFT ship fits.
package skilltrain

import (
	"maps"
	"math"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

// SPForLevel is the total SP a skill of this rank needs for level (0 to 5).
func SPForLevel(rank, level int) int64 {
	if level <= 0 {
		return 0
	}
	// sqrt(32)^(level-1), written as a power of two so that odd levels are exact.
	return int64(math.Ceil(250 * float64(rank) * math.Pow(2, 2.5*float64(level-1))))
}

// SPPerMinute is the training speed for a skill's dogma attribute IDs.
func SPPerMinute(a store.Attributes, primary, secondary int32) float64 {
	return float64(attribute(a, primary)) + float64(attribute(a, secondary))/2
}

func attribute(a store.Attributes, id int32) int {
	switch id {
	case 164:
		return a.Charisma
	case 165:
		return a.Intelligence
	case 166:
		return a.Memory
	case 167:
		return a.Perception
	case 168:
		return a.Willpower
	}
	return 0
}

// Requirement is a skill at a level.
type Requirement struct {
	SkillID int32
	Level   int
}

// Expand returns the direct requirements and all their prerequisites, each
// skill once at the highest level asked for, prerequisites before the skills
// that need them and otherwise by skill ID.
func Expand(direct map[int32]int, prereqs func(skillID int32) map[int32]int) []Requirement {
	level := map[int32]int{}
	visited := map[int32]bool{}
	var order []int32
	var visit func(reqs map[int32]int)
	visit = func(reqs map[int32]int) {
		for _, id := range slices.Sorted(maps.Keys(reqs)) {
			level[id] = max(level[id], reqs[id])
			if visited[id] {
				continue
			}
			visited[id] = true
			visit(prereqs(id))
			order = append(order, id)
		}
	}
	visit(direct)
	out := make([]Requirement, len(order))
	for i, id := range order {
		out[i] = Requirement{SkillID: id, Level: level[id]}
	}
	return out
}

// Missing is a requirement a character does not meet and what it takes to.
type Missing struct {
	SkillID    int32
	Have, Need int
	SP         int64
	Duration   time.Duration
}

// Evaluate compares requirements with a character's active levels (have) and
// the SP already in each skill (spIn).
func Evaluate(reqs []Requirement, have map[int32]int, spIn map[int32]int64, skills map[int32]store.RefSkill, a store.Attributes) (missing []Missing, total time.Duration) {
	for _, r := range reqs {
		if have[r.SkillID] >= r.Level {
			continue
		}
		k := skills[r.SkillID]
		m := Missing{SkillID: r.SkillID, Have: have[r.SkillID], Need: r.Level}
		m.SP = max(0, SPForLevel(k.Rank, r.Level)-max(spIn[r.SkillID], SPForLevel(k.Rank, m.Have)))
		if speed := SPPerMinute(a, k.PrimaryAttr, k.SecondaryAttr); speed > 0 {
			m.Duration = time.Duration(float64(m.SP) / speed * float64(time.Minute))
		}
		missing = append(missing, m)
		total += m.Duration
	}
	return missing, total
}
