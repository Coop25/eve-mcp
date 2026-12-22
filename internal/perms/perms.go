// Package perms says what a character's options are and which EVE permissions
// each of them needs.
package perms

import (
	"slices"

	"github.com/Coop25/eve-mcp/internal/store"
)

// The options of a character. All are off until its user turns them on.
const (
	Social      = "social"
	Location    = "location"
	Corporation = "corporation"
	ActUI       = "act_ui"
	ActFittings = "act_fittings"
	ActSocial   = "act_social"
	ActFleet    = "act_fleet"
)

// Options are all of them, in the order they are shown.
var Options = []string{Social, Location, Corporation, ActUI, ActFittings, ActSocial, ActFleet}

// Core are the permissions every character is asked for. They only read.
var Core = []string{
	"esi-skills.read_skills.v1", "esi-skills.read_skillqueue.v1",
	"esi-clones.read_clones.v1", "esi-clones.read_implants.v1",
	"esi-assets.read_assets.v1", "esi-universe.read_structures.v1",
	"esi-wallet.read_character_wallet.v1", "esi-markets.read_character_orders.v1", "esi-markets.structure_markets.v1",
	"esi-contracts.read_character_contracts.v1",
	"esi-industry.read_character_jobs.v1", "esi-industry.read_character_mining.v1",
	"esi-characters.read_blueprints.v1", "esi-planets.manage_planets.v1",
	"esi-fittings.read_fittings.v1", "esi-characters.read_loyalty.v1",
	"esi-characters.read_standings.v1", "esi-characters.read_fatigue.v1",
	"esi-characters.read_agents_research.v1", "esi-characters.read_fw_stats.v1",
	"esi-characters.read_medals.v1", "esi-characters.read_titles.v1",
	"esi-characters.read_freelance_jobs.v1", "esi-killmails.read_killmails.v1",
	"esi-search.search_structures.v1", "esi-access.read_lists.v1",
	"esi-activities.read_character.v1", "esi-structures.read_character.v1",
	"esi.activity.char:read", "esi.cosmetic.char:read",
}

var byOption = map[string][]string{
	Social: {"esi-mail.read_mail.v1", "esi-characters.read_contacts.v1", "esi-calendar.read_calendar_events.v1",
		"esi-characters.read_notifications.v1"},
	Location: {"esi-location.read_location.v1", "esi-location.read_ship_type.v1", "esi-location.read_online.v1",
		"esi-fleets.read_fleet.v1"},
	Corporation: {"esi-characters.read_corporation_roles.v1", "esi-alliances.read_contacts.v1",
		"esi-assets.read_corporation_assets.v1", "esi-contracts.read_corporation_contracts.v1",
		"esi-corporations.read_blueprints.v1", "esi-corporations.read_contacts.v1", "esi-corporations.read_container_logs.v1",
		"esi-corporations.read_corporation_membership.v1", "esi-corporations.read_divisions.v1", "esi-corporations.read_facilities.v1",
		"esi-corporations.read_freelance_jobs.v1", "esi-corporations.read_fw_stats.v1", "esi-corporations.read_medals.v1",
		"esi-corporations.read_projects.v1", "esi-corporations.read_standings.v1", "esi-corporations.read_starbases.v1",
		"esi-corporations.read_structures.v1", "esi-corporations.read_titles.v1", "esi-corporations.track_members.v1",
		"esi-industry.read_corporation_jobs.v1", "esi-industry.read_corporation_mining.v1",
		"esi-killmails.read_corporation_killmails.v1", "esi-markets.read_corporation_orders.v1",
		"esi-planets.read_customs_offices.v1", "esi-structures.read_corporation.v1", "esi-wallet.read_corporation_wallets.v1"},
	ActUI:       {"esi-ui.write_waypoint.v1", "esi-ui.open_window.v1"},
	ActFittings: {"esi-fittings.write_fittings.v1"},
	ActSocial: {"esi-mail.send_mail.v1", "esi-mail.organize_mail.v1", "esi-characters.write_contacts.v1",
		"esi-calendar.respond_calendar_events.v1"},
	ActFleet: {"esi-fleets.read_fleet.v1", "esi-fleets.write_fleet.v1"},
}

// Scopes are the permissions to ask EVE for when a character has these options.
func Scopes(options []string) []string {
	out := slices.Clone(Core)
	for _, o := range Options {
		if !slices.Contains(options, o) {
			continue
		}
		for _, s := range byOption[o] {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// Of are the permissions one option adds.
func Of(option string) []string { return slices.Clone(byOption[option]) }

// Missing are the permissions a character lacks for the options it has.
func Missing(c store.Character) (out []string) {
	for _, s := range Scopes(c.Options) {
		if !slices.Contains(c.Scopes, s) {
			out = append(out, s)
		}
	}
	return out
}

// On reports whether a character has an option; "" is on for everybody.
func On(c store.Character, option string) bool {
	return option == "" || slices.Contains(c.Options, option)
}
