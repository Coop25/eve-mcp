package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// ErrEnded means a token or login is no longer good: log in again.
	ErrEnded = errors.New("store: this login has ended")
	// ErrReused means a refresh token was used again long after it was
	// replaced, so somebody has a copy. Its connection is gone.
	ErrReused = errors.New("store: a replaced refresh token was used again")
)

// touchEvery is how exact the time of last use is, so that not every call
// writes to the disk.
const touchEvery = time.Minute

// Connection is an MCP client that is logged in.
type Connection struct {
	ID, UserID        string
	Client            string // the program, "" before its first call
	AddedAt, LastUsed time.Time
}

// Token is one token of a connection, by its SHA-256.
type Token struct {
	Hash    []byte
	Refresh bool
	Expires time.Time
}

func addTokens(ctx context.Context, tx *sql.Tx, connID string, toks []Token) error {
	for _, t := range toks {
		if _, err := tx.ExecContext(ctx, "INSERT INTO tokens (hash, connection_id, refresh, expires_at) VALUES (?, ?, ?, ?)",
			t.Hash, connID, t.Refresh, toMillis(t.Expires)); err != nil {
			return err
		}
	}
	return nil
}

// AddConnection logs a client in for u. ErrEnded means u is not as it was read:
// signed out, disconnected or removed since.
func (s *Shared) AddConnection(ctx context.Context, u UserRow, id string, at time.Time, toks []Token) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		err := one(tx.ExecContext(ctx, `INSERT INTO connections (id, user_id, added_at)
			SELECT ?, id, ? FROM users WHERE id = ? AND epoch = ? AND mcp_epoch = ? AND suspended = 0 AND removing = 0`,
			id, toMillis(at), u.ID, u.Epoch, u.MCPEpoch))
		if errors.Is(err, ErrNotFound) {
			return ErrEnded
		}
		if err != nil {
			return err
		}
		return addTokens(ctx, tx, id, toks)
	})
}

// TokenOwner finds whose a token is that has not expired by now.
func (s *Shared) TokenOwner(ctx context.Context, hash []byte, refresh bool, now time.Time) (userID, connID string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT c.user_id, c.id FROM tokens t JOIN connections c ON c.id = t.connection_id
		WHERE t.hash = ? AND t.refresh = ? AND t.expires_at > ?`, hash, refresh, toMillis(now)).Scan(&userID, &connID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrEnded
	}
	return userID, connID, err
}

// ReplaceToken gives a connection new tokens for a refresh token. That one
// works again for the time of grace, since a client may run twice or lose the
// answer.
func (s *Shared) ReplaceToken(ctx context.Context, hash []byte, now time.Time, grace time.Duration, toks []Token) error {
	reused := false
	err := s.write(ctx, func(tx *sql.Tx) error {
		var connID string
		var replaced int64
		err := tx.QueryRowContext(ctx, "SELECT connection_id, replaced_at FROM tokens WHERE hash = ? AND refresh = 1 AND expires_at > ?", hash, toMillis(now)).
			Scan(&connID, &replaced)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrEnded
		case err != nil:
			return err
		case replaced == 0:
			if _, err := tx.ExecContext(ctx, "UPDATE tokens SET replaced_at = ? WHERE hash = ?", toMillis(now), hash); err != nil {
				return err
			}
		case now.Sub(fromMillis(replaced)) > grace:
			reused = true
			_, err := tx.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
			return err
		}
		return addTokens(ctx, tx, connID, toks)
	})
	if err == nil && reused {
		return ErrReused
	}
	return err
}

// HasConnection reports whether a connection has not been ended.
func (s *Shared) HasConnection(ctx context.Context, id string) (ok bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM connections WHERE id = ?)", id).Scan(&ok)
	return ok, err
}

// Connections lists a user's connections, the one used last first.
func (s *Shared) Connections(ctx context.Context, userID string) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, user_id, client, added_at, last_used FROM connections WHERE user_id = ? ORDER BY max(last_used, added_at) DESC, id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		var c Connection
		var added, used int64
		if err := rows.Scan(&c.ID, &c.UserID, &c.Client, &added, &used); err != nil {
			return nil, err
		}
		c.AddedAt, c.LastUsed = fromMillis(added), fromMillis(used)
		out = append(out, c)
	}
	return out, rows.Err()
}

// TouchMCP notes that a user used MCP, and with which program.
func (s *Shared) TouchMCP(ctx context.Context, userID, connID, client string, at time.Time) error {
	ms, old := toMillis(at), toMillis(at.Add(-touchEvery))
	n, err := s.exec(ctx, "UPDATE connections SET last_used = ?, client = ? WHERE id = ? AND (last_used <= ? OR client <> ?)", ms, client, connID, old, client)
	if err != nil || n == 0 {
		return err
	}
	_, err = s.exec(ctx, "UPDATE users SET last_mcp = ? WHERE id = ?", ms, userID)
	return err
}

// EndConnection ends one connection of a user; ErrNotFound if they have no
// such connection.
func (s *Shared) EndConnection(ctx context.Context, userID, id string) error {
	return s.oneUser(ctx, "DELETE FROM connections WHERE id = ? AND user_id = ?", id, userID)
}

func disconnect(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	if _, err := tx.ExecContext(ctx, "UPDATE users SET mcp_epoch = mcp_epoch + 1 WHERE "+where, args...); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM connections WHERE user_id IN (SELECT id FROM users WHERE "+where+")", args...)
	return err
}

// Disconnect ends all of a user's connections, and logins under way.
func (s *Shared) Disconnect(ctx context.Context, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error { return disconnect(ctx, tx, "id = ?", userID) })
}

// DisconnectAll is Disconnect for everybody.
func (s *Shared) DisconnectAll(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error { return disconnect(ctx, tx, "1") })
}

// PruneConnections deletes expired tokens, and connections that have none left.
func (s *Shared) PruneConnections(ctx context.Context, now time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM tokens WHERE expires_at <= ?", toMillis(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM connections WHERE id NOT IN (SELECT connection_id FROM tokens)")
		return err
	})
}
