package syncer

import (
	"context"
	"fmt"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

// Endpoint is one ESI route synced per character.
type Endpoint struct {
	Name  string
	Scope string // "" for a public route, called without a token
	Path  func(charID int64) string
	New   func() any
	Apply func(ctx context.Context, w *Worker, st *store.User, charID int64, v any, at time.Time) error
}

func charPath(format string) func(int64) string {
	return func(id int64) string { return fmt.Sprintf(format, id) }
}

type esiSkills struct {
	TotalSP       int64 `json:"total_sp"`
	UnallocatedSP int64 `json:"unallocated_sp"`
	Skills        []struct {
		SkillID int32 `json:"skill_id"`
		Trained int   `json:"trained_skill_level"`
		Active  int   `json:"active_skill_level"`
		SP      int64 `json:"skillpoints_in_skill"`
	} `json:"skills"`
}

type esiQueue []struct {
	Position        int        `json:"queue_position"`
	SkillID         int32      `json:"skill_id"`
	FinishedLevel   int        `json:"finished_level"`
	StartDate       *time.Time `json:"start_date"`
	FinishDate      *time.Time `json:"finish_date"`
	LevelStartSP    int64      `json:"level_start_sp"`
	LevelEndSP      int64      `json:"level_end_sp"`
	TrainingStartSP int64      `json:"training_start_sp"`
}

type esiAttributes struct {
	Charisma     int `json:"charisma"`
	Intelligence int `json:"intelligence"`
	Memory       int `json:"memory"`
	Perception   int `json:"perception"`
	Willpower    int `json:"willpower"`
}

type esiCharacter struct {
	CorporationID int64 `json:"corporation_id"`
	AllianceID    int64 `json:"alliance_id"`
}

// Milestone1 are the endpoints synced so far.
var Milestone1 = []Endpoint{
	{
		Name: "skills", Scope: "esi-skills.read_skills.v1", Path: charPath("/characters/%d/skills/"),
		New: func() any { return new(esiSkills) },
		Apply: func(ctx context.Context, w *Worker, st *store.User, charID int64, v any, at time.Time) error {
			e := v.(*esiSkills)
			set := store.SkillSet{TotalSP: e.TotalSP, UnallocatedSP: e.UnallocatedSP, UpdatedAt: at}
			for _, s := range e.Skills {
				set.Rows = append(set.Rows, store.SkillRow{SkillID: s.SkillID, TrainedLevel: s.Trained, ActiveLevel: s.Active, SP: s.SP})
			}
			return st.ReplaceSkills(ctx, charID, set)
		},
	},
	{
		Name: "skillqueue", Scope: "esi-skills.read_skillqueue.v1", Path: charPath("/characters/%d/skillqueue/"),
		New: func() any { return new(esiQueue) },
		Apply: func(ctx context.Context, w *Worker, st *store.User, charID int64, v any, at time.Time) error {
			var q []store.QueueEntry
			for _, e := range *v.(*esiQueue) {
				q = append(q, store.QueueEntry(e))
			}
			return st.ReplaceQueue(ctx, charID, q, at)
		},
	},
	{
		Name: "attributes", Scope: "esi-skills.read_skills.v1", Path: charPath("/characters/%d/attributes/"),
		New: func() any { return new(esiAttributes) },
		Apply: func(ctx context.Context, w *Worker, st *store.User, charID int64, v any, at time.Time) error {
			a := v.(*esiAttributes)
			return st.SetAttributes(ctx, charID, store.Attributes{Charisma: a.Charisma, Intelligence: a.Intelligence,
				Memory: a.Memory, Perception: a.Perception, Willpower: a.Willpower, UpdatedAt: at})
		},
	},
	{
		Name: "affiliation", Path: charPath("/characters/%d/"),
		New: func() any { return new(esiCharacter) },
		Apply: func(ctx context.Context, w *Worker, st *store.User, charID int64, v any, _ time.Time) error {
			c := v.(*esiCharacter)
			ids := []int64{c.CorporationID}
			if c.AllianceID != 0 {
				ids = append(ids, c.AllianceID)
			}
			if w.esi.Paused() { // since the request for v; Names would wait it out
				return ErrPaused
			}
			names, err := w.esi.Names(ctx, ids)
			if err != nil {
				return err
			}
			return st.SetAffiliation(ctx, charID, c.CorporationID, c.AllianceID, names[c.CorporationID], names[c.AllianceID])
		},
	},
}
