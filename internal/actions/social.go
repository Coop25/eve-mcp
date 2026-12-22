package actions

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
)

// Limits of EVE's API, and MaxAtOnce of ours: one request goes out for each.
const (
	MaxRecipients = 50
	MaxSubject    = 1000
	MaxMailText   = 10000
	MaxAtOnce     = 20
	MaxContacts   = 100

	scopeSendMail = "esi-mail.send_mail.v1"
	scopeSortMail = "esi-mail.organize_mail.v1"
	scopeContacts = "esi-characters.write_contacts.v1"
)

var _ = register(func() Body { return &SendMail{} }, func() Body { return &DeleteMail{} }, func() Body { return &MarkMail{} },
	func() Body { return &AddContacts{} }, func() Body { return &EditContacts{} }, func() Body { return &DeleteContacts{} }, func() Body { return &AnswerEvent{} })

// Mail is a mail to be written.
type Mail struct {
	To      []Target `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
}

func (m *Mail) check() error {
	if err := checkAll("recipients", m.To, MaxRecipients, Character, Corporation, Alliance, MailingList); err != nil {
		return err
	}
	if m.Subject == "" {
		return Problem("the mail needs a subject")
	}
	if err := checkText("the subject", m.Subject, MaxSubject, false); err != nil {
		return err
	}
	return checkText("the text", m.Text, MaxMailText, true)
}

func (m *Mail) lines() []Line {
	out := []Line{{Label: "To", Text: listed(m.To)}}
	if slices.ContainsFunc(m.To, func(t Target) bool { return t.Type != Character }) {
		out = append(out, Line{Label: "Careful", Text: "This goes to a whole group.", Warn: true})
	}
	return slices.Concat(out, []Line{{Label: "Subject", Text: m.Subject}}, codeLines("subject", m.Subject), textLines("Text", m.Text))
}

// split separates the characters' IDs from the groups.
func (m *Mail) split() (people []int64, groups []Target) {
	for _, t := range m.To {
		if t.Type == Character {
			people = append(people, t.ID)
		} else {
			groups = append(groups, t)
		}
	}
	return people, groups
}

// SendMail sends a mail.
type SendMail struct{ Mail }

func (*SendMail) Kind() Kind {
	return Kind{Name: "send_mail", Title: "Send a mail", Option: perms.ActSocial, Scope: scopeSendMail}
}

func (m *SendMail) Lines() []Line {
	return append(m.lines(), Line{Label: "Cost", Text: "None is agreed to. If a recipient charges for mail from strangers (CSPA), EVE refuses the mail."})
}

func (m *SendMail) Summary() string {
	return fmt.Sprintf("Mail to %s: “%s”", brief(m.To), security.Sanitize(m.Subject))
}

func (m *SendMail) requests(charID int64) []request {
	type recipient struct {
		ID   int64  `json:"recipient_id"`
		Type string `json:"recipient_type"`
	}
	var to []recipient
	for _, t := range m.To {
		to = append(to, recipient{t.ID, strings.ReplaceAll(t.Type, " ", "_")})
	}
	return []request{post(fmt.Sprintf("/characters/%d/mail", charID),
		map[string]any{"recipients": to, "subject": m.Subject, "body": m.Text, "approved_cost": 0})}
}

// KnownMail is a mail in the character's mailbox.
type KnownMail struct {
	ID      int64     `json:"id"`
	From    string    `json:"from"`
	Subject string    `json:"subject"`
	At      time.Time `json:"at"`
}

func checkMails(l []KnownMail) error {
	if len(l) == 0 || len(l) > MaxAtOnce {
		return problemf("between 1 and %d mails are possible at once, not %d", MaxAtOnce, len(l))
	}
	for _, m := range l {
		if err := known(m.ID, m.From, m.Subject); err != nil {
			return err
		}
	}
	return nil
}

func mailLine(l []KnownMail) Line {
	all := make([]string, len(l))
	for i, m := range l {
		all[i] = fmt.Sprintf("“%s” from %s, %s (EVE ID %d)", m.Subject, m.From, m.At.UTC().Format("2006-01-02 15:04"), m.ID)
	}
	return Line{Label: "Mails", Text: strings.Join(all, "\n")}
}

func mailsBrief(l []KnownMail) string {
	if len(l) == 1 {
		return fmt.Sprintf("mail “%s” from %s", l[0].Subject, l[0].From)
	}
	return fmt.Sprintf("%d mails", len(l))
}

// DeleteMail deletes mails.
type DeleteMail struct {
	Mails []KnownMail `json:"mails"`
}

func (*DeleteMail) Kind() Kind {
	return Kind{Name: "delete_mail", Title: "Delete mail", Option: perms.ActSocial, Scope: scopeSortMail}
}
func (m *DeleteMail) check() error    { return checkMails(m.Mails) }
func (m *DeleteMail) Lines() []Line   { return []Line{mailLine(m.Mails)} }
func (m *DeleteMail) Summary() string { return "Delete " + mailsBrief(m.Mails) }

func (m *DeleteMail) requests(charID int64) (out []request) {
	for _, l := range m.Mails {
		out = append(out, del("/characters/%d/mail/%d", charID, l.ID))
	}
	return out
}

// MailLabel is a label of the character's mailbox.
type MailLabel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// MarkMail changes whether mails are read, or which labels they have, or both.
type MarkMail struct {
	Mails  []KnownMail  `json:"mails"`
	Read   *bool        `json:"read"`
	Labels *[]MailLabel `json:"labels"` // afterwards, in place of those now
}

func (*MarkMail) Kind() Kind {
	return Kind{Name: "mark_mail", Title: "Mark mail", Option: perms.ActSocial, Scope: scopeSortMail}
}

func (m *MarkMail) check() error {
	if m.Read == nil && m.Labels == nil {
		return Problem("say whether the mails are read or which labels they get")
	}
	if m.Labels != nil {
		if len(*m.Labels) > 25 {
			return Problem("a mail can have at most 25 labels")
		}
		for _, l := range *m.Labels {
			if err := known(l.ID, l.Name); err != nil {
				return err
			}
		}
	}
	return checkMails(m.Mails)
}

func (m *MarkMail) Lines() []Line {
	out := []Line{mailLine(m.Mails)}
	if m.Read != nil {
		out = append(out, Line{Label: "Marked as", Text: map[bool]string{true: "read", false: "not read"}[*m.Read]})
	}
	if m.Labels != nil {
		names := []string{}
		for _, l := range *m.Labels {
			names = append(names, l.Name)
		}
		text := "None"
		if len(names) > 0 {
			text = strings.Join(names, "\n")
		}
		out = append(out, Line{Label: "Labels", Text: text}, Line{Label: "Careful", Text: "Any other labels these mails have now are taken off, such as Inbox.", Warn: true})
	}
	return out
}

func (m *MarkMail) Summary() string { return "Mark " + mailsBrief(m.Mails) }

func (m *MarkMail) requests(charID int64) (out []request) {
	b := map[string]any{}
	if m.Read != nil {
		b["read"] = *m.Read
	}
	if m.Labels != nil {
		ids := []int64{}
		for _, l := range *m.Labels {
			ids = append(ids, l.ID)
		}
		b["labels"] = ids
	}
	for _, l := range m.Mails {
		out = append(out, put(fmt.Sprintf("/characters/%d/mail/%d", charID, l.ID), b))
	}
	return out
}

// Contacts are what adding and editing contacts have in common.
type Contacts struct {
	Who      []Target `json:"who"`
	Standing float64  `json:"standing"`
	Watched  bool     `json:"watched"`
}

func (c *Contacts) check() error {
	if math.IsNaN(c.Standing) || c.Standing < -10 || c.Standing > 10 {
		return Problem("a standing is between -10 and 10")
	}
	if c.Watched && slices.ContainsFunc(c.Who, func(t Target) bool { return t.Type != Character }) {
		return Problem("only characters can be watched")
	}
	return checkContacts(c.Who, MaxContacts)
}

func checkContacts(l []Target, limit int) error {
	return checkAll("contacts", l, limit, Character, Corporation, Alliance, Faction)
}

func (c *Contacts) lines() []Line {
	return []Line{{Label: "Contacts", Text: listed(c.Who)}, {Label: "Standing", Text: number(c.Standing)}, {Label: "Watched", Text: yesNo(c.Watched)}}
}

func (c *Contacts) path(charID int64) string {
	return fmt.Sprintf("/characters/%d/contacts?standing=%s&watched=%t", charID, number(c.Standing), c.Watched)
}

func (c *Contacts) ids() (out []int64) {
	for _, t := range c.Who {
		out = append(out, t.ID)
	}
	return out
}

func number(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// AddContacts adds contacts.
type AddContacts struct{ Contacts }

func (*AddContacts) Kind() Kind {
	return Kind{Name: "add_contacts", Title: "Add contacts", Option: perms.ActSocial, Scope: scopeContacts}
}
func (c *AddContacts) Lines() []Line { return c.lines() }
func (c *AddContacts) Summary() string {
	return fmt.Sprintf("Add %s at %s", brief(c.Who), number(c.Standing))
}
func (c *AddContacts) requests(charID int64) []request {
	return []request{post(c.path(charID), c.ids())}
}

// EditContacts changes contacts.
type EditContacts struct{ Contacts }

func (*EditContacts) Kind() Kind {
	return Kind{Name: "edit_contacts", Title: "Change contacts", Option: perms.ActSocial, Scope: scopeContacts}
}
func (c *EditContacts) Lines() []Line {
	return append(c.lines(), Line{Label: "Careful", Text: "Labels these contacts have now may be taken off.", Warn: true})
}
func (c *EditContacts) Summary() string {
	return fmt.Sprintf("Change %s to %s", brief(c.Who), number(c.Standing))
}
func (c *EditContacts) requests(charID int64) []request {
	return []request{put(c.path(charID), c.ids())}
}

// DeleteContacts removes contacts.
type DeleteContacts struct {
	Who []Target `json:"who"`
}

func (*DeleteContacts) Kind() Kind {
	return Kind{Name: "delete_contacts", Title: "Delete contacts", Option: perms.ActSocial, Scope: scopeContacts}
}
func (c *DeleteContacts) check() error    { return checkContacts(c.Who, MaxAtOnce) }
func (c *DeleteContacts) Lines() []Line   { return []Line{{Label: "Contacts", Text: listed(c.Who)}} }
func (c *DeleteContacts) Summary() string { return "Delete " + brief(c.Who) }

func (c *DeleteContacts) requests(charID int64) (out []request) {
	for _, t := range c.Who {
		out = append(out, del("/characters/%d/contacts?contact_ids=%d", charID, t.ID))
	}
	return out
}

// AnswerEvent answers an invitation in the calendar.
type AnswerEvent struct {
	ID     int64     `json:"id"`
	Title  string    `json:"title"`
	Owner  string    `json:"owner"`
	At     time.Time `json:"at"`
	Answer string    `json:"answer"`
}

func (*AnswerEvent) Kind() Kind {
	return Kind{Name: "answer_event", Title: "Answer a calendar event", Option: perms.ActSocial, Scope: "esi-calendar.respond_calendar_events.v1"}
}

func (e *AnswerEvent) check() error {
	if !slices.Contains([]string{"accepted", "declined", "tentative"}, e.Answer) {
		return Problem("the answer can be accepted, declined or tentative")
	}
	return known(e.ID, e.Title, e.Owner)
}

func (e *AnswerEvent) Lines() []Line {
	return []Line{{Label: "Event", Text: fmt.Sprintf("%s (EVE ID %d)", orNone(e.Title), e.ID)}, {Label: "By", Text: e.Owner},
		{Label: "Starts", Text: e.At.UTC().Format("2006-01-02 15:04") + " UTC"}, {Label: "Answer", Text: e.Answer}}
}

func (e *AnswerEvent) Summary() string { return fmt.Sprintf("Answer “%s”: %s", e.Title, e.Answer) }

func (e *AnswerEvent) requests(charID int64) []request {
	return []request{put(fmt.Sprintf("/characters/%d/calendar/%d", charID, e.ID), map[string]any{"response": e.Answer})}
}
