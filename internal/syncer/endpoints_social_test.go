package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// mailbox is EVE's side of one character's mail.
type mailbox struct {
	mu     sync.Mutex
	mails  map[int64]*esidata.Mail
	status map[int64]int // of a mail's text, when not 200
	lists  int           // requests for headers
	bodies []int64
	header map[string]string
}

func (b *mailbox) put(from, to int64) {
	for id := from; id <= to; id++ {
		b.mails[id] = &esidata.Mail{ID: id, From: 90000001, Subject: fmt.Sprint("Mail ", id), Timestamp: t0.Add(time.Duration(id-10000) * time.Minute),
			Labels: []int64{1}, Recipients: []esidata.Recipient{{ID: 7, Type: "character"}}}
	}
}

func (b *mailbox) serve(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, v := range b.header {
		w.Header().Set(k, v)
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/characters/7/mail/"); ok {
		id, _ := strconv.ParseInt(rest, 10, 64)
		b.bodies = append(b.bodies, id)
		if s := b.status[id]; s != 0 {
			w.WriteHeader(s)
			return
		}
		_, _ = fmt.Fprintf(w, `{"body":"Text %d","from":90000001,"read":false,"subject":"x","timestamp":"2026-12-22T09:00:00Z"}`, id)
		return
	}
	b.lists++
	var out []*esidata.Mail
	last, _ := strconv.ParseInt(r.URL.Query().Get("last_mail_id"), 10, 64)
	for _, m := range b.mails {
		if last == 0 || m.ID < last {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *esidata.Mail) int { return int(b.ID - a.ID) })
	_ = json.NewEncoder(w).Encode(out[:min(50, len(out))])
}

func social(t *testing.T, endpoint string, h http.HandlerFunc) *fixture {
	f := setup(t)
	f.api(h)
	i := slices.IndexFunc(socialEndpoints, func(e Endpoint) bool { return e.Name == endpoint })
	f.w.endpoints = socialEndpoints[i : i+1]
	if err := f.st.UpsertCharacter(ctx, store.Character{ID: 7, Name: "Zed", Scopes: perms.Scopes([]string{perms.Social}), TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	f.options(perms.Social)
	return f
}

func newMailbox(t *testing.T) (*fixture, *mailbox) {
	b := &mailbox{mails: map[int64]*esidata.Mail{}, status: map[int64]int{}}
	return social(t, "mail", b.serve), b
}

// run fetches the endpoint and returns the requests for headers and texts.
func (b *mailbox) run(f *fixture, after time.Duration) (lists, bodies int) {
	f.t.Helper()
	b.lists, b.bodies = 0, nil
	f.advance(after)
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "mail"); err != nil {
		f.t.Fatal(err)
	}
	return b.lists, len(b.bodies)
}

func (f *fixture) mails() map[int64]esidata.StoredMail {
	f.t.Helper()
	l, err := f.st.Records(ctx, 7, "mail", time.Time{}, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[int64]esidata.StoredMail{}
	for _, r := range l {
		var m esidata.StoredMail
		if err := json.Unmarshal(r.Body, &m); err != nil || m.ID != r.ID || !m.Timestamp.Equal(r.At) {
			f.t.Fatalf("%s: %v", r.Body, err)
		}
		out[m.ID] = m
	}
	return out
}

func TestMail_FirstTimeThenOnlyNews(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1400)
	if lists, bodies := b.run(f, 0); lists != mailWalkPages || bodies != mailBodies {
		t.Errorf("first: %d pages, %d texts", lists, bodies)
	}
	got := f.mails()
	if len(got) != 300 || got[1400].Body == nil || *got[1400].Body != "Text 1400" || got[1351].Body == nil || got[1350].Body != nil {
		t.Fatalf("%d mails, newest %+v", len(got), got[1400])
	}
	if lists, bodies := b.run(f, 10*time.Minute); lists != 1 || bodies != mailBodies || slices.Max(b.bodies) != 1350 {
		t.Errorf("nothing new: %d pages, %d texts", lists, bodies)
	}
	b.put(1401, 1520) // more than two pages of news
	if lists, _ := b.run(f, 10*time.Minute); lists != 4 {
		t.Errorf("%d pages until the known ones", lists)
	}
	if got := f.mails(); len(got) != 420 || got[1401].Subject != "Mail 1401" {
		t.Errorf("%d mails", len(got))
	}
}

func TestMail_ChangesKeepTheText(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1120)
	b.run(f, 0)
	b.mails[1120].IsRead, b.mails[1120].Labels = true, []int64{8, 1}
	b.mails[1010].IsRead = true // on the third page
	b.run(f, 10*time.Minute)
	got := f.mails()
	if m := got[1120]; !m.IsRead || !slices.Equal(m.Labels, []int64{1, 8}) || m.Body == nil || *m.Body != "Text 1120" {
		t.Errorf("%+v", m)
	}
	b.run(f, time.Hour)
	if m := f.mails()[1010]; !m.IsRead {
		t.Errorf("an older mail's state is never updated: %+v", m)
	}
}

func TestMail_DeletedInGameIsKeptAndMarked(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1060)
	b.run(f, 0)
	delete(b.mails, 1055)
	delete(b.mails, 1001) // the oldest: behind it comes only an empty page
	b.run(f, time.Hour)
	got := f.mails()
	if len(got) != 60 || !got[1055].Gone || *got[1055].Body != "Text 1055" || !got[1001].Gone || got[1054].Gone {
		t.Errorf("%d mails, %+v %+v", len(got), got[1055], got[1001])
	}
	b.put(1055, 1055) // back from the trash
	b.run(f, time.Hour)
	if m := f.mails()[1055]; m.Gone || m.Body == nil {
		t.Errorf("%+v", m)
	}
}

func TestMail_OneTextFailing(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1005)
	b.status = map[int64]int{1002: 404, 1003: 403, 1004: 502}
	b.run(f, 0)
	got := f.mails()
	if got[1001].Body == nil || got[1005].Body == nil || !got[1002].NoBody || !got[1003].NoBody || got[1004].NoBody || got[1004].Body != nil {
		t.Errorf("%+v", got)
	}
	b.status = nil
	if _, bodies := b.run(f, 10*time.Minute); bodies != 1 || b.bodies[0] != 1004 {
		t.Errorf("asked again for %v", b.bodies)
	}
}

func TestMail_StopsWhenLimited(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1005)
	b.header = map[string]string{"X-Ratelimit-Group": "char-social", "X-Ratelimit-Limit": "600/15m", "X-Ratelimit-Remaining": "20"}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "mail"); !errors.Is(err, ErrPaused) {
		t.Errorf("%v", err)
	}
	if b.lists != 1 || len(b.bodies) != 0 {
		t.Errorf("%d pages, %d texts", b.lists, len(b.bodies))
	}
}

func TestMail_TurnedOff(t *testing.T) {
	f, b := newMailbox(t)
	b.put(1001, 1005)
	b.run(f, 0)
	f.options()
	if n := len(f.mails()); n != 0 {
		t.Errorf("%d mails left", n)
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "mail"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("%v", err)
	}
}

func TestCalendar_DetailsOnceUntilChanged(t *testing.T) {
	response, title, details := "not_responded", "Fleet", 0
	f := social(t, "calendar", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/characters/7/calendar":
			_, _ = fmt.Fprintf(w, `[{"event_id":5,"event_date":"2026-12-24T19:00:00Z","event_response":%q,"importance":1,"title":%q},
				{"event_id":6,"event_date":"2026-12-25T19:00:00Z","event_response":"accepted","importance":0,"title":"Gone"},
				{"event_id":9,"event_date":"2027-06-01T19:00:00Z","event_response":"accepted","importance":0,"title":"Far"}]`, response, title)
		case "/characters/7/calendar/5":
			details++
			_, _ = w.Write([]byte(`{"event_id":5,"date":"2026-12-24T19:00:00Z","duration":90,"importance":1,"owner_id":98000001,"owner_name":"Corp","owner_type":"corporation","response":"Undecided","text":"Come <b>all</b>","title":"Fleet"}`))
		default:
			w.WriteHeader(404)
		}
	})
	get := func() []esidata.StoredEvent {
		t.Helper()
		f.advance(10 * time.Minute)
		if err := f.w.EnsureFresh(ctx, f.sp, 7, "calendar"); err != nil {
			t.Fatal(err)
		}
		var out []esidata.StoredEvent
		if _, err := f.st.Document(ctx, 7, "calendar", &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := get()
	if len(got) != 2 || got[0].Detail == nil || got[0].Detail.Minutes != 90 || got[0].Detail.OwnerName != "Corp" || got[1].Detail != nil {
		t.Fatalf("%+v", got)
	}
	response = "accepted"
	if got := get(); got[0].Response != "accepted" || got[0].Detail == nil || details != 1 {
		t.Errorf("%+v, details asked %d times", got[0], details)
	}
	title = "Fleet moved"
	if get(); details != 2 {
		t.Errorf("details asked %d times", details)
	}
}

func TestCalendar_SecondPage(t *testing.T) {
	f := social(t, "calendar", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/characters/7/calendar" {
			w.WriteHeader(404)
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("from_event"))
		var l []string
		for id := from + 1; id <= min(from+50, 70); id++ {
			l = append(l, fmt.Sprintf(`{"event_id":%d,"event_date":"2026-12-24T19:00:00Z","title":"x"}`, id))
		}
		_, _ = w.Write([]byte("[" + strings.Join(l, ",") + "]"))
	})
	f.tick()
	var out []esidata.StoredEvent
	if _, err := f.st.Document(ctx, 7, "calendar", &out); err != nil || len(out) != 70 || out[69].ID != 70 {
		t.Errorf("%d events, %v", len(out), err)
	}
}

func TestNotifications_KeptAndUpdated(t *testing.T) {
	body := `[{"notification_id":100000000001,"type":"CorpAppNewMsg","sender_id":90000001,"sender_type":"character","timestamp":"2026-12-22T10:00:00Z","text":"charID: 90000001\n"}]`
	n := 0
	f := social(t, "notifications", func(w http.ResponseWriter, r *http.Request) { n++; _, _ = w.Write([]byte(body)) })
	f.tick()
	f.advance(29 * time.Minute)
	f.tick()
	if n != 1 {
		t.Errorf("%d requests in 29 minutes; ESI allows few", n)
	}
	body = strings.Replace(body, `"text"`, `"is_read":true,"text"`, 1)
	f.advance(2 * time.Minute)
	f.tick()
	body = `[]`
	f.advance(31 * time.Minute)
	f.tick()
	l, err := f.st.Records(ctx, 7, "notification", time.Time{}, 0)
	var got esidata.Notification
	if err != nil || len(l) != 1 || json.Unmarshal(l[0].Body, &got) != nil || !got.IsRead || got.Text != "charID: 90000001\n" || n != 3 {
		t.Errorf("%+v %v after %d requests", l, err, n)
	}
}

func TestSocialDocuments(t *testing.T) {
	for endpoint, c := range map[string]struct {
		path, body string
		out        any
		want       string
	}{
		"mail_labels":    {"/characters/7/mail/labels", `{"total_unread_count":5,"labels":[{"color":"#660066","label_id":4611686018427387904,"name":"PINK","unread_count":4}]}`, new(esidata.MailLabels), "&{5 [{4611686018427387904 PINK 4}]}"},
		"mailing_lists":  {"/characters/7/mail/lists", `[{"mailing_list_id":145000001,"name":"test_list"}]`, new([]esidata.MailingList), "&[{145000001 test_list}]"},
		"contacts":       {"/characters/7/contacts", `[{"contact_id":90000001,"contact_type":"character","standing":-9.9,"label_ids":[4611686018427387904],"is_watched":true}]`, new([]esidata.Contact), "&[{90000001 character -9.9 [4611686018427387904] true <nil>}]"},
		"contact_labels": {"/characters/7/contacts/labels", `[{"label_id":4611686018427387904,"label_name":"Friends"}]`, new([]esidata.ContactLabel), "&[{4611686018427387904 Friends}]"},
	} {
		f := social(t, endpoint, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != c.path {
				t.Errorf("%s asked for %s", endpoint, r.URL)
			}
			_, _ = w.Write([]byte(c.body))
		})
		f.tick()
		if _, err := f.st.Document(ctx, 7, endpoint, c.out); err != nil || fmt.Sprint(c.out) != c.want {
			t.Errorf("%s: %v %v", endpoint, c.out, err)
		}
	}
}
