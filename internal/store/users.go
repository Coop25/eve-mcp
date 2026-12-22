package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// UserRow is one user of the server.
type UserRow struct {
	ID, Name, DiscordID string
	Admin               bool
	Suspended, Removing bool
	Epoch               int64 // panel sessions from an earlier one have ended
	MCPEpoch            int64 // MCP logins begun in an earlier one come to nothing
	AddedAt, LastMCP    time.Time
}

// UserKey is a column that names one user.
type UserKey string

// The keys users are looked up by.
const (
	ByID      UserKey = "id"
	ByDiscord UserKey = "discord_id"
)

// ErrClaimed means the character belongs to another user.
var ErrClaimed = errors.New("store: the character belongs to another user")

// ErrInUse means another user already has that value.
type ErrInUse struct{ What string }

func (e ErrInUse) Error() string { return "that " + e.What + " already belongs to a user" }

const (
	cutOffSetting     = "cut_off"
	lastBackupSetting = "last_backup" // Unix milliseconds
)

const userCols = "id, name, discord_id, admin, suspended, removing, epoch, mcp_epoch, added_at, last_mcp"

func scanUser(row interface{ Scan(...any) error }) (UserRow, error) {
	var u UserRow
	var added, last int64
	err := row.Scan(&u.ID, &u.Name, &u.DiscordID, &u.Admin, &u.Suspended, &u.Removing, &u.Epoch, &u.MCPEpoch, &added, &last)
	u.AddedAt, u.LastMCP = fromMillis(added), fromMillis(last)
	return u, err
}

// free reports with ErrInUse when somebody other than id has one of the values.
func free(ctx context.Context, tx *sql.Tx, id, name, discordID string) error {
	for _, c := range []struct{ column, value, what string }{
		{"name", name, "name"}, {"discord_id", discordID, "Discord ID"},
	} {
		var taken bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE "+c.column+" = ? AND id <> ?)", c.value, id).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrInUse{c.what}
		}
	}
	return nil
}

// AddUser stores a new user: the names, Admin and AddedAt.
func (s *Shared) AddUser(ctx context.Context, u UserRow) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := free(ctx, tx, u.ID, u.Name, u.DiscordID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO users (id, name, discord_id, admin, added_at) VALUES (?, ?, ?, ?, ?)",
			u.ID, u.Name, u.DiscordID, u.Admin, toMillis(u.AddedAt))
		return err
	})
}

// EditUser changes how a user is known and ends their panel sessions. With
// another Discord account it may be another person, so MCP is disconnected too.
func (s *Shared) EditUser(ctx context.Context, id, name, discordID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := free(ctx, tx, id, name, discordID); err != nil {
			return err
		}
		var before string
		err := tx.QueryRowContext(ctx, "SELECT discord_id FROM users WHERE id = ?", id).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err == nil && before != discordID {
			err = disconnect(ctx, tx, "id = ?", id)
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE users SET name = ?, discord_id = ?, epoch = epoch + 1 WHERE id = ?", name, discordID, id)
		return err
	})
}

func one(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return ErrNotFound
}

// UserBy finds a user; ok is false when there is none.
func (s *Shared) UserBy(ctx context.Context, key UserKey, value string) (u UserRow, ok bool, err error) {
	u, err = scanUser(s.db.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE "+string(key)+" = ?", value))
	if errors.Is(err, sql.ErrNoRows) {
		return UserRow{}, false, nil
	}
	return u, err == nil, err
}

// ListUsers returns every user, the admin first, then by name.
func (s *Shared) ListUsers(ctx context.Context) ([]UserRow, error) { return listUsers(ctx, s.db) }

func listUsers(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]UserRow, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+userCols+" FROM users ORDER BY admin DESC, name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserRow
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Shared) oneUser(ctx context.Context, query string, args ...any) error {
	n, err := s.exec(ctx, query, args...)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// SetSuspended suspends or restores a user. Suspending ends their sessions.
func (s *Shared) SetSuspended(ctx context.Context, id string, on bool) error {
	return s.oneUser(ctx, "UPDATE users SET suspended = ?1, epoch = epoch + ?1 WHERE id = ?2", on, id)
}

// SetRemoving marks a user whose removal has begun; there is no way back.
func (s *Shared) SetRemoving(ctx context.Context, id string) error {
	return s.oneUser(ctx, "UPDATE users SET removing = 1, epoch = epoch + 1 WHERE id = ?", id)
}

// DeleteUser deletes a user and their claims.
func (s *Shared) DeleteUser(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE audit_log SET args = '' WHERE user_id = ?", id); err != nil {
			return err
		}
		return one(tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id))
	})
}

// Claim makes userID the owner of a character. added is false when it already
// was; ErrClaimed means somebody else is.
func (s *Shared) Claim(ctx context.Context, charID int64, userID string) (added bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		var holder string
		err := tx.QueryRowContext(ctx, "SELECT user_id FROM claims WHERE character_id = ?", charID).Scan(&holder)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			added = true
			_, err = tx.ExecContext(ctx, "INSERT INTO claims (character_id, user_id) VALUES (?, ?)", charID, userID)
			return err
		case err == nil && holder != userID:
			return ErrClaimed
		}
		return err
	})
	return added && err == nil, err
}

// Release gives up userID's claim on a character, if it has one.
func (s *Shared) Release(ctx context.Context, charID int64, userID string) error {
	_, err := s.exec(ctx, "DELETE FROM claims WHERE character_id = ? AND user_id = ?", charID, userID)
	return err
}

// Claims lists the characters userID owns.
func (s *Shared) Claims(ctx context.Context, userID string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT character_id FROM claims WHERE user_id = ? ORDER BY character_id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetCutOff stops every member and all of MCP, or ends that. It ends the
// members' panel sessions.
func (s *Shared) SetCutOff(ctx context.Context, on bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if !on {
			_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", cutOffSetting)
			return err
		}
		if _, err := tx.ExecContext(ctx, setSetting, cutOffSetting, "1"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE users SET epoch = epoch + 1 WHERE admin = 0")
		return err
	})
}

// CutOff reports whether everybody is cut off.
func (s *Shared) CutOff(ctx context.Context) (bool, error) {
	_, on, err := s.GetSetting(ctx, cutOffSetting)
	return on, err
}

// SetLastBackup records that a complete backup was handed over at that time.
func (s *Shared) SetLastBackup(ctx context.Context, at time.Time) error {
	return s.SetSetting(ctx, lastBackupSetting, strconv.FormatInt(at.UnixMilli(), 10))
}

// LastBackup is when the last complete backup was made, zero if never.
func (s *Shared) LastBackup(ctx context.Context) (time.Time, error) {
	v, ok, err := s.GetSetting(ctx, lastBackupSetting)
	if err != nil || !ok {
		return time.Time{}, err
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	return fromMillis(ms), err
}
