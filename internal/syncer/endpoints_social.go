package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	scopeMail     = "esi-mail.read_mail.v1"
	scopeContacts = "esi-characters.read_contacts.v1"

	// Headers come in pages of 50. The first time, and once per mailWalkEvery to
	// notice what was read, sorted or deleted, it is mailWalkPages of them.
	// Otherwise only until a page has nothing new.
	mailWalkPages = 6
	mailWalkEvery = time.Hour
	mailMaxPages  = 20
	// mailBodies are fetched in one run, of the newest mails without one.
	mailBodies = 50
	// mailSearched is how many of the newest mails are looked through for that.
	mailSearched  = 1000
	socialAtOnce  = 4
	calendarAhead = 60 * 24 * time.Hour
	calendarPages = 2 // of 50 events
	detailLife    = 24 * time.Hour
	detailsAtOnce = 50 // in one run
)

// socialEndpoints are mail, contacts, calendar and notifications.
var socialEndpoints = []Endpoint{
	{Name: "mail", Label: "Mail", Group: GroupSocial, Option: perms.Social, Scope: scopeMail, Every: 15 * time.Minute,
		Kinds: []string{"mail"}, Fetch: fetchMail},
	{Name: "mail_labels", Label: "Mail labels", Group: GroupSocial, Option: perms.Social, Scope: scopeMail, Every: time.Hour,
		Fetch: doc[esidata.MailLabels]("/characters/%d/mail/labels")},
	{Name: "mailing_lists", Label: "Mailing lists", Group: GroupSocial, Option: perms.Social, Scope: scopeMail, Every: 6 * time.Hour,
		Fetch: doc[[]esidata.MailingList]("/characters/%d/mail/lists")},
	{Name: "contacts", Label: "Contacts", Group: GroupSocial, Option: perms.Social, Scope: scopeContacts, Every: time.Hour,
		Fetch: pagedDoc[esidata.Contact]("/characters/%d/contacts")},
	{Name: "contact_labels", Label: "Contact labels", Group: GroupSocial, Option: perms.Social, Scope: scopeContacts, Every: 6 * time.Hour,
		Fetch: doc[[]esidata.ContactLabel]("/characters/%d/contacts/labels")},
	{Name: "calendar", Label: "Calendar", Group: GroupSocial, Option: perms.Social, Scope: "esi-calendar.read_calendar_events.v1", Every: 30 * time.Minute,
		Fetch: fetchCalendar},
	// ESI allows only about seven of these requests in 15 minutes.
	{Name: "notifications", Label: "Notifications", Group: GroupSocial, Option: perms.Social, Scope: "esi-characters.read_notifications.v1", Every: 30 * time.Minute,
		Kinds: []string{"notification"},
		Fetch: history("/characters/%d/notifications", "notification", func(n esidata.Notification) (int64, time.Time) { return n.ID, n.Timestamp })},
}

func fetchMail(ctx context.Context, f *Fetch) (esi.Meta, error) {
	var state esidata.MailState
	_, err := f.Store.Document(ctx, f.Char.ID, f.ep.Name, &state)
	first := errors.Is(err, store.ErrNotFound)
	if err != nil && !first {
		return esi.Meta{}, err
	}
	walk := first || f.Now.Sub(state.WalkedAt) >= mailWalkEvery

	var meta esi.Meta
	var changed []store.Record
	below := int64(math.MaxInt64)
	for page := 1; ; page++ {
		path := fmt.Sprintf("/characters/%d/mail", f.Char.ID)
		if page > 1 {
			path += fmt.Sprintf("?last_mail_id=%d", below)
		}
		var list []esidata.Mail
		m, err := f.Get(ctx, path, &list)
		if err != nil {
			return m, err
		}
		if page == 1 {
			meta = m
			meta.ETag = ""
		}
		none := len(list) == 0
		list = slices.DeleteFunc(list, func(h esidata.Mail) bool { return h.ID <= 0 || h.Timestamp.IsZero() })
		if len(list) == 0 && !none { // unusable, and not the same as no mail
			break
		}
		news, err := compareMail(ctx, f, list, below)
		if err != nil {
			return meta, err
		}
		changed = append(changed, news...)
		more := walk && page < mailWalkPages || !first && len(news) > 0 && page < mailMaxPages
		if len(list) == 0 || !more {
			break
		}
		below = slices.MinFunc(list, func(a, b esidata.Mail) int { return int(a.ID - b.ID) }).ID
	}
	// All at once: a page stored by itself would look known the next time, and
	// what is missing behind it would never be asked for.
	if err := f.Record(ctx, "mail", changed); err != nil {
		return meta, err
	}
	if walk {
		state.WalkedAt = f.Now
	}
	if err := f.Put(ctx, state); err != nil {
		return meta, err
	}
	return meta, fetchMailBodies(ctx, f)
}

// compareMail returns the records that a page of headers changes. The page has
// every mail from its lowest ID up to below; an empty one means there is none.
func compareMail(ctx context.Context, f *Fetch, page []esidata.Mail, below int64) ([]store.Record, error) {
	var lowest int64
	var oldest time.Time
	for i, h := range page {
		if i == 0 || h.ID < lowest {
			lowest = h.ID
		}
		if i == 0 || h.Timestamp.Before(oldest) {
			oldest = h.Timestamp
		}
	}
	records, err := f.Store.Records(ctx, f.Char.ID, "mail", oldest, 0)
	if err != nil {
		return nil, err
	}
	have := map[int64]store.Record{}
	for _, r := range records {
		have[r.ID] = r
	}
	var out []store.Record
	put := func(m esidata.StoredMail) error {
		b, err := json.Marshal(m)
		if err == nil && !bytes.Equal(b, have[m.ID].Body) {
			out = append(out, store.Record{ID: m.ID, At: m.Timestamp, Body: b})
		}
		return err
	}
	listed := map[int64]bool{}
	for _, h := range page {
		listed[h.ID] = true
		var m esidata.StoredMail
		if r, ok := have[h.ID]; ok {
			if err := json.Unmarshal(r.Body, &m); err != nil {
				return nil, err
			}
		}
		slices.Sort(h.Labels)
		m.Mail, m.Gone = h, false
		if err := put(m); err != nil {
			return nil, err
		}
	}
	for id, r := range have {
		if listed[id] || id < lowest || id >= below {
			continue
		}
		var m esidata.StoredMail
		if err := json.Unmarshal(r.Body, &m); err != nil {
			return nil, err
		}
		m.Gone = true
		if err := put(m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fetchMailBodies gets the text of the newest mails that have none yet. Each is
// stored right away, so that a run that is cut short was not for nothing.
func fetchMailBodies(ctx context.Context, f *Fetch) error {
	records, err := f.Store.Records(ctx, f.Char.ID, "mail", time.Time{}, mailSearched)
	if err != nil {
		return err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(socialAtOnce)
	n := 0
	for _, r := range records {
		var m esidata.StoredMail
		if err := json.Unmarshal(r.Body, &m); err != nil {
			return errors.Join(err, g.Wait())
		}
		if m.Body != nil || m.NoBody || m.Gone {
			continue
		}
		if n++; n > mailBodies {
			break
		}
		g.Go(func() error {
			var b esidata.MailBody
			_, err := f.Get(gctx, fmt.Sprintf("/characters/%d/mail/%d", f.Char.ID, m.ID), &b)
			switch skip, never := itemFailed(err); {
			case never:
				m.NoBody = true
			case skip:
				return nil
			case err != nil:
				return err
			default:
				m.Body = &b.Body
			}
			body, err := json.Marshal(m)
			if err != nil {
				return err
			}
			return f.Record(gctx, "mail", []store.Record{{ID: m.ID, At: m.Timestamp, Body: body}})
		})
	}
	return g.Wait()
}

// itemFailed tells whether an error is only about the one thing asked for, and
// whether asking again is no use.
func itemFailed(err error) (skip, never bool) {
	var se *esi.StatusError
	if !errors.As(err, &se) {
		return false, false
	}
	never = se.Status == http.StatusForbidden || se.Status == http.StatusNotFound
	return never || se.Status >= 500, never
}

func fetchCalendar(ctx context.Context, f *Fetch) (esi.Meta, error) {
	var old []esidata.StoredEvent
	if _, err := f.Store.Document(ctx, f.Char.ID, f.ep.Name, &old); err != nil && !errors.Is(err, store.ErrNotFound) {
		return esi.Meta{}, err
	}
	var meta esi.Meta
	events := []esidata.StoredEvent{}
	for page := 1; page <= calendarPages; page++ {
		path := fmt.Sprintf("/characters/%d/calendar", f.Char.ID)
		if page > 1 {
			path += fmt.Sprintf("?from_event=%d", events[len(events)-1].ID)
		}
		var list []esidata.CalendarEvent
		m, err := f.Get(ctx, path, &list)
		if err != nil {
			return m, err
		}
		if page == 1 {
			meta = m
			meta.ETag = ""
		}
		full := len(list) >= 50
		for _, e := range list {
			known := slices.ContainsFunc(events, func(k esidata.StoredEvent) bool { return k.ID == e.ID })
			if e.ID <= 0 || known || e.Date.After(f.Now.Add(calendarAhead)) {
				full = full && e.ID > 0 && known
				continue
			}
			events = append(events, esidata.StoredEvent{CalendarEvent: e})
		}
		if !full {
			break
		}
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(socialAtOnce)
	asked := 0
	for i := range events {
		e := &events[i]
		if j := slices.IndexFunc(old, func(o esidata.StoredEvent) bool { return o.ID == e.ID }); j >= 0 {
			o := old[j]
			e.Detail, e.DetailAt = o.Detail, o.DetailAt
			if o.Title == e.Title && o.Date.Equal(e.Date) && o.Importance == e.Importance && f.Now.Sub(o.DetailAt) < detailLife {
				continue
			}
		}
		if asked++; asked > detailsAtOnce {
			continue
		}
		g.Go(func() error {
			var d esidata.CalendarDetail
			_, err := f.Get(gctx, fmt.Sprintf("/characters/%d/calendar/%d", f.Char.ID, e.ID), &d)
			switch skip, never := itemFailed(err); {
			case never:
				e.DetailAt = f.Now // not again before tomorrow
			case skip:
			case err != nil:
				return err
			default:
				e.Detail, e.DetailAt = &d, f.Now
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return meta, err
	}
	return meta, f.Put(ctx, events)
}
