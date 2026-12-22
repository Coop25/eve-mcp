package web

import (
	"net/http"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// optionTexts say what each option opens and what that risks.
var optionTexts = map[string]struct{ Opens, Risk string }{
	perms.Social: {"Your programs can read this character's mail, contacts, calendar and notifications.",
		"Private messages reach the AI program you use, and other players wrote much of what it reads there."},
	perms.Location: {"Your programs can ask where this character is, in what ship, whether it is online, and about its fleet.",
		"Whoever sees the answer knows where to hunt it. It is asked for live and never stored."},
	perms.Corporation: {"Your programs can read the corporation's data, such as wallets, assets, structures and members, as far as this character's roles allow.",
		"It is other people's business too: your corporation may not want it on a server outside the game."},
	perms.ActUI: {"Set waypoints and open windows in the running game. Both happen at once.",
		"A wrong waypoint can lead you somewhere dangerous, so look at the route before you undock."},
	perms.ActFittings: {"Save fittings, which happens at once, and delete them, which waits for you.",
		"EVE keeps only a limited number of fittings, and saved ones can fill it up."},
	perms.ActSocial: {"Send and sort mail, change contacts and answer calendar events. All of it waits for you.",
		"What you approve is done in this character's name, and a sent mail can't be taken back."},
	perms.ActFleet: {"Invite, move and kick fleet members, and change the fleet. All of it waits for you.",
		"A wrong move or kick in a fight can cost ships."},
}

type optionRow struct {
	Value, Name, Opens, Risk string
	On                       bool
	Lacks                    bool // EVE has not given permission for it yet
}

type optionsData struct {
	Local         bool
	ID            int64
	Name          string
	Lacks         bool
	Reading, Acts []optionRow
}

// lacks reports whether an option needs a permission the character was not
// given.
func lacks(c store.Character, option string) bool {
	return slices.ContainsFunc(perms.Of(option), func(s string) bool { return !slices.Contains(c.Scopes, s) })
}

func (s *userPages) options(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	d := optionsData{Local: s.local, ID: c.ID, Name: security.Sanitize(c.Name)}
	for _, o := range perms.Options {
		t := optionTexts[o]
		row := optionRow{Value: o, Name: perms.Name(o), Opens: t.Opens, Risk: t.Risk, On: perms.On(c, o), Lacks: lacks(c, o)}
		d.Lacks = d.Lacks || row.On && row.Lacks
		if strings.HasPrefix(o, "act_") {
			d.Acts = append(d.Acts, row)
		} else {
			d.Reading = append(d.Reading, row)
		}
	}
	s.render(w, r, "options", "Options of "+d.Name, d)
}

func (s *userPages) saveOptions(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	// A form cut short must not count as one with everything off.
	if err := r.ParseForm(); err != nil || r.PostForm.Get("form") != "options" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	chosen := r.PostForm["option"]
	for _, o := range chosen {
		if !slices.Contains(perms.Options, o) {
			http.Error(w, "unknown option", http.StatusBadRequest)
			return
		}
	}
	var options, on, off []string // in the order of perms.Options
	for _, o := range perms.Options {
		now, was := slices.Contains(chosen, o), perms.On(c, o)
		if now {
			options = append(options, o)
		}
		switch {
		case now && !was && s.local && lacks(c, o):
			s.message(w, r, http.StatusConflict, "Nothing was changed", "“"+perms.Name(o)+"” needs a permission from EVE, and that can only be given at the panel's normal address.")
			return
		case now && !was:
			on = append(on, perms.Name(o))
		case was && !now:
			off = append(off, perms.Name(o))
		}
	}
	to := "/characters/" + r.PathValue("id") + "/options"
	if len(on)+len(off) == 0 {
		s.back(w, r, to, "options")
		return
	}
	detail := security.Sanitize(c.Name)
	if len(on) > 0 {
		detail += "; on: " + strings.Join(on, ", ")
	}
	if len(off) > 0 {
		detail += "; off: " + strings.Join(off, ", ")
	}
	if !s.sensitive(w, r, "character_options", detail) {
		return
	}
	if err := syncer.SetOptions(r.Context(), sp, c, options); err != nil {
		s.fail(w, "set options", err)
		return
	}
	c.Options = options
	if len(on) > 0 && len(perms.Missing(c)) > 0 && !s.local {
		s.authorize(w, r, c.ID, options)
		return
	}
	s.back(w, r, to, "options")
}
