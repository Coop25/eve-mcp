package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// socialToolNames are the tools of tools_social.go that TestPublic_ToolSet expects.
var socialToolNames = []string{"get_calendar", "get_contacts", "get_notifications", "read_mail", "search_mail"}

const (
	alice    = 90000001
	bob      = 90000002
	testList = 145000001
	oldList  = 145000002 // one the character has left
)

// idESI records whose names are asked for.
type idESI struct {
	*fakeESI
	ids []int64
}

func (f *idESI) Names(ctx context.Context, c int64, ids []int64) (map[int64]store.Name, error) {
	f.ids = append(f.ids, ids...)
	return f.fakeESI.Names(ctx, c, ids)
}

func seedSocial(t *testing.T, st *store.User, id int64, name string) {
	t.Helper()
	seedChar(t, st, id, name)
	must(t, st.SetOptions(ctx, id, []string{perms.Social}, store.Synced{}))
	for _, ep := range []string{"mail", "mail_labels", "mailing_lists", "contacts", "contact_labels", "calendar", "notifications"} {
		must(t, st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: ep, LastOK: t0.Add(-time.Minute)}))
	}
}

func setupSocial(t *testing.T) (*caller, *idESI) {
	c := setup(t)
	seedRef(t, c.ref)
	seedSocial(t, c.st, 1, "Zed")
	c.f.names = map[int64]store.Name{1: {Name: "Zed"}, alice: {Name: "Alice\u200b"}, bob: {Name: "Bob"}, 98000001: {Name: "Test Corp"}, 98000002: {Name: "Other Corp"}, 98000009: {Name: "Some Alliance"},
		30000142: {Name: "Jita"}, 1000000000001: {Name: "Jita - Home"}}
	f := &idESI{fakeESI: c.f}
	c.cs = connect(t, buildServer((&deps{st: c.st, ref: c.ref, esi: f, market: c.m, now: func() time.Time { return t0 }}).tools(), perms.Options))
	return c, f
}

func seedMail(t *testing.T, st *store.User, char int64, body string, m esidata.StoredMail) {
	t.Helper()
	if body != "" {
		m.Body = &body
	}
	b, err := json.Marshal(m)
	must(t, err)
	_, err = st.PutRecords(ctx, char, perms.Social, "mail", []store.Record{{ID: m.ID, At: m.Timestamp, Body: b}})
	must(t, err)
}

func mail(id, from int64, subject string, age time.Duration, to ...esidata.Recipient) esidata.StoredMail {
	return esidata.StoredMail{Mail: esidata.Mail{ID: id, From: from, Subject: subject, Timestamp: t0.Add(-age), Labels: []int64{1}, Recipients: to}}
}

func seedMails(t *testing.T, st *store.User) {
	me := esidata.Recipient{ID: 1, Type: "character"}
	seedMail(t, st, 1, "Hello <b>Zed</b>,<br>meet me at the <a href=\"showinfo:5//30000142\">place</a>\u202e", mail(101, alice, "Meeting\u200b", time.Hour, me))
	read := mail(102, bob, "Ship offer", 2*time.Hour, me)
	read.IsRead = true
	seedMail(t, st, 1, "Cheap Guardian", read)
	seedMail(t, st, 1, "List news", mail(103, testList, "News", 3*time.Hour, esidata.Recipient{ID: testList, Type: esidata.MailList}))
	left := mail(104, oldList, "Old news", 4*time.Hour, esidata.Recipient{ID: oldList, Type: esidata.MailList})
	left.Gone, left.Labels = true, []int64{1, 1 << 40}
	seedMail(t, st, 1, "x", left)
	seedMail(t, st, 1, "", mail(105, bob, "Unfetched", 5*time.Hour, me))
	seedMail(t, st, 1, "ancient", mail(106, bob, "Ancient", 40*24*time.Hour, me))
	must(t, st.PutDocument(ctx, 1, perms.Social, "mail_labels", json.RawMessage(`{"total_unread_count":4,"labels":[{"label_id":1,"name":"Inbox"},{"label_id":1099511627776,"name":"Trade"}]}`), t0))
	must(t, st.PutDocument(ctx, 1, perms.Social, "mailing_lists", []esidata.MailingList{{ID: testList, Name: "test_list"}}, t0))
}

func ids(v any) (out []int) {
	for _, m := range list(v) {
		out = append(out, int(m["id"].(float64)))
	}
	return out
}

func TestSearchMail_Filters(t *testing.T) {
	c, _ := setupSocial(t)
	seedMails(t, c.st)
	for _, tc := range []struct {
		args map[string]any
		want []int
	}{
		{nil, []int{101, 102, 103, 104, 105}},
		{map[string]any{"days": 60}, []int{101, 102, 103, 104, 105, 106}},
		{map[string]any{"from": "ALICE"}, []int{101}},
		{map[string]any{"from": "test_"}, []int{103}},
		{map[string]any{"text": "guardian"}, []int{102}},
		{map[string]any{"text": "meeting"}, []int{101}},
		{map[string]any{"text": "<b>"}, nil},
		{map[string]any{"unread_only": true}, []int{101, 103, 104, 105}},
		{map[string]any{"label": "trade"}, []int{104}},
		{map[string]any{"label": "test_list"}, []int{103}},
		{map[string]any{"limit": 2}, []int{101, 102}},
	} {
		out := c.ok("search_mail", tc.args)
		if got := ids(out["mails"]); !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.args, got, tc.want)
		}
		if tc.args["limit"] != nil && out["omitted"] != 3.0 {
			t.Errorf("omitted %v", out["omitted"])
		}
		if hint := strings.Contains(fmt.Sprint(out["notes"]), "the text of 1 mails is not here"); hint != (tc.args["text"] != nil) {
			t.Errorf("%v: notes %v", tc.args, out["notes"])
		}
	}
	if _, e := c.call("search_mail", map[string]any{"days": -1}); !strings.Contains(e, "days must be") {
		t.Errorf("%q", e)
	}
}

func TestSearchMail_WhatItSays(t *testing.T) {
	c, f := setupSocial(t)
	seedMails(t, c.st)
	out := c.ok("search_mail", nil)
	m := list(out["mails"])
	if m[0]["written_by"] != "Alice" || m[0]["subject"] != "Meeting" || m[0]["first_line"] != "Hello Zed," || m[0]["unread"] != true ||
		m[0]["sent_at"] != "2026-12-22T11:00:00Z" || fmt.Sprint(m[0]["to"], m[0]["labels"]) != "[Zed] [Inbox]" {
		t.Errorf("%v", m[0])
	}
	if m[2]["written_by"] != "test_list (mailing list)" || m[3]["written_by"] != "unknown (145000002) (mailing list)" || m[3]["deleted_in_game"] != true {
		t.Errorf("%v\n%v", m[2], m[3])
	}
	if slices.Contains(f.ids, testList) || slices.Contains(f.ids, oldList) {
		t.Errorf("EVE was asked for the name of a mailing list: %v", f.ids)
	}
	if b := list(out["mailboxes"]); len(b) != 1 || b[0]["unread"] != 4.0 || b[0]["data_as_of"] != "2026-12-22T11:59:00Z" {
		t.Errorf("%v", b)
	}
	if !strings.Contains(fmt.Sprint(out["notes"]), "does not mark anything as read") {
		t.Errorf("%v", out["notes"])
	}
}

func TestReadMail(t *testing.T) {
	c, _ := setupSocial(t)
	seedMails(t, c.st)
	out := c.ok("read_mail", map[string]any{"id": 101})
	if out["text"] != "Hello Zed,\nmeet me at the place [showinfo:5//30000142]" || out["written_by"] != "Alice" || out["character"] != "Zed" || out["first_line"] != nil || out["data_as_of"] != "2026-12-22T11:59:00Z" {
		t.Errorf("%v", out)
	}
	if _, e := c.call("read_mail", map[string]any{"id": 999}); !strings.Contains(e, "no mail with the ID 999") {
		t.Errorf("%q", e)
	}
	seedMail(t, c.st, 1, strings.Repeat("é", 9000), mail(107, alice, "Long", time.Hour))
	if s := c.ok("read_mail", map[string]any{"id": 107})["text"].(string); !strings.HasSuffix(s, "[cut: 1000 more characters]") {
		t.Errorf("%d bytes, not cut", len(s))
	}
}

func TestReadMail_TextNotSyncedYet(t *testing.T) {
	c, _ := setupSocial(t)
	seedMails(t, c.st)
	if out := c.ok("read_mail", map[string]any{"id": 105}); out["text"] != "" || !strings.Contains(fmt.Sprint(out["notes"]), "did not give the text") {
		t.Errorf("%v", out)
	}
	c.f.answer = func(_, path string, _ any) (string, error) {
		if path != "/characters/1/mail/105" {
			return "", errors.New(path)
		}
		return `{"body":"Now<br>here"}`, nil
	}
	c.f.calls = nil
	if out := c.ok("read_mail", map[string]any{"id": 105}); out["text"] != "Now\nhere" {
		t.Errorf("%v", out)
	}
	if len(c.f.calls) != 1 || c.f.calls[0].Option != perms.Social {
		t.Errorf("%+v", c.f.calls)
	}
}

func TestGetContacts(t *testing.T) {
	c, _ := setupSocial(t)
	seedSocial(t, c.st, 2, "Abe") // nothing synced
	yes := true
	contacts := []esidata.Contact{{ID: bob, Type: "character", Standing: -10, IsBlocked: &yes}, {ID: 98000001, Type: "corporation", Standing: 5, LabelIDs: []int64{1 << 62}, IsWatched: true}, {ID: alice, Type: "character", Standing: 10}}
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "contacts", contacts, t0))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "contact_labels", []esidata.ContactLabel{{ID: 1 << 62, Name: "Fri\u200bends"}, {ID: 2, Name: "Other"}}, t0))
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{nil, "Alice Test Corp Bob"},
		{map[string]any{"name": "corp"}, "Test Corp"},
		{map[string]any{"label": "friends"}, "Test Corp"},
		{map[string]any{"max_standing": 0}, "Bob"},
		{map[string]any{"min_standing": 5, "limit": 1}, "Alice"},
	} {
		out := c.ok("get_contacts", tc.args)
		var got []string
		for _, k := range list(out["contacts"]) {
			got = append(got, k["name"].(string))
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%v: %v", tc.args, got)
		}
		if tc.args["limit"] != nil && out["omitted"] != 1.0 {
			t.Errorf("omitted %v", out["omitted"])
		}
	}
	out := c.ok("get_contacts", nil)
	l, k := list(out["lists"]), list(out["contacts"])
	if len(l) != 1 || l[0]["contacts"] != 3.0 || l[0]["positive"] != 2.0 || l[0]["negative"] != 1.0 || !strings.Contains(fmt.Sprint(out["notes"]), "Abe has to be authorized") {
		t.Errorf("%v %v", l, out["notes"])
	}
	if fmt.Sprint(k[1]["labels"]) != "[Friends]" || k[1]["watched"] != true || k[2]["blocked"] != true {
		t.Errorf("%v", k)
	}
}

func TestGetCalendar(t *testing.T) {
	c, _ := setupSocial(t)
	seedSocial(t, c.st, 2, "Abe")
	event := func(id int64, in time.Duration, title, response string) esidata.StoredEvent {
		return esidata.StoredEvent{CalendarEvent: esidata.CalendarEvent{ID: id, Date: t0.Add(in), Title: title, Response: response},
			Detail: &esidata.CalendarDetail{Minutes: 60, OwnerName: "Test Corp", OwnerType: "corporation", Text: "Bring <b>logi</b><br>" + strings.Repeat("z", 6000)}}
	}
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "calendar", []esidata.StoredEvent{event(5, 48*time.Hour, "Fleet\u202e", "accepted"), event(6, -30*time.Minute, "Running", "accepted"),
		event(7, -2*time.Hour, "Over", "accepted"), event(8, 40*24*time.Hour, "Far", "accepted")}, t0))
	bare := event(5, 48*time.Hour, "Fleet", "not_responded")
	bare.Detail = nil
	must(t, c.st.PutDocument(ctx, 2, perms.Social, "calendar", []esidata.StoredEvent{bare}, t0))
	out := c.ok("get_calendar", nil)
	e := list(out["events"])
	if got := ids(out["events"]); !slices.Equal(got, []int{6, 5}) {
		t.Fatalf("%v", got)
	}
	if e[1]["title"] != "Fleet" || e[1]["starts"] != "2026-12-24T12:00:00Z" || e[1]["written_by"] != "Test Corp" || !strings.HasPrefix(e[1]["text"].(string), "Bring logi\nzzz") || e[1]["duration_minutes"] != 60.0 {
		t.Errorf("%v", e[1])
	}
	answers := map[string]any{}
	for _, r := range list(e[1]["my_responses"]) {
		answers[r["character"].(string)] = r["response"]
	}
	if len(answers) != 2 || answers["Zed"] != "accepted" || answers["Abe"] != "not_responded" {
		t.Errorf("%v", answers)
	}
	if got := ids(c.ok("get_calendar", map[string]any{"unanswered_only": true})["events"]); !slices.Equal(got, []int{5}) {
		t.Errorf("unanswered %v", got)
	}
	if got := ids(c.ok("get_calendar", map[string]any{"title": "FAR", "days": 60})["events"]); !slices.Equal(got, []int{8}) {
		t.Errorf("by title %v", got)
	}
	var many []esidata.StoredEvent
	for i := range 60 {
		many = append(many, event(int64(100+i), time.Duration(i+1)*time.Hour, "Many", "accepted"))
	}
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "calendar", many, t0))
	out = c.ok("get_calendar", map[string]any{"characters": "Zed", "limit": 50})
	if b, _ := json.Marshal(out); len(b) > 50_000 || out["omitted"] != 10.0 {
		t.Errorf("%d bytes, omitted %v", len(b), out["omitted"])
	}
}

func seedNotices(t *testing.T, st *store.User, list ...esidata.Notification) {
	t.Helper()
	for i, n := range list {
		n.ID, n.Timestamp = int64(100000000001+i), t0.Add(-time.Duration(i+1)*time.Hour)
		b, err := json.Marshal(n)
		must(t, err)
		_, err = st.PutRecords(ctx, 1, perms.Social, "notification", []store.Record{{ID: n.ID, At: n.Timestamp, Body: b}})
		must(t, err)
	}
}

const attackText = `allianceID: null
armorPercentage: 100.0
charID: 90000002
corpLinkData:
- showinfo
- 2
- 98000002
corpName: Other Corp
hullPercentage: 100.0
shieldPercentage: 94.88716147275748
solarsystemID: 30000142
structureID: &id001 1000000000001
structureShowInfoData:
- showinfo
- 11987
- *id001
structureTypeID: 11987
`

func TestGetNotifications_InWords(t *testing.T) {
	c, f := setupSocial(t)
	for _, tc := range []struct{ typ, text, kind, want string }{
		{"StructureUnderAttack", attackText, "structure", "Jita - Home (Guardian) in Jita is under attack by Bob, Other Corp: shield 95%, armor 100%, hull 100%"},
		{"StructureLostShields", "solarsystemID: 30000142\nstructureID: &id001 1000000000001\nstructureTypeID: 11987\ntimeLeft: 864000000000\ntimestamp: 132792333490000000\nvulnerableTime: 9000000000\n",
			"structure", "Jita - Home (Guardian) in Jita lost its shields and is reinforced until 2026-12-23T11:00:00Z"},
		{"StructureFuelAlert", "listOfTypesAndQty:\n- - 307\n  - 11987\nsolarsystemID: 30000142\nstructureID: 1000000000001\nstructureTypeID: 11987\n",
			"structure", "Jita - Home (Guardian) in Jita is running out of fuel; left: 307 Guardian"},
		{"WarDeclared", "againstID: 98000001\ncost: 100000000\ndeclaredByID: 98000002\ndelayHours: 24\nhostileState: false\ntimeStarted: 133794972000000000\nwarHQ: <b>HQ</b>\n",
			"war", "Other Corp declared war on Test Corp; fighting begins 24 hours after that"},
		{"WarInherited", "againstID: 98000009\nallianceID: 98000009\ndeclaredByID: 98000002\nopponentID: 98000002\nquitterID: 98000001\n",
			"war", "Test Corp left Some Alliance, so a new war between it and Other Corp began"},
		{"KillReportVictim", "killMailHash: aa\nkillMailID: 9\nvictimID: 90000002\nvictimShipTypeID: 11987\n", "kill", "The character lost Guardian"},
		{"CorpAppNewMsg", "applicationText: 'Hi, it''s me.\n\n  Let me in'\ncharID: 90000001\ncorpID: 98000001\n", "corporation", "Alice applied to join Test Corp"},
		{"BountyClaimMsg", "amount: 1250000.5\ncharID: 90000002\n", "bounty", "A bounty of 1250000 ISK was paid out to Bob"},
		{"MoonminingExtractionStarted", "autoTime: 134114832000000000\nmoonID: 40000001\noreVolumeByType:\n  45490: 1288475.1\nreadyTime: 134114724000000000\nsolarSystemID: 30000142\nstartedBy: 90000001\nstructureID: 1000000000001\nstructureName: Drill\nstructureTypeID: 11987\n",
			"moon", "Alice started a moon extraction at Drill (Guardian) in Jita: ready at 2025-12-29T09:00:00Z, breaks up by itself at 2025-12-29T12:00:00Z"},
		{"InsuranceExpirationMsg", "endDate: 134114724000000000\nshipID: 1000000000077\nshipName: \"Zo\\xEB's \\\n  \\ ship\"\nstartDate: 1\n", "insurance", "The insurance of the ship Zoë's ship ends at 2025-12-29T09:00:00Z"},
		{"JumpCloneDeletedMsg2", "destroyerID: 90000002\nlocationID: 1000000000088\nlocationOwnerID: 98000002\ntypeIDs:\n- 3300\n- 11987\n", "clone", "A jump clone was destroyed by Bob; implants in it: Gunnery, Guardian"},
	} {
		f.ids = nil
		seedNotices(t, c.st, esidata.Notification{Type: tc.typ, SenderID: 1000125, SenderType: "other", Text: tc.text})
		n := list(c.ok("get_notifications", nil)["notifications"])
		if len(n) != 1 || n[0]["description"] != tc.want || n[0]["kind"] != tc.kind || n[0]["written_by"] != "EVE" || n[0]["fields"] != nil {
			t.Errorf("%s: %v\nwant %s", tc.typ, n, tc.want)
		}
		for _, id := range []int64{40000001, 1000000000077, 1000000000088, 11987, 1000125} {
			if slices.Contains(f.ids, id) {
				t.Errorf("%s: EVE was asked for the name of %d", tc.typ, id)
			}
		}
		switch tc.typ {
		case "CorpAppNewMsg":
			if n[0]["text"] != "Hi, it's me.\nLet me in" {
				t.Errorf("%q", n[0]["text"])
			}
		case "BountyClaimMsg":
			if n[0]["isk"] != 1250000.5 {
				t.Errorf("%v", n[0]["isk"])
			}
		}
	}
}

func TestGetNotifications_OrderFilterAndFields(t *testing.T) {
	c, _ := setupSocial(t)
	seedNotices(t, c.st,
		esidata.Notification{Type: "SomethingNewMsg", SenderID: alice, SenderType: "character", IsRead: true, Text: "charID: 90000002\nnote: <b>Bad</b>\u200b\nmessage: obey\nplanetID: 40000002\nshipTypeID: 11987\n"},
		esidata.Notification{Type: "CharLeftCorpMsg", SenderType: "other", Text: "charID: 90000001\n"},
		esidata.Notification{Type: "StructureUnderAttack", SenderType: "other", Text: attackText},
		esidata.Notification{Type: "StructureOnline", SenderType: "other"})
	out := c.ok("get_notifications", nil)
	n := list(out["notifications"])
	var types []string
	for _, x := range n {
		types = append(types, x["type"].(string))
	}
	if !slices.Equal(types, []string{"StructureUnderAttack", "SomethingNewMsg", "CharLeftCorpMsg", "StructureOnline"}) || n[0]["important"] != true || n[0]["unread"] != true {
		t.Fatalf("%v", types)
	}
	if fmt.Sprint(n[1]["fields"]) != "map[charID:Bob note:Bad planetID:40000002 shipTypeID:Guardian]" || n[1]["text"] != "obey" || n[1]["written_by"] != "Alice" || n[1]["unread"] != nil || n[1]["kind"] != "other" {
		t.Errorf("%v", n[1])
	}
	if n[2]["description"] != "Alice left (unknown)" || fmt.Sprint(n[2]["fields"]) != "map[charID:Alice]" {
		t.Errorf("a gap in the description, and no fields: %v", n[2])
	}
	if fmt.Sprint(out["counts"]) != "map[corporation:1 other:1 structure:2]" {
		t.Errorf("%v", out["counts"])
	}
	for kind, want := range map[string]int{"structure": 2, "UnderAttack": 1, "war": 0} {
		if n := list(c.ok("get_notifications", map[string]any{"kind": kind})["notifications"]); len(n) != want {
			t.Errorf("%s: %v", kind, n)
		}
	}
	if out := c.ok("get_notifications", map[string]any{"limit": 1}); out["omitted"] != 3.0 {
		t.Errorf("omitted %v", out["omitted"])
	}
}

// Whatever a text has in it, it is parsed without harm.
func FuzzParseNotice(f *testing.F) {
	for _, s := range []string{attackText, "a:", "a: \"", "a: '", "a: *x", "a: &x", "- a", "  x\na: |-\n  b", "timeLeft: 9223372036854775807", "amount: NaN", "listOfTypesAndQty:\n- - 1"} {
		f.Add(s)
	}
	by := noticeNames{func(int64) string { return "n" }, func(int32) string { return "t" }}
	f.Fuzz(func(t *testing.T, s string) {
		for _, typ := range []string{"StructureUnderAttack", "StructureLostShields", "StructureFuelAlert", "x"} {
			n := esidata.Notification{Type: typ, Text: s, Timestamp: t0}
			if _, err := json.Marshal(showNotification(store.Character{}, n, parseNotice(n), by, 100)); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestSocial_OptionOff(t *testing.T) {
	c, _ := setupSocial(t)
	seedChar(t, c.st, 2, "Off")
	seedMails(t, c.st)
	for tool, args := range map[string]map[string]any{"search_mail": {}, "get_contacts": {}, "get_calendar": {}, "get_notifications": {}} {
		out := c.ok(tool, args)
		if !strings.Contains(fmt.Sprint(out["notes"]), "Off does not have this turned on ("+perms.Name(perms.Social)+")") {
			t.Errorf("%s: %v", tool, out["notes"])
		}
	}
	c.f.asked = nil
	if _, e := c.call("read_mail", map[string]any{"id": 101, "character": "Off"}); !strings.Contains(e, "Off does not have this turned on") {
		t.Errorf("%q", e)
	}
	if len(c.f.asked) != 0 {
		t.Errorf("asked EVE for %v", c.f.asked)
	}
	if got := toolNames(t, connect(t, buildServer((&deps{st: c.st, ref: c.ref, esi: c.f, now: time.Now}).tools(), nil))); slices.ContainsFunc(socialToolNames, func(n string) bool { return slices.Contains(got, n) }) {
		t.Errorf("served without the option: %v", got)
	}
}

// Nothing hidden gets through any of the tools.
func TestSocial_Sanitized(t *testing.T) {
	c, _ := setupSocial(t)
	const evil = "Bad\u202e\u200b\x1b\U000E0041"
	body := evil + "text <a href=\"" + evil + "\">x</a>&#8203;"
	c.f.names[alice] = store.Name{Name: evil + "Alice"}
	seedMail(t, c.st, 1, body, mail(101, alice, evil+"subject", time.Hour, esidata.Recipient{ID: testList, Type: esidata.MailList}))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "mail_labels", json.RawMessage(`{"labels":[{"label_id":1,"name":"Bad\u200blabel"}]}`), t0))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "mailing_lists", []esidata.MailingList{{ID: testList, Name: evil + "list"}}, t0))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "contacts", []esidata.Contact{{ID: alice, Type: evil, LabelIDs: []int64{1}}}, t0))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "contact_labels", []esidata.ContactLabel{{ID: 1, Name: evil + "contactlabel"}}, t0))
	must(t, c.st.PutDocument(ctx, 1, perms.Social, "calendar", []esidata.StoredEvent{{CalendarEvent: esidata.CalendarEvent{ID: 1, Date: t0.Add(time.Hour), Title: evil + "title", Response: evil},
		Detail: &esidata.CalendarDetail{OwnerName: evil + "owner", OwnerType: evil, Text: body}}}, t0))
	seedNotices(t, c.st, esidata.Notification{Type: evil + "type", SenderID: alice, SenderType: "character", Text: evil + "key: " + evil + "value\nmessage: " + evil + "message\n"},
		esidata.Notification{Type: "InsuranceInvalidatedMsg", Text: "shipName: \"Bad\\u200Bship\"\n"})
	seen := ""
	for _, x := range []struct {
		tool string
		args map[string]any
	}{{"search_mail", nil}, {"read_mail", map[string]any{"id": 101}}, {"get_contacts", nil}, {"get_calendar", nil}, {"get_notifications", nil}} {
		s := fmt.Sprint(c.ok(x.tool, x.args))
		if strings.ContainsAny(s, "\u202e\u200b\x1b\U000E0041") {
			t.Errorf("%s: %q", x.tool, s)
		}
		seen += s
	}
	for _, want := range []string{"Badtext", "BadAlice", "Badsubject", "Badlabel", "Badlist", "Badcontactlabel", "Badtitle", "Badowner", "Badtype", "Badkey", "Badvalue", "Badmessage", "Badship"} {
		if !strings.Contains(seen, want) {
			t.Errorf("%s never appeared, so nothing was checked", want)
		}
	}
}

// Another user's mail and characters answer as if they did not exist.
func TestIsolation_Social(t *testing.T) {
	e := newEndpoint(t)
	b := e.users.Of(e.users.B).Store
	e.users.Character(e.users.B, 900000001, "Quorra")
	must(t, b.SetOptions(ctx, 900000001, []string{perms.Social}, store.Synced{}))
	seedMail(t, b, 900000001, "secret", mail(777, alice, "Hidden", time.Hour))
	seedSocial(t, e.users.Of(e.users.A).Store, 71, "Annabel")
	if w := e.request(call("read_mail", map[string]any{"id": 777}), with(e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("Bert can't read his own: %s", w.Body)
	}
	theirs := strings.ReplaceAll(e.request(call("read_mail", map[string]any{"id": 777})).Body.String(), "777", "N")
	none := strings.ReplaceAll(e.request(call("read_mail", map[string]any{"id": 778})).Body.String(), "778", "N")
	if theirs != none || strings.Contains(theirs, "secret") {
		t.Errorf("%s\n%s", theirs, none)
	}
	for _, tool := range []string{"search_mail", "get_contacts", "get_calendar", "get_notifications"} {
		asking := func(who string) string {
			return strings.ReplaceAll(e.request(call(tool, map[string]any{"characters": who})).Body.String(), who, "ASKED")
		}
		if got, want := asking("Quorra"), asking("Nobody"); got != want || !strings.Contains(got, "unknown character") {
			t.Errorf("%s: %s\n%s", tool, got, want)
		}
		if s := e.request(call(tool, map[string]any{})).Body.String(); strings.Contains(s, "Quorra") || strings.Contains(s, "Hidden") || strings.Contains(s, `"isError":true`) {
			t.Errorf("%s: %s", tool, s)
		}
	}
}

// The wordings use only fields that something knows how to show, and types and
// endpoints that exist.
func TestSocial_NamesFit(t *testing.T) {
	for typ, w := range wordings {
		if noticeKind(typ) == "other" {
			t.Errorf("%s has no kind", typ)
		}
		for _, m := range wordingField.FindAllStringSubmatch(w.text, -1) {
			if k := m[1]; strings.HasSuffix(k, "ID") && !noticeNamed[k] && !isNoticeType(k) {
				t.Errorf("%s: %s would be shown as a number", typ, k)
			}
		}
	}
	for _, ep := range []string{"mail", "mail_labels", "mailing_lists", "contacts", "contact_labels", "calendar", "notifications"} {
		if e, ok := syncer.Find(ep); !ok || e.Option != perms.Social || !slices.Contains(perms.Of(perms.Social), e.Scope) {
			t.Errorf("%s: %+v", ep, e)
		}
	}
}
