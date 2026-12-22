package accounts

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	accessLife   = 8 * time.Hour
	refreshLife  = 30 * 24 * time.Hour // from its last use
	refreshGrace = time.Minute
)

var (
	// ErrEnded means a login has expired or was ended: log in again.
	ErrEnded = store.ErrEnded
	// ErrForged means a token was never given out by this server.
	ErrForged = errors.New("accounts: not a token of this server")
	// ErrStopped means the user is suspended or everybody is cut off. The login
	// stays good for afterwards.
	ErrStopped = errors.New("accounts: this user is stopped")
)

// The kinds of token. A token carries a checksum that only this server can
// make, so one it gave out is known for that even after it was deleted or an
// older backup was restored, and does not count as somebody guessing.
const (
	accessToken  = "eve-access."
	refreshToken = "eve-refresh."
	loginCode    = "eve-code."
)

const randomLen, checksumLen = 32, 16

func (r *Registry) newToken(kind string) string {
	b := make([]byte, randomLen, randomLen+checksumLen)
	_, _ = rand.Read(b) // never fails; crypto/rand aborts the program instead
	return kind + base64.RawURLEncoding.EncodeToString(append(b, r.checksum(kind, b)...))
}

func (r *Registry) checksum(kind string, random []byte) []byte {
	m := hmac.New(sha256.New, r.tokenKey)
	m.Write([]byte(kind))
	m.Write(random)
	return m.Sum(nil)[:checksumLen]
}

func (r *Registry) isOurs(kind, token string) bool {
	if len(token) <= len(kind) || token[:len(kind)] != kind {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(token[len(kind):])
	return err == nil && len(b) == randomLen+checksumLen && hmac.Equal(b[randomLen:], r.checksum(kind, b[:randomLen]))
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Tokens are what an MCP client logs in with. They are not kept, only hashes.
type Tokens struct {
	Access, Refresh string
	Expires         time.Duration // of Access
}

func (r *Registry) newTokens(now time.Time) (Tokens, []store.Token) {
	t := Tokens{Access: r.newToken(accessToken), Refresh: r.newToken(refreshToken), Expires: accessLife}
	return t, []store.Token{
		{Hash: hashToken(t.Access), Expires: now.Add(accessLife)},
		{Hash: hashToken(t.Refresh), Refresh: true, Expires: now.Add(refreshLife)},
	}
}

// NewCode makes a one-time code for an MCP login; whoever makes it keeps what
// it stands for.
func (r *Registry) NewCode() string { return r.newToken(loginCode) }

// IsCode reports whether NewCode made code, at any time.
func (r *Registry) IsCode(code string) bool { return r.isOurs(loginCode, code) }

// Connect logs an MCP client in for u and returns the connection's ID too.
// ErrEnded means u was signed out, disconnected or removed since it was read.
func (r *Registry) Connect(ctx context.Context, u User) (Tokens, string, error) {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	connID, now := hex.EncodeToString(id), r.o.Now()
	t, rows := r.newTokens(now)
	if err := r.st.AddConnection(ctx, u, connID, now, rows); err != nil {
		return Tokens{}, "", err
	}
	return t, connID, nil
}

// owner finds the user behind a token of one kind.
func (r *Registry) owner(ctx context.Context, kind, token string) (User, string, error) {
	if !r.isOurs(kind, token) {
		return User{}, "", ErrForged
	}
	userID, connID, err := r.st.TokenOwner(ctx, hashToken(token), kind == refreshToken, r.o.Now())
	if err != nil {
		return User{}, "", err
	}
	u, ok, err := r.Get(ctx, userID)
	if err == nil && !ok {
		err = ErrEnded
	}
	if err != nil {
		return User{}, "", err
	}
	ok, err = r.MayUseMCP(ctx, u)
	if err == nil && !ok {
		err = ErrStopped
	}
	return u, connID, err // u also with ErrStopped, for the record
}

// Caller finds the user and connection behind an access token.
func (r *Registry) Caller(ctx context.Context, access string) (User, string, error) {
	return r.owner(ctx, accessToken, access)
}

// Renew gives new tokens for a refresh token.
func (r *Registry) Renew(ctx context.Context, refresh string) (Tokens, error) {
	u, _, err := r.owner(ctx, refreshToken, refresh)
	if err != nil {
		return Tokens{}, err
	}
	now := r.o.Now()
	t, rows := r.newTokens(now)
	err = r.st.ReplaceToken(ctx, hashToken(refresh), now, refreshGrace, rows)
	if errors.Is(err, store.ErrReused) {
		r.o.Log.Warn("a replaced MCP login was used again; the connection was ended", "user", u.ID)
		r.o.Alert("mcp_login_copied", map[string]string{"user": u.Name})
		err = ErrEnded
	}
	if err != nil {
		return Tokens{}, err
	}
	return t, nil
}

// Revoke ends the connection a token of either kind belongs to, if any.
func (r *Registry) Revoke(ctx context.Context, token string) error {
	kind := accessToken
	if r.isOurs(refreshToken, token) {
		kind = refreshToken
	}
	if !r.isOurs(kind, token) {
		return ErrForged
	}
	userID, connID, err := r.st.TokenOwner(ctx, hashToken(token), kind == refreshToken, r.o.Now())
	if err == nil {
		err = r.st.EndConnection(ctx, userID, connID)
	}
	if errors.Is(err, ErrEnded) || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// TouchMCP notes that a connection was used, and by which program.
func (r *Registry) TouchMCP(ctx context.Context, userID, connID, client string, at time.Time) error {
	return r.st.TouchMCP(ctx, userID, connID, client, at)
}

// EndConnection ends one connection, whoever's it is.
func (r *Registry) EndConnection(ctx context.Context, userID, connID string) error {
	return r.st.EndConnection(ctx, userID, connID)
}

// Connected reports whether a connection still stands and its user may use MCP.
func (r *Registry) Connected(ctx context.Context, userID, connID string) (bool, error) {
	ok, err := r.st.HasConnection(ctx, connID)
	if err != nil || !ok {
		return false, err
	}
	u, ok, err := r.Get(ctx, userID)
	if err != nil || !ok {
		return false, err
	}
	return r.MayUseMCP(ctx, u)
}

// Disconnect ends all of a user's MCP connections, the admin's as well.
func (r *Registry) Disconnect(ctx context.Context, userID string) error {
	if _, ok, err := r.Get(ctx, userID); err != nil {
		return err
	} else if !ok {
		return store.ErrNotFound
	}
	return r.st.Disconnect(ctx, userID)
}

// DisconnectAll ends everybody's MCP connections.
func (r *Registry) DisconnectAll(ctx context.Context) error { return r.st.DisconnectAll(ctx) }

// PruneConnections forgets logins that have expired.
func (r *Registry) PruneConnections(ctx context.Context) error {
	return r.st.PruneConnections(ctx, r.o.Now())
}

// Connections lists the user's MCP connections.
func (s *Space) Connections(ctx context.Context) ([]store.Connection, error) {
	return s.shared.Connections(ctx, s.id)
}

// Disconnect ends one of the user's own MCP connections.
func (s *Space) Disconnect(ctx context.Context, connID string) error {
	return s.shared.EndConnection(ctx, s.id, connID)
}
