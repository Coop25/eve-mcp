package actions

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
)

// What a Target can be.
const (
	Character   = "character"
	Corporation = "corporation"
	Alliance    = "alliance"
	Faction     = "faction"
	MailingList = "mailing list"
	System      = "solar system"
	Station     = "station"
	Structure   = "structure"
	Item        = "item"
)

var _ = register(func() Body { return &Waypoint{} }, func() Body { return &Window{} }, func() Body { return &SaveFitting{} }, func() Body { return &DeleteFitting{} })

// Waypoint sets the autopilot.
type Waypoint struct {
	To          Target `json:"to"`
	First       bool   `json:"first"`
	ClearOthers bool   `json:"clear_others"`
}

func (*Waypoint) Kind() Kind {
	return Kind{Name: "set_waypoint", Title: "Set a waypoint", Option: perms.ActUI, Scope: "esi-ui.write_waypoint.v1", Direct: true}
}

func (w *Waypoint) check() error { return w.To.check(System, Station, Structure) }

func (w *Waypoint) Lines() []Line {
	return []Line{{Label: "To", Text: w.To.String()}, {Label: "Before the other waypoints", Text: yesNo(w.First)}, {Label: "Clears the other waypoints", Text: yesNo(w.ClearOthers)}}
}

func (w *Waypoint) Summary() string { return "Waypoint to " + w.To.Name }

func (w *Waypoint) requests(int64) []request {
	return []request{post(fmt.Sprintf("/ui/autopilot/waypoint?add_to_beginning=%t&clear_other_waypoints=%t&destination_id=%d", w.First, w.ClearOthers, w.To.ID), nil)}
}

func yesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

// Windows that can be opened.
const (
	WindowInformation = "information"
	WindowMarket      = "market"
	WindowContract    = "contract"
	WindowNewMail     = "new_mail"
)

// Window opens a window in the running game. A new mail is only a draft there.
type Window struct {
	Window     string `json:"window"`
	About      Target `json:"about"` // of information and market
	ContractID int64  `json:"contract_id"`
	Mail       *Mail  `json:"mail"`
}

func (*Window) Kind() Kind {
	return Kind{Name: "open_in_game", Title: "Open a window in the game", Option: perms.ActUI, Scope: "esi-ui.open_window.v1", Direct: true}
}

func (w *Window) check() error {
	switch w.Window {
	case WindowInformation:
		return w.About.check(Character, Corporation, Alliance)
	case WindowMarket:
		return w.About.check(Item)
	case WindowContract:
		if w.ContractID <= 0 {
			return Problem("a contract's window needs its contract_id")
		}
		return nil
	case WindowNewMail:
		if w.Mail == nil {
			return Problem("a new mail needs a recipient, a subject and a text")
		}
		if err := w.Mail.check(); err != nil {
			return err
		}
		people, groups := w.Mail.split()
		if len(people) == 0 || len(groups) > 1 {
			return Problem("EVE can only open a draft to at least one character and at most one corporation, alliance or mailing list")
		}
		return nil
	}
	return problemf("window can be %s, %s, %s or %s", WindowInformation, WindowMarket, WindowContract, WindowNewMail)
}

func (w *Window) Lines() []Line {
	switch w.Window {
	case WindowContract:
		return []Line{{Label: "Contract", Text: strconv.FormatInt(w.ContractID, 10)}}
	case WindowNewMail:
		return w.Mail.lines()
	}
	return []Line{{Label: "About", Text: w.About.String()}}
}

func (w *Window) Summary() string {
	switch w.Window {
	case WindowContract:
		return fmt.Sprintf("Window of contract %d", w.ContractID)
	case WindowNewMail:
		return "Draft of a mail to " + brief(w.Mail.To)
	}
	return "Window about " + w.About.Name
}

func (w *Window) requests(int64) []request {
	switch w.Window {
	case WindowContract:
		return []request{post(fmt.Sprintf("/ui/openwindow/contract?contract_id=%d", w.ContractID), nil)}
	case WindowMarket:
		return []request{post(fmt.Sprintf("/ui/openwindow/marketdetails?type_id=%d", w.About.ID), nil)}
	case WindowNewMail:
		people, groups := w.Mail.split()
		b := map[string]any{"subject": w.Mail.Subject, "body": w.Mail.Text, "recipients": people}
		for _, g := range groups {
			if g.Type == MailingList {
				b["to_mailing_list_id"] = g.ID
			} else {
				b["to_corp_or_alliance_id"] = g.ID
			}
		}
		return []request{post("/ui/openwindow/newmail", b)}
	}
	return []request{post(fmt.Sprintf("/ui/openwindow/information?target_id=%d", w.About.ID), nil)}
}

// FittingItem is one entry of a saved fitting.
type FittingItem struct {
	TypeID   int64  `json:"type_id"`
	Flag     string `json:"flag"` // where it goes
	Quantity int64  `json:"quantity"`
}

// SaveFitting adds a fitting to the character's own.
type SaveFitting struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Ship        Target        `json:"ship"`
	Items       []FittingItem `json:"items"`
}

func (*SaveFitting) Kind() Kind {
	return Kind{Name: "save_fitting", Title: "Save a fitting", Option: perms.ActFittings, Scope: scopeFittings, Direct: true}
}

const scopeFittings = "esi-fittings.write_fittings.v1"

func (f *SaveFitting) check() error {
	if f.Name == "" {
		return Problem("the fitting needs a name")
	}
	if err := checkText("the fitting's name", f.Name, 50, false); err != nil {
		return err
	}
	if err := checkText("the description", f.Description, 500, true); err != nil {
		return err
	}
	if len(f.Items) == 0 || len(f.Items) > 512 {
		return Problem("a fitting has between 1 and 512 items")
	}
	if slices.ContainsFunc(f.Items, func(i FittingItem) bool { return i.TypeID <= 0 || i.Quantity <= 0 || i.Flag == "" }) {
		return Problem("an item of the fitting is not usable")
	}
	return f.Ship.check(Item)
}

func (f *SaveFitting) Lines() []Line {
	return []Line{{Label: "Name", Text: f.Name}, {Label: "Ship", Text: f.Ship.Name}, {Label: "Items", Text: strconv.Itoa(len(f.Items))}}
}

func (f *SaveFitting) Summary() string {
	return fmt.Sprintf("Fitting “%s” for %s", f.Name, f.Ship.Name)
}

func (f *SaveFitting) requests(charID int64) []request {
	return []request{post(fmt.Sprintf("/characters/%d/fittings", charID),
		map[string]any{"name": f.Name, "description": f.Description, "ship_type_id": f.Ship.ID, "items": f.Items})}
}

// DeleteFitting deletes one of the character's own fittings.
type DeleteFitting struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Ship string `json:"ship"`
}

func (*DeleteFitting) Kind() Kind {
	return Kind{Name: "delete_fitting", Title: "Delete a fitting", Option: perms.ActFittings, Scope: scopeFittings}
}

func (f *DeleteFitting) check() error { return known(f.ID, f.Name, f.Ship) }

func (f *DeleteFitting) Lines() []Line {
	return []Line{{Label: "Fitting", Text: fmt.Sprintf("%s (EVE ID %d)", orNone(f.Name), f.ID)}, {Label: "Ship", Text: f.Ship}}
}

func (f *DeleteFitting) Summary() string { return fmt.Sprintf("Delete “%s” (%s)", f.Name, f.Ship) }

func (f *DeleteFitting) requests(charID int64) []request {
	return []request{del("/characters/%d/fittings/%d", charID, f.ID)}
}

// known checks something EVE listed: its ID, and texts to recognise it by.
func known(id int64, texts ...string) error {
	if id <= 0 {
		return Problem("EVE gave no usable ID")
	}
	for _, t := range texts {
		if t != security.Sanitize(t) {
			return Problem("EVE gave no usable name")
		}
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "(no name)"
	}
	return s
}
