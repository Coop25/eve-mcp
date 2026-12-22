package store

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestFindAudit(t *testing.T) {
	s := newShared(t)
	for i, id := range []string{"anna", "bert"} {
		if err := s.AddUser(ctx, UserRow{ID: id, Name: id, DiscordID: fmt.Sprint(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for i, e := range []AuditEntry{
		{UserID: "anna", Listener: "public", Tool: "can_fly", Outcome: "ok", SourceIP: "192.0.2.1", Args: "Rifter"},
		{UserID: "anna", Listener: "public", Tool: "can_fly", Outcome: "tool_error", SourceIP: "192.0.2.10", Args: "192.0.2.77"},
		{UserID: "bert", Listener: "panel", Tool: "(panel_login)", Outcome: "requested", SourceIP: "198.51.100.1"},
		{UserID: "bert", Listener: "panel", Tool: "(panel_login)", Outcome: "denied_stopped", SourceIP: "198.51.100.1"},
		{Listener: "public", Outcome: "banned_country", SourceIP: "2001:db8:1:2::5"},
		{UserID: "gone", Listener: "public", Outcome: "http_400", SourceIP: "203.0.113.1"},
		{Listener: "local", Tool: "(local_door_opened)", Outcome: "ok"},
	} {
		e.At = day.Add(time.Duration(i) * time.Hour)
		if err := s.AddAudit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		f    AuditFilter
		want []int // hours, newest first
	}{
		"everything":                  {AuditFilter{}, []int{6, 5, 4, 3, 2, 1, 0}},
		"one person":                  {AuditFilter{UserID: "anna"}, []int{1, 0}},
		"nobody known":                {AuditFilter{Who: AuditNobody}, []int{6, 4}},
		"removed":                     {AuditFilter{Who: AuditRemoved}, []int{5}},
		"calls":                       {AuditFilter{Kind: AuditCalls}, []int{5, 4, 1, 0}},
		"actions":                     {AuditFilter{Kind: AuditActions}, []int{6, 3, 2}},
		"refused":                     {AuditFilter{Kind: AuditRefused}, []int{4, 3}},
		"failed":                      {AuditFilter{Kind: AuditFailed}, []int{5, 1}},
		"an address":                  {AuditFilter{Source: "198.51.100.1"}, []int{3, 2}},
		"start of an address":         {AuditFilter{Source: "192.0.2."}, []int{1, 0}},
		"a banned network":            {AuditFilter{Source: "2001:db8:1:2::/64"}, []int{4}},
		"no wildcards":                {AuditFilter{Source: "%"}, nil},
		"since":                       {AuditFilter{Since: day.Add(5 * time.Hour)}, []int{6, 5}},
		"together":                    {AuditFilter{UserID: "anna", Kind: AuditFailed, Since: day}, []int{1}},
		"text only in what was asked": {AuditFilter{Source: "192.0.2.77"}, nil},
	} {
		rows, err := s.FindAudit(ctx, c.f, 100, 0)
		var got []int
		for _, r := range rows {
			got = append(got, int(r.At.Sub(day)/time.Hour))
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v (%v)", name, got, c.want, err)
		}
	}
	if rows, _ := s.FindAudit(ctx, AuditFilter{}, 2, 3); len(rows) != 2 || rows[0].Outcome != "denied_stopped" {
		t.Errorf("second page %+v", rows)
	}
	if _, err := s.FindAudit(ctx, AuditFilter{Kind: "x"}, 1, 0); err == nil {
		t.Error("an unknown kind is ignored")
	}
}
