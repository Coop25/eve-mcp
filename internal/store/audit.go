package store

import (
	"context"
	"time"
)

// AuditEntry is one MCP call or sensitive panel action. Args are kept, results never are (SEC-16).
type AuditEntry struct {
	At                                                     time.Time
	Listener, AccessName, SourceIP, Country, Tool, Outcome string
	Args                                                   string
	ResponseBytes                                          int
}

// AddAudit appends one entry.
func (s *Store) AddAudit(ctx context.Context, e AuditEntry) error {
	_, err := s.exec(ctx, `INSERT INTO audit_log (at, listener, access_name, source_ip, country, tool, outcome, args, response_bytes)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		toMillis(e.At), e.Listener, e.AccessName, e.SourceIP, e.Country, e.Tool, e.Outcome, e.Args, e.ResponseBytes)
	return err
}

// RecentAudit returns the newest entries, newest first.
func (s *Store) RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, listener, access_name, source_ip, country, tool, outcome, args, response_bytes
		FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.Listener, &e.AccessName, &e.SourceIP, &e.Country, &e.Tool, &e.Outcome, &e.Args, &e.ResponseBytes); err != nil {
			return nil, err
		}
		e.At = fromMillis(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneAudit deletes entries from before cutoff.
func (s *Store) PruneAudit(ctx context.Context, cutoff time.Time) error {
	_, err := s.exec(ctx, "DELETE FROM audit_log WHERE at < ?", toMillis(cutoff))
	return err
}

// AddSetting creates a setting; added is false when the key already existed.
func (s *Store) AddSetting(ctx context.Context, key, value string) (added bool, err error) {
	n, err := s.exec(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING", key, value)
	return n > 0, err
}
