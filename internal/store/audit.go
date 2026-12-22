package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// AuditEntry is one MCP call or sensitive panel action. Args are kept, results never are (SEC-16).
type AuditEntry struct {
	At                                         time.Time
	UserID                                     string // "" while nobody was identified
	Listener, SourceIP, Country, Tool, Outcome string
	Args                                       string
	ResponseBytes                              int
}

// AddAudit appends one entry. What a user asked for is left out once they are
// removed, such as during the call.
func (s *Shared) AddAudit(ctx context.Context, e AuditEntry) error {
	_, err := s.exec(ctx, `INSERT INTO audit_log (at, user_id, listener, source_ip, country, tool, outcome, args, response_bytes)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, CASE WHEN ?2 = '' OR EXISTS (SELECT 1 FROM users WHERE id = ?2) THEN ?8 ELSE '' END, ?9)`,
		toMillis(e.At), e.UserID, e.Listener, e.SourceIP, e.Country, e.Tool, e.Outcome, e.Args, e.ResponseBytes)
	return err
}

// RecentAudit returns the newest entries, newest first.
func (s *Shared) RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	return s.auditRows(ctx, "ORDER BY id DESC LIMIT ?", limit)
}

// RecentAuditOf returns one user's newest MCP calls, newest first.
func (s *Shared) RecentAuditOf(ctx context.Context, userID string, limit, skip int) ([]AuditEntry, error) {
	return s.auditRows(ctx, "WHERE user_id = ? AND listener = 'public' ORDER BY id DESC LIMIT ? OFFSET ?", userID, limit, skip)
}

// What AuditFilter.Who and Kind can be, "" for all.
const (
	AuditNobody  = "nobody"  // nobody was identified
	AuditRemoved = "removed" // users who are gone

	AuditCalls   = "calls"   // over MCP
	AuditActions = "actions" // on the panel
	AuditRefused = "refused"
	AuditFailed  = "failed"
)

// AuditFilter picks entries for the admin. What was asked is not among the
// fields, and must not be: whether something is found would give away what
// the admin is not shown.
type AuditFilter struct {
	UserID, Who, Kind string
	Source            string // an address, the start of one, or a banned network
	Since             time.Time
}

var auditKinds = map[string]string{
	AuditCalls:   "listener = 'public'",
	AuditActions: "listener IN ('panel', 'local') AND tool <> ''",
	AuditRefused: "(outcome GLOB 'denied_*' OR outcome GLOB 'banned_*')",
	AuditFailed:  "(outcome IN ('error', 'tool_error', 'timeout', 'rejected', 'unfinished') OR outcome GLOB 'http_*')",
}

// FindAudit returns the newest entries f picks, newest first, after skip
// others. Changes to members' characters are never among them: they would tell
// how many there are.
func (s *Shared) FindAudit(ctx context.Context, f AuditFilter, limit, skip int) ([]AuditEntry, error) {
	where, args := []string{`(tool NOT IN ('(character_added)', '(character_removed)')
		OR user_id IN (SELECT id FROM users WHERE admin = 1))`}, []any{}
	add := func(cond string, a ...any) { where, args = append(where, cond), append(args, a...) }
	if f.UserID != "" {
		add("user_id = ?", f.UserID)
	}
	switch f.Who {
	case "":
	case AuditNobody:
		add("user_id = ''")
	case AuditRemoved:
		add("user_id <> '' AND user_id NOT IN (SELECT id FROM users)")
	default:
		return nil, errors.New("store: no such group of users")
	}
	if f.Kind != "" {
		cond, ok := auditKinds[f.Kind]
		if !ok {
			return nil, errors.New("store: no such kind of entry")
		}
		add(cond)
	}
	if f.Source != "" {
		start := f.Source
		if network, ok := strings.CutSuffix(start, "::/64"); ok {
			start = network + ":"
		}
		add("substr(source_ip, 1, length(?)) = ?", start, start)
	}
	if !f.Since.IsZero() {
		add("at >= ?", toMillis(f.Since))
	}
	return s.auditRows(ctx, "WHERE "+strings.Join(where, " AND ")+" ORDER BY id DESC LIMIT ? OFFSET ?", append(args, limit, skip)...)
}

func (s *Shared) auditRows(ctx context.Context, where string, args ...any) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, user_id, listener, source_ip, country, tool, outcome, args, response_bytes
		FROM audit_log `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.UserID, &e.Listener, &e.SourceIP, &e.Country, &e.Tool, &e.Outcome, &e.Args, &e.ResponseBytes); err != nil {
			return nil, err
		}
		e.At = fromMillis(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneAudit deletes entries from before cutoff.
func (s *Shared) PruneAudit(ctx context.Context, cutoff time.Time) error {
	_, err := s.exec(ctx, "DELETE FROM audit_log WHERE at < ?", toMillis(cutoff))
	return err
}
