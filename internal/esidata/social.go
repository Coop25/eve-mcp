// Package esidata has the shapes of what ESI sends, as they are stored.
package esidata

import "time"

// Mail is a mail as the list of headers has it.
type Mail struct {
	ID         int64       `json:"mail_id"`
	From       int64       `json:"from"` // a character, but also a mailing list
	Subject    string      `json:"subject"`
	Timestamp  time.Time   `json:"timestamp"`
	IsRead     bool        `json:"is_read"`
	Labels     []int64     `json:"labels,omitempty"`
	Recipients []Recipient `json:"recipients,omitempty"`
}

// Recipient is whom a mail went to. Type is alliance, character, corporation
// or mailing_list.
type Recipient struct {
	ID   int64  `json:"recipient_id"`
	Type string `json:"recipient_type"`
}

// MailList is the Recipient.Type of mailing lists.
const MailList = "mailing_list"

// MailBody is the part of a single mail that the headers lack.
type MailBody struct {
	Body string `json:"body"`
}

// StoredMail is a record of the kind "mail".
type StoredMail struct {
	Mail
	Body   *string `json:"body,omitempty"`    // nil until fetched
	NoBody bool    `json:"no_body,omitempty"` // EVE refused to give it
	Gone   bool    `json:"gone,omitempty"`    // EVE lists it no longer
}

// MailState is the document "mail".
type MailState struct {
	WalkedAt time.Time `json:"walked_at"` // when more than the newest were last compared
}

// MailLabels is the document "mail_labels".
type MailLabels struct {
	TotalUnread int64 `json:"total_unread_count"`
	Labels      []struct {
		ID     int64  `json:"label_id"`
		Name   string `json:"name"`
		Unread int64  `json:"unread_count"`
	} `json:"labels"`
}

// MailingList is an entry of the document "mailing_lists".
type MailingList struct {
	ID   int64  `json:"mailing_list_id"`
	Name string `json:"name"`
}

// Contact is an entry of the document "contacts". Type is character,
// corporation, alliance or faction.
type Contact struct {
	ID        int64   `json:"contact_id"`
	Type      string  `json:"contact_type"`
	Standing  float64 `json:"standing"`
	LabelIDs  []int64 `json:"label_ids,omitempty"`
	IsWatched bool    `json:"is_watched,omitempty"`
	IsBlocked *bool   `json:"is_blocked,omitempty"` // nil when EVE does not say
}

// ContactLabel is an entry of the document "contact_labels".
type ContactLabel struct {
	ID   int64  `json:"label_id"`
	Name string `json:"label_name"`
}

// CalendarEvent is an event as the calendar lists it.
type CalendarEvent struct {
	ID         int64     `json:"event_id"`
	Date       time.Time `json:"event_date"`
	Title      string    `json:"title"`
	Importance int64     `json:"importance"`
	Response   string    `json:"event_response"` // declined, not_responded, accepted or tentative
}

// CalendarDetail is the rest of an event.
type CalendarDetail struct {
	Minutes   int64  `json:"duration"`
	OwnerName string `json:"owner_name"`
	OwnerType string `json:"owner_type"` // eve_server, corporation, faction, character or alliance
	Text      string `json:"text"`
}

// StoredEvent is an entry of the document "calendar".
type StoredEvent struct {
	CalendarEvent
	Detail   *CalendarDetail `json:"detail,omitempty"`
	DetailAt time.Time       `json:"detail_at,omitzero"`
}

// Notification is a record of the kind "notification". Text is YAML.
type Notification struct {
	ID         int64     `json:"notification_id"`
	Type       string    `json:"type"`
	SenderID   int64     `json:"sender_id"`
	SenderType string    `json:"sender_type"` // character, corporation, alliance, faction or other
	Timestamp  time.Time `json:"timestamp"`
	IsRead     bool      `json:"is_read,omitempty"`
	Text       string    `json:"text,omitempty"`
}
