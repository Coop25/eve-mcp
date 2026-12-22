package store

import (
	"context"
	"time"
)

// Ban is one address the public listener refuses.
type Ban struct {
	Addr, Reason, Country string
	At                    time.Time
}

// AddBan stores a ban; added is false when the address was already banned.
func (s *Store) AddBan(ctx context.Context, b Ban) (added bool, err error) {
	n, err := s.exec(ctx, "INSERT INTO bans (addr, reason, country, at) VALUES (?, ?, ?, ?) ON CONFLICT (addr) DO NOTHING",
		b.Addr, b.Reason, b.Country, toMillis(b.At))
	return n > 0, err
}

// IsBanned reports whether addr is banned.
func (s *Store) IsBanned(ctx context.Context, addr string) (banned bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM bans WHERE addr = ?)", addr).Scan(&banned)
	return banned, err
}

// ListBans returns the newest bans, newest first.
func (s *Store) ListBans(ctx context.Context, limit int) ([]Ban, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT addr, reason, country, at FROM bans ORDER BY at DESC, addr LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ban
	for rows.Next() {
		var b Ban
		var at int64
		if err := rows.Scan(&b.Addr, &b.Reason, &b.Country, &at); err != nil {
			return nil, err
		}
		b.At = fromMillis(at)
		out = append(out, b)
	}
	return out, rows.Err()
}

// RemoveBan lifts a ban; an address that is not banned is no error.
func (s *Store) RemoveBan(ctx context.Context, addr string) error {
	_, err := s.exec(ctx, "DELETE FROM bans WHERE addr = ?", addr)
	return err
}
