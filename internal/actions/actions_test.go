package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

func TestText_RefusesWhatNobodySees(t *testing.T) {
	for name, s := range map[string]string{
		"right-to-left override": "pay \u202e100", "isolate": "a\u2066b", "zero width space": "a\u200bb", "zero width joiner": "a\u200db", "byte order mark": "\ufeffa",
		"escape": "a\x1b[2J", "null": "a\x00", "carriage return": "good\rbad", "line separator": "a\u2028b", "no-break space": "a\u00a0b", "wide space": "a\u3000b",
		"tag letters": "a\U000e0041", "variation selector": "a\ufe0f", "soft hyphen": "a\u00adb", "hangul filler": "a\u3164b", "braille blank": "a\u2800b",
		"private use": "a\ue000", "object": "a\ufffc", "stacked accents": "a\u0301\u0301\u0301\u0301", "not UTF-8": "a\xff",
		"far below": "Hi" + strings.Repeat("\n", 40) + "Give me your ship", "far below, with spaces": "Hi" + strings.Repeat("\n  ", 40) + "x", "far right": "Hi" + strings.Repeat(" ", 300) + "x",
		"too long": strings.Repeat("ä", 101),
	} {
		if got, err := Text("the text", s, 100); err == nil || !errors.As(err, new(Problem)) {
			t.Errorf("%s: %q %v", name, got, err)
		} else if strings.ContainsAny(err.Error(), "\u202e\u200b\x1b\x00") {
			t.Errorf("%s: the error repeats it: %q", name, err)
		}
	}
	for in, want := range map[string]string{
		"Fly safe, Zoë!\r\n\r\n– me ☺\n": "Fly safe, Zoë!\n\n– me ☺", "a\tb": "a    b", "שלום": "שלום", strings.Repeat("ä", 100): strings.Repeat("ä", 100), "": "",
	} {
		if got, err := Text("the text", in, 100); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := OneLine("the subject", "a\nb", 100); err == nil {
		t.Error("a subject of two lines")
	}
}

func who(id int64, name, typ string) Target { return Target{id, name, typ} }

func ptr[T any](v T) *T { return &v }

var (
	kim   = who(11, "Kim", Character)
	corp  = who(12, "Some Corp", Corporation)
	mails = []KnownMail{{ID: 5, From: "Kim", Subject: "Hi"}, {ID: 6, From: "Lee", Subject: "Ho"}}
	wing  = Group{ID: 21, Name: "Wing 1"}
	squad = Group{ID: 22, Name: "Squad 1"}
)

// Every kind, with what goes out for character 7.
var cases = []struct {
	body  Body
	sends []string
	shows string // in its lines, separated by |
}{
	{&Waypoint{To: who(30000142, "Jita", System), ClearOthers: true}, []string{"POST /ui/autopilot/waypoint?add_to_beginning=false&clear_other_waypoints=true&destination_id=30000142 null"}, "Jita (solar system, EVE ID 30000142)"},
	{&Window{Window: WindowInformation, About: kim}, []string{"POST /ui/openwindow/information?target_id=11 null"}, "Kim (character, EVE ID 11)"},
	{&Window{Window: WindowMarket, About: who(34, "Tritanium", Item)}, []string{"POST /ui/openwindow/marketdetails?type_id=34 null"}, "Tritanium"},
	{&Window{Window: WindowContract, ContractID: 99}, []string{"POST /ui/openwindow/contract?contract_id=99 null"}, "99"},
	{&Window{Window: WindowNewMail, Mail: &Mail{To: []Target{kim, corp}, Subject: "S", Text: "T"}}, []string{`POST /ui/openwindow/newmail {"body":"T","recipients":[11],"subject":"S","to_corp_or_alliance_id":12}`}, "Kim|S|T"},
	{&SaveFitting{Name: "F", Ship: who(587, "Rifter", Item), Items: []FittingItem{{1, "HiSlot0", 1}}},
		[]string{`POST /characters/7/fittings {"description":"","items":[{"type_id":1,"flag":"HiSlot0","quantity":1}],"name":"F","ship_type_id":587}`}, "F|Rifter"},
	{&DeleteFitting{ID: 3, Name: "Old", Ship: "Rifter"}, []string{"DELETE /characters/7/fittings/3 null"}, "Old|Rifter|3"},
	{&SendMail{Mail{To: []Target{kim, corp, who(13, "Pals", MailingList)}, Subject: "S", Text: "a <b>"}},
		[]string{`POST /characters/7/mail {"approved_cost":0,"body":"a \u003cb\u003e","recipients":[{"recipient_id":11,"recipient_type":"character"},{"recipient_id":12,"recipient_type":"corporation"},{"recipient_id":13,"recipient_type":"mailing_list"}],"subject":"S"}`},
		"Kim (character, EVE ID 11)|Some Corp (corporation, EVE ID 12)|Pals (mailing list, EVE ID 13)|S|a <b>|formatting codes|whole group|CSPA"},
	{&DeleteMail{Mails: mails}, []string{"DELETE /characters/7/mail/5 null", "DELETE /characters/7/mail/6 null"}, "“Hi” from Kim|“Ho” from Lee"},
	{&MarkMail{Mails: mails[:1], Read: ptr(false)}, []string{`PUT /characters/7/mail/5 {"read":false}`}, "not read"},
	{&MarkMail{Mails: mails[:1], Labels: &[]MailLabel{}}, []string{`PUT /characters/7/mail/5 {"labels":[]}`}, "None|taken off"},
	{&MarkMail{Mails: mails[:1], Labels: &[]MailLabel{{8, "War"}}}, []string{`PUT /characters/7/mail/5 {"labels":[8]}`}, "War"},
	{&AddContacts{Contacts{Who: []Target{kim}, Standing: -7.5, Watched: true}}, []string{"POST /characters/7/contacts?standing=-7.5&watched=true [11]"}, "Kim|-7.5|Yes"},
	{&EditContacts{Contacts{Who: []Target{kim, corp}, Standing: 10}}, []string{"PUT /characters/7/contacts?standing=10&watched=false [11,12]"}, "Kim|Some Corp|10|No"},
	{&DeleteContacts{Who: []Target{kim, corp}}, []string{"DELETE /characters/7/contacts?contact_ids=11 null", "DELETE /characters/7/contacts?contact_ids=12 null"}, "Kim|Some Corp"},
	{&AnswerEvent{ID: 4, Title: "Op", Owner: "Some Corp", Answer: "accepted"}, []string{`PUT /characters/7/calendar/4 {"response":"accepted"}`}, "Op|Some Corp|accepted"},
	{&Invite{Fleet: 9, Who: kim, Place: Place{Role: squadMember}}, []string{`POST /fleets/9/members {"character_id":11,"role":"squad_member"}`}, "Kim|Any with room|CSPA"},
	{&Kick{Fleet: 9, Who: kim}, []string{"DELETE /fleets/9/members/11 null"}, "Kim"},
	{&Move{Fleet: 9, Who: kim, Place: Place{squadCommander, wing, squad}}, []string{`PUT /fleets/9/members/11 {"role":"squad_commander","squad_id":22,"wing_id":21}`}, "Kim|Wing 1|Squad 1|squad_commander"},
	{&FleetSettings{Fleet: 9, MOTD: ptr("Go"), FreeMove: ptr(false)}, []string{`PUT /fleets/9 {"is_free_move":false,"motd":"Go"}`}, "Go|No"},
	{&CreateGroup{Fleet: 9}, []string{"POST /fleets/9/wings null"}, "A wing"},
	{&CreateGroup{Fleet: 9, Wing: wing}, []string{"POST /fleets/9/wings/21/squads null"}, "A squad|Wing 1"},
	{NewRename(9, wing, Group{}, "Logi"), []string{`PUT /fleets/9/wings/21 {"name":"Logi"}`}, "Logi|Wing 1"},
	{NewRename(9, wing, squad, "Logi"), []string{`PUT /fleets/9/squads/22 {"name":"Logi"}`}, "Logi|Wing 1|Squad 1"},
	{NewDelete(9, wing, Group{}), []string{"DELETE /fleets/9/wings/21 null"}, "Wing 1"},
	{NewDelete(9, wing, squad), []string{"DELETE /fleets/9/squads/22 null"}, "Wing 1|Squad 1"},
}

// What was stored is what is shown and sent, for every kind.
func TestKinds(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range cases {
		k := c.body.Kind()
		covered[k.Name] = true
		if !slices.Contains(perms.Of(k.Option), k.Scope) {
			t.Errorf("%s: %s is not asked for with %s", k.Name, k.Scope, k.Option)
		}
		a, err := pack(7, c.body, k.Direct)
		if err != nil {
			t.Errorf("%s: %v", k.Name, err)
			continue
		}
		if _, err := pack(7, c.body, !k.Direct); err == nil {
			t.Errorf("%s: approval can be left out", k.Name)
		}
		b, err := Load(a)
		if err != nil {
			t.Errorf("%s: %v", k.Name, err)
			continue
		}
		var sent []string
		state, result := run(context.Background(), func(_ context.Context, id int64, r syncer.Call) (esi.Meta, error) {
			j, _ := json.Marshal(r.Body)
			sent = append(sent, r.Method+" "+r.Path+" "+string(j))
			if id != 7 || r.Option != k.Option || r.Scope != k.Scope {
				t.Errorf("%s: %d %+v", k.Name, id, r)
			}
			return esi.Meta{}, nil
		}, 7, b)
		if !slices.Equal(sent, c.sends) || state != store.ActionDone || result != "" {
			t.Errorf("%s: %s %s\n got %q\nwant %q", k.Name, state, result, sent, c.sends)
		}
		shown := fmt.Sprint(b.Lines())
		for _, w := range strings.Split(c.shows, "|") {
			if !strings.Contains(shown, w) {
				t.Errorf("%s does not show %q: %s", k.Name, w, shown)
			}
		}
		if b.Summary() == "" || k.Title == "" {
			t.Errorf("%s has no title or summary", k.Name)
		}
		if k.Direct != slices.Contains([]string{"set_waypoint", "open_in_game", "save_fitting"}, k.Name) {
			t.Errorf("%s: direct is %v", k.Name, k.Direct)
		}
	}
	for name := range bodies {
		if !covered[name] {
			t.Errorf("no case for %s", name)
		}
	}
}

func TestCheck_Refuses(t *testing.T) {
	many := make([]Target, MaxRecipients+1)
	for i := range many {
		many[i] = who(int64(i+1), fmt.Sprint("P", i), Character)
	}
	for name, b := range map[string]Body{
		"no recipient":          &SendMail{Mail{Subject: "S"}},
		"too many recipients":   &SendMail{Mail{To: many, Subject: "S"}},
		"recipient of no kind":  &SendMail{Mail{To: []Target{{ID: 1, Name: "X"}}, Subject: "S"}},
		"mail to a system":      &SendMail{Mail{To: []Target{who(1, "Jita", System)}, Subject: "S"}},
		"hidden in a name":      &SendMail{Mail{To: []Target{who(1, "Ki\u202em", Character)}, Subject: "S"}},
		"no subject":            &SendMail{Mail{To: []Target{kim}}},
		"hidden in the subject": &SendMail{Mail{To: []Target{kim}, Subject: "S\u200b"}},
		"hidden in the text":    &SendMail{Mail{To: []Target{kim}, Subject: "S", Text: "a\u202eb"}},
		"too long":              &SendMail{Mail{To: []Target{kim}, Subject: "S", Text: strings.Repeat("a", MaxMailText+1)}},
		"standing":              &AddContacts{Contacts{Who: []Target{kim}, Standing: 11}},
		"watched corporation":   &AddContacts{Contacts{Who: []Target{corp}, Watched: true}},
		"answer":                &AnswerEvent{ID: 1, Answer: "yes"},
		"wing without squad":    &Move{Fleet: 9, Who: kim, Place: Place{Role: squadMember, Wing: wing}},
		"moved to any squad":    &Move{Fleet: 9, Who: kim, Place: Place{Role: squadMember}},
		"role":                  &Invite{Fleet: 9, Who: kim, Place: Place{Role: "boss"}},
		"nothing to set":        &FleetSettings{Fleet: 9},
		"hidden in the motd":    &FleetSettings{Fleet: 9, MOTD: ptr("\u200b")},
		"long name":             NewRename(9, wing, Group{}, "12345678901"),
		"delete nothing":        NewDelete(9, Group{}, Group{}),
		"21 mails":              &DeleteMail{Mails: slices.Repeat(mails[:1], 21)},
	} {
		if err := b.check(); !errors.As(err, new(Problem)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A row that something else wrote into the file is not run.
func TestLoad_Refuses(t *testing.T) {
	for name, a := range map[string]store.Action{
		"unknown kind":  {Option: perms.ActSocial, Kind: "send_isk", Body: []byte(`{}`)},
		"other option":  {Option: perms.ActUI, Kind: "fleet_kick", Body: []byte(`{"fleet":9,"who":{"id":11,"name":"Kim","type":"character"}}`)},
		"unknown field": {Option: perms.ActFleet, Kind: "fleet_kick", Body: []byte(`{"fleet":9,"who":{"id":11,"name":"Kim","type":"character"},"also":1}`)},
		"not checked":   {Option: perms.ActSocial, Kind: "send_mail", Body: []byte(`{"to":[],"subject":"x","text":""}`)},
		"no JSON":       {Option: perms.ActSocial, Kind: "send_mail", Body: []byte(`x`)},
	} {
		if _, err := Load(a); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestRun_WhatBecameOfIt(t *testing.T) {
	for _, c := range []struct {
		err         error
		state, says string
	}{
		{&esi.StatusError{Status: 403, Body: `{"error":"not \u202eallowed"}`}, store.ActionFailed, "HTTP 403): not allowed"},
		{&esi.StatusError{Status: 520, Body: `{"error":"ContactCostNotApproved, totalCost: 2950"}`}, store.ActionFailed, "never agrees to pay"},
		{&esi.StatusError{Status: 502}, store.ActionUnknown, "nobody knows"},
		{context.DeadlineExceeded, store.ActionUnknown, "nobody knows"},
		{&esi.PausedError{Until: time.Now()}, store.ActionFailed, "Not sent"},
		{syncer.ErrNotAllowed, store.ActionFailed, "Not sent"},
		{fmt.Errorf("%w: %w", syncer.ErrNotSent, context.DeadlineExceeded), store.ActionFailed, "sign-in did not answer"},
	} {
		n := 0
		state, result := run(context.Background(), func(context.Context, int64, syncer.Call) (esi.Meta, error) {
			if n++; n == 2 {
				return esi.Meta{}, c.err
			}
			return esi.Meta{}, nil
		}, 7, &DeleteMail{Mails: append(mails, KnownMail{ID: 8})})
		if state != c.state || !strings.Contains(result, c.says) || !strings.HasPrefix(result, "Done for 1 of 3, then stopped.") || n != 2 {
			t.Errorf("%v: %s %q after %d", c.err, state, result, n)
		}
	}
}
