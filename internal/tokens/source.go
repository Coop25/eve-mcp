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

	"github.com/Coop25/eve-mcp/internal/secret"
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

// Source caches access tokens in memory; they are never stored.
type Source struct {
	st  *store.Store
	box *secret.Box
	r   Refresher
	now func() time.Time

	// OnRevoked, when set, is told once when EVE rejects a character's
	// refresh token. Set it before first use.
	OnRevoked func(charID int64)

	sf     singleflight.Group
	mu     sync.Mutex
	cache  map[int64]sso.Tokens
	forgot map[int64]int // how often Forget ran per character
}

// New builds a Source.
func New(st *store.Store, box *secret.Box, r Refresher, now func() time.Time) *Source {
	return &Source{st: st, box: box, r: r, now: now, cache: map[int64]sso.Tokens{}, forgot: map[int64]int{}}
}

// AccessToken returns a valid access token, refreshing it when needed.
// Concurrent callers for one character share one refresh.
func (s *Source) AccessToken(ctx context.Context, charID int64) (string, error) {
	if tok, ok := s.cached(charID); ok {
		return tok, nil
	}
	// The refresh outlives a caller that gives up: once EVE has answered,
	// the old refresh token may be dead and the new one must be stored.
	ch := s.sf.DoChan(strconv.FormatInt(charID, 10), func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		return s.refresh(rctx, charID)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	}
}

func (s *Source) cached(charID int64) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.cache[charID]
	return t.AccessToken, ok && s.now().Before(t.ExpiresAt.Add(-expiryMargin))
}

func (s *Source) refresh(ctx context.Context, charID int64) (string, error) {
	if tok, ok := s.cached(charID); ok {
		return tok, nil
	}
	// A second round happens only when the character was authorized again
	// while the first one was in flight.
	for range 3 {
		s.mu.Lock()
		gen := s.forgot[charID]
		s.mu.Unlock()
		c, err := s.st.GetCharacter(ctx, charID)
		if err != nil {
			return "", err
		}
		if c.TokenStatus == store.TokenRevoked {
			return "", ErrRevoked
		}
		rt, err := s.box.Open(c.RefreshTokenEnc)
		if err != nil {
			return "", errors.New("tokens: stored refresh token cannot be opened with this EVE_MCP_SECRET_KEY")
		}
		t, err := s.r.Refresh(ctx, string(rt))
		if errors.Is(err, sso.ErrInvalidGrant) {
			ok, err := s.st.MarkRevoked(ctx, charID, c.RefreshTokenEnc)
			if err != nil {
				return "", err
			}
			if !ok {
				continue
			}
			if s.OnRevoked != nil {
				s.OnRevoked(charID)
			}
			return "", ErrRevoked
		}
		if err != nil {
			return "", err
		}
		enc, err := s.box.Seal([]byte(t.RefreshToken))
		if err != nil {
			return "", err
		}
		ok, err := s.st.ReplaceRefreshToken(ctx, charID, c.RefreshTokenEnc, enc)
		if err != nil {
			return "", fmt.Errorf("tokens: store rotated refresh token: %w", err)
		}
		if !ok {
			continue
		}
		s.mu.Lock()
		if s.forgot[charID] == gen {
			s.cache[charID] = t
		}
		s.mu.Unlock()
		return t.AccessToken, nil
	}
	return "", errors.New("tokens: refresh token kept changing")
}

// Forget drops the cached access token after a re-authorization or removal.
func (s *Source) Forget(charID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, charID)
	s.forgot[charID]++
}
