// Package tokens hands out per-character ESI access tokens, refreshing them
// on demand and always storing a rotated refresh token.
package tokens

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
)

// ErrRevoked means the character has to be authorized again.
var ErrRevoked = errors.New("tokens: refresh token revoked")

const (
	// expiryMargin is how long before its expiry a token stops being used.
	expiryMargin   = 60 * time.Second
	refreshTimeout = 30 * time.Second
)

// Refresher trades a refresh token for new tokens.
type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (sso.Tokens, error)
}

// key names one user's character.
type key struct {
	userID string
	charID int64
}

func keyOf(sp *accounts.Space, charID int64) key { return key{sp.UserID(), charID} }

// Source caches access tokens in memory; they are never stored.
type Source struct {
	r   Refresher
	now func() time.Time

	// OnRevoked, when set, is told once when EVE rejects a character's
	// refresh token. Set it before first use.
	OnRevoked func(sp *accounts.Space, charID int64)

	sf     singleflight.Group
	mu     sync.Mutex
	cache  map[key]sso.Tokens
	forgot map[key]int // how often Forget ran per character
	closed bool
	active sync.WaitGroup // refreshes; added to under mu, unless closed
}

// New builds a Source.
func New(r Refresher, now func() time.Time) *Source {
	return &Source{r: r, now: now, cache: map[key]sso.Tokens{}, forgot: map[key]int{}}
}

// AccessToken returns a valid access token for a character of the user,
// refreshing it when needed. Concurrent callers for one share one refresh.
func (s *Source) AccessToken(ctx context.Context, sp *accounts.Space, charID int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if tok, ok := s.cached(keyOf(sp, charID)); ok {
		return tok, nil
	}
	// The refresh outlives a caller that gives up: once EVE has answered,
	// the old refresh token may be dead and the new one must be stored.
	if !s.begin() {
		return "", errClosed
	}
	ch := s.sf.DoChan(sp.UserID()+"/"+strconv.FormatInt(charID, 10), func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		return s.refresh(rctx, sp, charID)
	})
	select {
	case <-ctx.Done():
		go func() { <-ch; s.active.Done() }()
		return "", ctx.Err()
	case res := <-ch:
		s.active.Done()
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	}
}

var errClosed = errors.New("tokens: shutting down")

func (s *Source) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.active.Add(1)
	}
	return !s.closed
}

// Close waits for refreshes under way, whose new refresh tokens would be lost
// otherwise, and starts no more. Call it before the databases close.
func (s *Source) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.active.Wait()
}

func (s *Source) cached(k key) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.cache[k]
	return t.AccessToken, ok && s.now().Before(t.ExpiresAt.Add(-expiryMargin))
}

func (s *Source) refresh(ctx context.Context, sp *accounts.Space, charID int64) (string, error) {
	k := keyOf(sp, charID)
	if tok, ok := s.cached(k); ok {
		return tok, nil
	}
	// A second round happens only when the character was authorized again
	// while the first one was in flight.
	for range 3 {
		s.mu.Lock()
		gen := s.forgot[k]
		s.mu.Unlock()
		c, err := sp.Store.GetCharacter(ctx, charID)
		if err != nil {
			return "", err
		}
		if c.TokenStatus == store.TokenRevoked {
			return "", ErrRevoked
		}
		rt, err := sp.Box.Open(c.RefreshTokenEnc)
		if err != nil {
			return "", errors.New("tokens: stored refresh token cannot be opened with this EVE_MCP_SECRET_KEY")
		}
		t, err := s.r.Refresh(ctx, string(rt))
		if errors.Is(err, sso.ErrInvalidGrant) {
			ok, err := sp.Store.MarkRevoked(ctx, charID, c.RefreshTokenEnc)
			if err != nil {
				return "", err
			}
			if !ok {
				continue
			}
			if s.OnRevoked != nil {
				s.OnRevoked(sp, charID)
			}
			return "", ErrRevoked
		}
		if err != nil {
			return "", err
		}
		enc, err := sp.Box.Seal([]byte(t.RefreshToken))
		if err != nil {
			return "", err
		}
		ok, err := sp.Store.ReplaceRefreshToken(ctx, charID, c.RefreshTokenEnc, enc)
		if err != nil {
			return "", fmt.Errorf("tokens: store rotated refresh token: %w", err)
		}
		if !ok {
			continue
		}
		s.mu.Lock()
		if s.forgot[k] == gen {
			s.cache[k] = t
		}
		s.mu.Unlock()
		return t.AccessToken, nil
	}
	return "", errors.New("tokens: refresh token kept changing")
}

// Forget drops the cached access token after a re-authorization or removal.
func (s *Source) Forget(userID string, charID int64) {
	k := key{userID, charID}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, k)
	s.forgot[k]++
}
