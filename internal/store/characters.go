package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Token statuses.
const (
	TokenOK            = "ok"
	TokenRevoked       = "revoked"
	TokenMissingScopes = "missing_scopes"
)

// Character is a signed-in character. RefreshTokenEnc is always sealed.
type Character struct {
	ID                            int64
	Name                          string
	CorporationID, AllianceID     int64
	CorporationName, AllianceName string
	AccountLabel                  string
	Scopes                        []string
	TokenStatus                   string
	RefreshTokenEnc               []byte
	AddedAt                       time.Time
	Options                       []string // see package perms; kept on re-authorization
}

// UpsertCharacter adds a character, or on re-authorization replaces its name,
// scopes, token and status while keeping its label, affiliation and data. What
// failed with the old authorization is due at once then, not after its backoff.
func (s *User) UpsertCharacter(ctx context.Context, c Character) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO characters (id, name, scopes, token_status, refresh_token, added_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, scopes = excluded.scopes,
			token_status = excluded.token_status, refresh_token = excluded.refresh_token`,
			c.ID, c.Name, strings.Join(c.Scopes, " "), c.TokenStatus, c.RefreshTokenEnc, toMillis(c.AddedAt))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE sync_state SET expires_at = ?, last_error = '', failures = 0 WHERE character_id = ? AND failures > 0", toMillis(c.AddedAt), c.ID)
		return err
	})
	if err == nil {
		s.mu.Lock()
		delete(s.hidden, c.ID)
		s.mu.Unlock()
	}
	return err
}

const characterCols = `id, name, corporation_id, alliance_id, corporation_name, alliance_name,
	account_label, scopes, token_status, refresh_token, added_at, options`

func scanCharacter(row interface{ Scan(...any) error }) (Character, error) {
	var c Character
	var scopes, options string
	var added int64
	err := row.Scan(&c.ID, &c.Name, &c.CorporationID, &c.AllianceID, &c.CorporationName, &c.AllianceName,
		&c.AccountLabel, &scopes, &c.TokenStatus, &c.RefreshTokenEnc, &added, &options)
	c.Scopes, c.Options = strings.Fields(scopes), strings.Fields(options)
	c.AddedAt = fromMillis(added)
	return c, err
}

// GetCharacter returns one character or ErrNotFound.
func (s *User) GetCharacter(ctx context.Context, id int64) (Character, error) {
	if s.isHidden(id) {
		return Character{}, ErrNotFound
	}
	c, err := scanCharacter(s.db.QueryRowContext(ctx, "SELECT "+characterCols+" FROM characters WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Character{}, ErrNotFound
	}
	return c, err
}

// ListCharacters returns every character ordered by name.
func (s *User) ListCharacters(ctx context.Context) ([]Character, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+characterCols+" FROM characters ORDER BY name COLLATE NOCASE, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Character
	for rows.Next() {
		c, err := scanCharacter(rows)
		if err != nil {
			return nil, err
		}
		if !s.isHidden(c.ID) {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// one runs a statement that must change exactly one character.
func (s *User) one(ctx context.Context, query string, args ...any) error {
	n, err := s.exec(ctx, query, args...)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteCharacter removes a character and everything synced for it.
func (s *User) DeleteCharacter(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM characters WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNotFound)
		}
		return forgetNames(ctx, tx)
	})
}

// ChangeTokenStatus moves the status from one value to another, only while enc
// is still the stored sealed token: what was learned about an old grant says
// nothing about a new one.
func (s *User) ChangeTokenStatus(ctx context.Context, id int64, enc []byte, from, to string) error {
	_, err := s.exec(ctx, "UPDATE characters SET token_status = ? WHERE id = ? AND token_status = ? AND refresh_token = ?", to, id, from, enc)
	return err
}

// ReplaceRefreshToken stores the sealed token next only while prev is still
// the stored one, so a refresh that was in flight during a re-authorization
// cannot overwrite the new grant. ok reports whether it was stored. It is the
// one write a stopped user's file still takes: the old token may be dead.
func (s *User) ReplaceRefreshToken(ctx context.Context, id int64, prev, next []byte) (ok bool, err error) {
	n, err := s.execIf(ctx, WriteTokens, "UPDATE characters SET refresh_token = ? WHERE id = ? AND refresh_token = ?", next, id, prev)
	return n > 0, err
}

// MarkRevoked sets the status to revoked only while enc is still the stored
// sealed token. ok reports whether it did.
func (s *User) MarkRevoked(ctx context.Context, id int64, enc []byte) (ok bool, err error) {
	n, err := s.exec(ctx, "UPDATE characters SET token_status = ? WHERE id = ? AND refresh_token = ?", TokenRevoked, id, enc)
	return n > 0, err
}

// SetAccountLabel sets the owner's label for a character.
func (s *User) SetAccountLabel(ctx context.Context, id int64, label string) error {
	return s.one(ctx, "UPDATE characters SET account_label = ? WHERE id = ?", label, id)
}

// SetAffiliation stores the corporation and alliance (allianceID 0 = none). In
// another corporation than before, the character loses the data named by gone.
func (s *User) SetAffiliation(ctx context.Context, id, corpID, allianceID int64, corpName, allianceName string, gone ...Synced) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var before int64
		err := tx.QueryRowContext(ctx, "SELECT corporation_id FROM characters WHERE id = ?", id).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if before != 0 && before != corpID {
			for _, g := range gone {
				if err := forget(ctx, tx, id, g); err != nil {
					return err
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE characters SET corporation_id = ?, alliance_id = ?, corporation_name = ?, alliance_name = ?
			WHERE id = ?`, corpID, allianceID, corpName, allianceName, id)
		return err
	})
}
