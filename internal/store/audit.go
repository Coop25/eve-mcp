package store

import (
	"context"
	"time"
)

// AuditEntry is one MCP call or sensitive panel action. Args are kept, results never are (SEC-16).
type AuditEntry struct {
	At                                                     time.Time
	UserID                                                 string // "" while nobody was identified
	Listener, AccessName, SourceIP, Country, Tool, Outcome string
	Args                                                   string
	ResponseBytes                                          int
}

// AddAudit appends one entry. What a user asked for is left out once they are
// removed, such as during the call.
func (s *Shared) AddAudit(ctx context.Context, e AuditEntry) error {
	_, err := s.exec(ctx, `INSERT INTO audit_log (at, user_id, listener, access_name, source_ip, country, tool, outcome, args, response_bytes)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, CASE WHEN ?2 = '' OR EXISTS (SELECT 1 FROM users WHERE id = ?2) THEN ?9 ELSE '' END, ?10)`,
		toMillis(e.At), e.UserID, e.Listener, e.AccessName, e.SourceIP, e.Country, e.Tool, e.Outcome, e.Args, e.ResponseBytes)
	return err
}

// RecentAudit returns the newest entries, newest first.
func (s *Shared) RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	return s.auditRows(ctx, "ORDER BY id DESC LIMIT ?", limit)
}

// RecentAuditOf returns one user's newest MCP calls, newest first.
func (s *Shared) RecentAuditOf(ctx context.Context, userID string, limit int) ([]AuditEntry, error) {
	return s.auditRows(ctx, "WHERE user_id = ? AND listener = 'public' ORDER BY id DESC LIMIT ?", userID, limit)
}

func (s *Shared) auditRows(ctx context.Context, where string, args ...any) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, user_id, listener, access_name, source_ip, country, tool, outcome, args, response_bytes
		FROM audit_log `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.UserID, &e.Listener, &e.AccessName, &e.SourceIP, &e.Country, &e.Tool, &e.Outcome, &e.Args, &e.ResponseBytes); err != nil {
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
