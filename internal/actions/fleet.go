package actions

import (
	"fmt"

	"github.com/Coop25/eve-mcp/internal/perms"
)

// Limits of EVE's API; MaxMOTD is the game's.
const (
	MaxMOTD      = 4000
	MaxGroupName = 10
)

const (
	fleetCommander = "fleet_commander"
	wingCommander  = "wing_commander"
	squadCommander = "squad_commander"
	squadMember    = "squad_member"
)

var _ = register(func() Body { return &Invite{} }, func() Body { return &Kick{} }, func() Body { return &Move{} }, func() Body { return &FleetSettings{} },
	func() Body { return &CreateGroup{} }, func() Body { return &RenameGroup{} }, func() Body { return &DeleteGroup{} })

func fleetKind(name, title string) Kind {
	return Kind{Name: name, Title: title, Option: perms.ActFleet, Scope: "esi-fleets.write_fleet.v1"}
}

// Group is a wing or squad; the zero Group is none.
type Group struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (g Group) String() string { return fmt.Sprintf("%s (EVE ID %d)", orNone(g.Name), g.ID) }

func (g Group) check() error {
	if g == (Group{}) {
		return nil
	}
	return known(g.ID, g.Name)
}

// Place is a place in a fleet.
type Place struct {
	Role  string `json:"role"`
	Wing  Group  `json:"wing"`
	Squad Group  `json:"squad"`
}

func (p Place) check(anySquad bool) error {
	wing, squad := p.Wing.ID != 0, p.Squad.ID != 0
	ok := false
	switch p.Role {
	case fleetCommander:
		ok = !wing && !squad
	case wingCommander:
		ok = wing && !squad
	case squadCommander:
		ok = wing && squad
	case squadMember:
		ok = wing && squad || anySquad && !wing && !squad
	default:
		return problemf("a role can be %s, %s, %s or %s", fleetCommander, wingCommander, squadCommander, squadMember)
	}
	if !ok {
		return Problem("a fleet commander has no wing and no squad, a wing commander only a wing, everybody else both")
	}
	if err := p.Wing.check(); err != nil {
		return err
	}
	return p.Squad.check()
}

func (p Place) lines() []Line {
	out := []Line{{Label: "Role", Text: p.Role}}
	if p.Wing.ID != 0 {
		out = append(out, Line{Label: "Wing", Text: p.Wing.String()})
	}
	if p.Squad.ID != 0 {
		out = append(out, Line{Label: "Squad", Text: p.Squad.String()})
	} else if p.Role == squadMember {
		out = append(out, Line{Label: "Squad", Text: "Any with room"})
	}
	return out
}

func (p Place) body() map[string]any {
	b := map[string]any{"role": p.Role}
	if p.Wing.ID != 0 {
		b["wing_id"] = p.Wing.ID
	}
	if p.Squad.ID != 0 {
		b["squad_id"] = p.Squad.ID
	}
	return b
}

func fleetLine(id int64) Line {
	return Line{Label: "Fleet", Text: fmt.Sprintf("The one it is boss of (EVE ID %d)", id)}
}

// Invite asks a character into the fleet.
type Invite struct {
	Fleet int64  `json:"fleet"`
	Who   Target `json:"who"`
	Place Place  `json:"place"`
}

func (*Invite) Kind() Kind { return fleetKind("fleet_invite", "Invite into the fleet") }

func (i *Invite) check() error {
	if err := i.Who.check(Character); err != nil {
		return err
	}
	if err := i.Place.check(true); err != nil {
		return err
	}
	return known(i.Fleet)
}

func (i *Invite) Lines() []Line {
	return append(append([]Line{{Label: "Who", Text: i.Who.String()}}, i.Place.lines()...), fleetLine(i.Fleet),
		Line{Label: "Cost", Text: "None is agreed to. If they charge strangers (CSPA), EVE refuses the invitation."})
}

func (i *Invite) Summary() string { return "Invite " + i.Who.Name }

func (i *Invite) requests(int64) []request {
	b := i.Place.body()
	b["character_id"] = i.Who.ID
	return []request{post(fmt.Sprintf("/fleets/%d/members", i.Fleet), b)}
}

// Kick removes a member from the fleet.
type Kick struct {
	Fleet int64  `json:"fleet"`
	Who   Target `json:"who"`
}

func (*Kick) Kind() Kind { return fleetKind("fleet_kick", "Kick out of the fleet") }

func (k *Kick) check() error {
	if err := k.Who.check(Character); err != nil {
		return err
	}
	return known(k.Fleet)
}

func (k *Kick) Lines() []Line {
	return []Line{{Label: "Who", Text: k.Who.String()}, fleetLine(k.Fleet)}
}
func (k *Kick) Summary() string { return "Kick " + k.Who.Name }
func (k *Kick) requests(int64) []request {
	return []request{del("/fleets/%d/members/%d", k.Fleet, k.Who.ID)}
}

// Move gives a member another place in the fleet.
type Move struct {
	Fleet int64  `json:"fleet"`
	Who   Target `json:"who"`
	Place Place  `json:"place"`
}

func (*Move) Kind() Kind { return fleetKind("fleet_move", "Move in the fleet") }

func (m *Move) check() error {
	if err := m.Who.check(Character); err != nil {
		return err
	}
	if err := m.Place.check(false); err != nil {
		return err
	}
	return known(m.Fleet)
}

func (m *Move) Lines() []Line {
	return append(append([]Line{{Label: "Who", Text: m.Who.String()}}, m.Place.lines()...), fleetLine(m.Fleet))
}
func (m *Move) Summary() string { return "Move " + m.Who.Name }
func (m *Move) requests(int64) []request {
	return []request{put(fmt.Sprintf("/fleets/%d/members/%d", m.Fleet, m.Who.ID), m.Place.body())}
}

// FleetSettings changes the message of the day, free move, or both.
type FleetSettings struct {
	Fleet    int64   `json:"fleet"`
	MOTD     *string `json:"motd"`
	FreeMove *bool   `json:"free_move"`
}

func (*FleetSettings) Kind() Kind { return fleetKind("fleet_settings", "Change the fleet") }

func (f *FleetSettings) check() error {
	if f.MOTD == nil && f.FreeMove == nil {
		return Problem("give a motd or free_move")
	}
	if f.MOTD != nil {
		if err := checkText("the message", *f.MOTD, MaxMOTD, true); err != nil {
			return err
		}
	}
	return known(f.Fleet)
}

func (f *FleetSettings) Lines() (out []Line) {
	if f.MOTD != nil {
		out = textLines("Message of the day", *f.MOTD)
	}
	if f.FreeMove != nil {
		out = append(out, Line{Label: "Members may move freely", Text: yesNo(*f.FreeMove)})
	}
	return append(out, fleetLine(f.Fleet))
}

func (f *FleetSettings) Summary() string {
	switch {
	case f.FreeMove == nil:
		return "Change the fleet's message"
	case f.MOTD == nil:
		return "Free move: " + yesNo(*f.FreeMove)
	}
	return "Change the fleet's message and free move"
}

func (f *FleetSettings) requests(int64) []request {
	b := map[string]any{}
	if f.MOTD != nil {
		b["motd"] = *f.MOTD
	}
	if f.FreeMove != nil {
		b["is_free_move"] = *f.FreeMove
	}
	return []request{put(fmt.Sprintf("/fleets/%d", f.Fleet), b)}
}

// CreateGroup makes a squad in a wing, or a wing if there is none.
type CreateGroup struct {
	Fleet int64 `json:"fleet"`
	Wing  Group `json:"wing"`
}

func (*CreateGroup) Kind() Kind { return fleetKind("fleet_create", "Create a wing or squad") }

func (c *CreateGroup) check() error {
	if err := c.Wing.check(); err != nil {
		return err
	}
	return known(c.Fleet)
}

func (c *CreateGroup) Lines() []Line {
	if c.Wing.ID == 0 {
		return []Line{{Label: "New", Text: "A wing"}, fleetLine(c.Fleet)}
	}
	return []Line{{Label: "New", Text: "A squad"}, {Label: "In the wing", Text: c.Wing.String()}, fleetLine(c.Fleet)}
}

func (c *CreateGroup) Summary() string {
	if c.Wing.ID == 0 {
		return "Create a wing"
	}
	return "Create a squad in " + orNone(c.Wing.Name)
}

func (c *CreateGroup) requests(int64) []request {
	if c.Wing.ID == 0 {
		return []request{post(fmt.Sprintf("/fleets/%d/wings", c.Fleet), nil)}
	}
	return []request{post(fmt.Sprintf("/fleets/%d/wings/%d/squads", c.Fleet, c.Wing.ID), nil)}
}

// groupOf is a squad and its wing, or a wing alone.
type groupOf struct {
	Fleet int64 `json:"fleet"`
	Wing  Group `json:"wing"`
	Squad Group `json:"squad"`
}

func (g *groupOf) check() error {
	if g.Wing.ID == 0 {
		return Problem("name the wing, or the wing and squad")
	}
	if err := g.Wing.check(); err != nil {
		return err
	}
	if err := g.Squad.check(); err != nil {
		return err
	}
	return known(g.Fleet)
}

func (g *groupOf) lines() []Line {
	out := []Line{{Label: "Wing", Text: g.Wing.String()}}
	if g.Squad.ID != 0 {
		out = []Line{{Label: "Squad", Text: g.Squad.String()}, {Label: "In the wing", Text: g.Wing.String()}}
	}
	return append(out, fleetLine(g.Fleet))
}

func (g *groupOf) name() string {
	if g.Squad.ID != 0 {
		return "squad " + orNone(g.Squad.Name)
	}
	return "wing " + orNone(g.Wing.Name)
}

func (g *groupOf) path() string {
	if g.Squad.ID != 0 {
		return fmt.Sprintf("/fleets/%d/squads/%d", g.Fleet, g.Squad.ID)
	}
	return fmt.Sprintf("/fleets/%d/wings/%d", g.Fleet, g.Wing.ID)
}

// RenameGroup renames a wing or squad.
type RenameGroup struct {
	groupOf
	NewName string `json:"new_name"`
}

// NewRename makes a RenameGroup.
func NewRename(fleet int64, wing, squad Group, name string) *RenameGroup {
	return &RenameGroup{groupOf{fleet, wing, squad}, name}
}

func (*RenameGroup) Kind() Kind { return fleetKind("fleet_rename", "Rename a wing or squad") }

func (r *RenameGroup) check() error {
	if r.NewName == "" {
		return Problem("give the new name")
	}
	if err := checkText("the name", r.NewName, MaxGroupName, false); err != nil {
		return err
	}
	return r.groupOf.check()
}

func (r *RenameGroup) Lines() []Line {
	return append([]Line{{Label: "New name", Text: r.NewName}}, r.lines()...)
}
func (r *RenameGroup) Summary() string { return fmt.Sprintf("Rename %s to %s", r.name(), r.NewName) }
func (r *RenameGroup) requests(int64) []request {
	return []request{put(r.path(), map[string]any{"name": r.NewName})}
}

// DeleteGroup deletes an empty wing or squad.
type DeleteGroup struct{ groupOf }

// NewDelete makes a DeleteGroup.
func NewDelete(fleet int64, wing, squad Group) *DeleteGroup {
	return &DeleteGroup{groupOf{fleet, wing, squad}}
}

func (*DeleteGroup) Kind() Kind                 { return fleetKind("fleet_delete", "Delete a wing or squad") }
func (d *DeleteGroup) Lines() []Line            { return d.lines() }
func (d *DeleteGroup) Summary() string          { return "Delete " + d.name() }
func (d *DeleteGroup) requests(int64) []request { return []request{del("%s", d.path())} }
