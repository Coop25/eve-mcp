package accounts

import (
	"context"
	"sync"

	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Space is one user's part of the server: their database, their encryption
// key, and the few things about them that are kept elsewhere. Code that
// serves a user is given their Space and nothing that leads to another.
type Space struct {
	Store *store.User
	Box   *secret.Box

	id     string
	shared *store.Shared

	chars sync.Mutex // held while a character and its claim change together

	mu   sync.Mutex
	life context.Context // ends when the user is stopped
	stop context.CancelFunc
}

func newSpace(id string, st *store.User, box *secret.Box, shared *store.Shared) *Space {
	s := &Space{Store: st, Box: box, id: id, shared: shared}
	s.life, s.stop = context.WithCancel(context.Background())
	return s
}

// UserID is whose space this is.
func (s *Space) UserID() string { return s.id }

// Bind returns a context for work on behalf of the user: it ends with ctx, or
// when the user is suspended, cut off or removed.
func (s *Space) Bind(ctx context.Context) (context.Context, context.CancelFunc) {
	s.mu.Lock()
	life := s.life
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	if life.Err() != nil {
		cancel()
		return ctx, cancel
	}
	unhook := context.AfterFunc(life, cancel)
	return ctx, func() { unhook(); cancel() }
}

// halt ends all work and limits what may still be written.
func (s *Space) halt(l store.WriteLimit) {
	s.mu.Lock()
	s.stop()
	s.mu.Unlock()
	s.Store.Limit(l)
}

func (s *Space) revive() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() == nil {
		return
	}
	s.life, s.stop = context.WithCancel(context.Background())
	s.Store.Limit(store.WriteAll)
}

// AddCharacter stores a character for the user, or its new authorization if
// they have it already. store.ErrClaimed means it is another user's.
func (s *Space) AddCharacter(ctx context.Context, c store.Character) error {
	s.chars.Lock()
	defer s.chars.Unlock()
	added, err := s.shared.Claim(ctx, c.ID, s.id)
	if err != nil {
		return err
	}
	if err = s.Store.UpsertCharacter(ctx, c); err != nil && added {
		_ = s.shared.Release(context.WithoutCancel(ctx), c.ID, s.id) // else the next start does it
	}
	return err
}

// RemoveCharacter deletes a character of the user and everything about it.
func (s *Space) RemoveCharacter(ctx context.Context, id int64) error {
	s.chars.Lock()
	defer s.chars.Unlock()
	if err := s.Store.DeleteCharacter(ctx, id); err != nil {
		return err
	}
	return s.shared.Release(context.WithoutCancel(ctx), id, s.id)
}

// Activity returns the user's newest MCP calls, newest first, after skip others.
func (s *Space) Activity(ctx context.Context, limit, skip int) ([]store.AuditEntry, error) {
	return s.shared.RecentAuditOf(ctx, s.id, limit, skip)
}
