package syncer

import (
	"context"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Endpoint is one kind of data synced per character.
type Endpoint struct {
	Name   string // also of its document
	Label  string // what people call it
	Group  string // the heading it is listed under
	Option string // the option of package perms it belongs to, or ""
	Scope  string // "" for a public route, called without a token
	// Roles are those in the corporation of which one is needed; nil for any.
	Roles []string
	// Every is the least time between two fetches nobody asked for. A tool
	// gets newer data as soon as ESI's cache allows.
	Every time.Duration
	// Kinds are the records it writes.
	Kinds []string
	// Fetch requests and stores the data. The Meta says until when it is good
	// and which ETag to send next time, if any.
	Fetch func(ctx context.Context, f *Fetch) (esi.Meta, error)
}

// Headings of the panel's list of data.
const (
	GroupCharacter   = "Character"
	GroupWealth      = "Wealth"
	GroupIndustry    = "Industry"
	GroupSocial      = "Mail and contacts"
	GroupCorporation = "Corporation"
)

const (
	rolesDoc        = "roles"
	firstPlayerCorp = 98_000_000
)

// Roles are a character's roles in its corporation.
type Roles struct {
	Roles []string `json:"roles"`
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

// Endpoints are all of them.
var Endpoints = slices.Concat(basicEndpoints, moneyEndpoints, industryEndpoints, characterEndpoints, socialEndpoints, corporationEndpoints)

var basicEndpoints = []Endpoint{
	{
		Name: "skills", Label: "Skills", Group: GroupCharacter, Scope: "esi-skills.read_skills.v1",
		Fetch: one("/characters/%d/skills", func(ctx context.Context, f *Fetch, e *esiSkills) error {
			set := store.SkillSet{TotalSP: e.TotalSP, UnallocatedSP: e.UnallocatedSP, UpdatedAt: f.Now}
			for _, s := range e.Skills {
				set.Rows = append(set.Rows, store.SkillRow{SkillID: s.SkillID, TrainedLevel: s.Trained, ActiveLevel: s.Active, SP: s.SP})
			}
			return f.Store.ReplaceSkills(ctx, f.Char.ID, set)
		}),
	},
	{
		Name: "skillqueue", Label: "Skill queue", Group: GroupCharacter, Scope: "esi-skills.read_skillqueue.v1",
		Fetch: one("/characters/%d/skillqueue", func(ctx context.Context, f *Fetch, v *esiQueue) error {
			var q []store.QueueEntry
			for _, e := range *v {
				q = append(q, store.QueueEntry(e))
			}
			return f.Store.ReplaceQueue(ctx, f.Char.ID, q, f.Now)
		}),
	},
	{
		Name: "attributes", Label: "Attributes", Group: GroupCharacter, Scope: "esi-skills.read_skills.v1",
		Fetch: one("/characters/%d/attributes", func(ctx context.Context, f *Fetch, a *esiAttributes) error {
			return f.Store.SetAttributes(ctx, f.Char.ID, store.Attributes{Charisma: a.Charisma, Intelligence: a.Intelligence,
				Memory: a.Memory, Perception: a.Perception, Willpower: a.Willpower, UpdatedAt: f.Now})
		}),
	},
	{
		Name: "affiliation", Label: "Corporation", Group: GroupCharacter,
		Fetch: func(ctx context.Context, f *Fetch) (esi.Meta, error) {
			return one("/characters/%d", func(ctx context.Context, f *Fetch, c *esiCharacter) error {
				names, err := f.Names(ctx, []int64{c.CorporationID, c.AllianceID})
				if err != nil {
					return err
				}
				if f.Char.CorporationID != 0 && f.Char.CorporationID != c.CorporationID {
					if err := f.Store.Forget(ctx, f.Char.ID, ofCorporation(f.w.endpoints)); err != nil {
						return err
					}
				}
				return f.Store.SetAffiliation(ctx, f.Char.ID, c.CorporationID, c.AllianceID, names[c.CorporationID].Name, names[c.AllianceID].Name)
			})(ctx, f)
		},
	},
}
