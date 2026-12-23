package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/actions"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	scopeReadMail     = "esi-mail.read_mail.v1"
	scopeReadCalendar = "esi-calendar.read_calendar_events.v1"
	scopeReadFittings = "esi-fittings.read_fittings.v1"
	scopeReadFleet    = "esi-fleets.read_fleet.v1"
	scopeSearch       = "esi-search.search_structures.v1"
)

// esiTypes are the lists in EVE's answer to names.
var esiTypes = map[string]string{"characters": actions.Character, "corporations": actions.Corporation, "alliances": actions.Alliance,
	"factions": actions.Faction, "stations": actions.Station, "systems": actions.System}

// targets finds who or what names stand for, among some types. A name has to
// fit exactly but for upper and lower case, and only one: a guess could send
// a mail to somebody else. "corporation: Name" says which type is meant.
func (d *deps) targets(ctx context.Context, c store.Character, names []string, limit int, types ...string) ([]actions.Target, error) {
	type wanted struct {
		name  string
		types []string
	}
	var want []wanted
	var ask []string
	seen := map[string]bool{}
	for _, n := range names {
		n, err := actions.OneLine("a name", n, 120)
		if err != nil {
			return nil, problem(err)
		}
		if seen[strings.ToLower(n)] {
			continue
		}
		seen[strings.ToLower(n)] = true
		w := wanted{n, slices.DeleteFunc(slices.Clone(types), func(t string) bool { return t == actions.MailingList })}
		if kind, rest, ok := strings.Cut(n, ":"); ok {
			if i := slices.IndexFunc(types, func(t string) bool { return strings.EqualFold(t, strings.TrimSpace(kind)) }); i >= 0 {
				w = wanted{strings.TrimSpace(rest), types[i : i+1]}
			}
		}
		if w.name == "" || len([]rune(w.name)) > 100 {
			return nil, userError("a name is empty or too long")
		}
		want = append(want, w)
		if w.types[0] != actions.MailingList && !slices.ContainsFunc(ask, func(a string) bool { return strings.EqualFold(a, w.name) }) {
			ask = append(ask, w.name)
		}
	}
	if len(want) == 0 || len(want) > limit {
		return nil, userErrorf("give between 1 and %d names", limit)
	}
	var found map[string][]struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if len(ask) > 0 {
		if _, err := d.esi.Public(ctx, http.MethodPost, "/universe/ids", ask, &found); err != nil {
			return nil, asking(err, "EVE knows none of these names")
		}
	}
	var lists []actions.Target
	if slices.ContainsFunc(want, func(w wanted) bool { return w.types[0] == actions.MailingList }) {
		var got []struct {
			ID   int64  `json:"mailing_list_id"`
			Name string `json:"name"`
		}
		if err := d.read(ctx, c, perms.Social, scopeReadMail, fmt.Sprintf("/characters/%d/mail/lists", c.ID), "no mailing lists", &got); err != nil {
			return nil, err
		}
		for _, l := range got {
			lists = append(lists, actions.Target{ID: l.ID, Name: l.Name, Type: actions.MailingList})
		}
	}
	var out []actions.Target
	for _, w := range want {
		var fit []actions.Target
		for list, l := range found {
			for _, f := range l {
				// EVE also answers with those whose ticker it is.
				if t := esiTypes[list]; slices.Contains(w.types, t) && strings.EqualFold(f.Name, w.name) {
					fit = append(fit, actions.Target{ID: f.ID, Name: security.Sanitize(f.Name), Type: t})
				}
			}
		}
		if w.types[0] == actions.MailingList {
			for _, l := range lists {
				if strings.EqualFold(l.Name, w.name) {
					l.Name = security.Sanitize(l.Name)
					fit = append(fit, l)
				}
			}
		}
		one, err := only(fit, w.name, w.types)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, one) {
			out = append(out, one)
		}
	}
	return out, nil
}

// ambiguous is a name that several of a kind have.
type ambiguous struct{ userError }

func (a ambiguous) Unwrap() error { return a.userError }

func only(fit []actions.Target, name string, types []string) (actions.Target, error) {
	name = security.Sanitize(name)
	switch len(fit) {
	case 0:
		return actions.Target{}, userErrorf("there is no %s called exactly %q", strings.Join(types, ", "), name)
	case 1:
		return fit[0], nil
	}
	var is []string
	for _, f := range fit {
		is = append(is, f.Type)
	}
	slices.Sort(is)
	if is[0] == is[len(is)-1] {
		return actions.Target{}, ambiguous{userError(fmt.Sprintf("there is more than one %s called %q, so it is not clear which is meant", is[0], name))}
	}
	return actions.Target{}, userErrorf("%q stands for more than one: %s; write the type before the name, such as %q", name, strings.Join(is, ", "), is[0]+": "+name)
}

// destination finds a solar system, station or structure.
func (d *deps) destination(ctx context.Context, c store.Character, name string) (actions.Target, error) {
	l, err := d.targets(ctx, c, []string{name}, 1, actions.System, actions.Station)
	if err == nil {
		return l[0], nil
	}
	name, terr := actions.OneLine("a name", name, 100)
	if terr != nil || len([]rune(name)) < 3 || !errors.As(err, new(userError)) {
		return actions.Target{}, err
	}
	var found struct {
		Structure []int64 `json:"structure"`
	}
	path := fmt.Sprintf("/characters/%d/search?categories=structure&strict=true&search=%s", c.ID, url.QueryEscape(name))
	if rerr := d.read(ctx, c, "", scopeSearch, path, "nothing found", &found); rerr != nil {
		return actions.Target{}, err // what is known already
	}
	names, nerr := d.esi.Names(ctx, c.ID, found.Structure)
	if nerr != nil {
		return actions.Target{}, err
	}
	var fit []actions.Target
	for _, id := range found.Structure {
		if n := names[id].Name; strings.EqualFold(n, name) {
			fit = append(fit, actions.Target{ID: id, Name: security.Sanitize(n), Type: actions.Structure})
		}
	}
	return only(fit, name, []string{actions.System, actions.Station, actions.Structure})
}

// read asks EVE for something of the character's; absent is what to say when
// there is no such thing.
func (d *deps) read(ctx context.Context, c store.Character, option, scope, path, absent string, out any) error {
	if !perms.On(c, option) {
		return optionOff(c, option)
	}
	_, err := d.esi.Call(ctx, c.ID, syncer.Call{Option: option, Scope: scope, Path: path, Out: out})
	return asking(err, absent)
}

// asking makes EVE's errors readable for the caller.
func asking(err error, absent string) error {
	var se *esi.StatusError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syncer.ErrNotAllowed):
		return userError("the character has to be authorized again on the eve-mcp panel first: EVE has not given permission for this")
	case errors.As(err, &se) && (se.Status == http.StatusNotFound || se.Status == http.StatusForbidden):
		return userError(absent)
	case errors.As(err, &se), errors.As(err, new(*esi.PausedError)), errors.Is(err, context.DeadlineExceeded):
		return userError("EVE did not answer; nothing was done. Try again in a minute")
	}
	return err
}

// problem passes on what is wrong with an action.
func problem(err error) error {
	var p actions.Problem
	switch {
	case errors.As(err, &p):
		return userError(p)
	case errors.Is(err, store.ErrOptionOff), errors.Is(err, store.ErrNotFound):
		return userError("this was just turned off for the character")
	}
	return err
}
