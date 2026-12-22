// Package syncer keeps characters' ESI data current, scheduling every
// (character, endpoint) pair from the Expires header of its last response.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/tokens"
)

const (
	tickEvery   = time.Second
	maxInFlight = 4
	backoffBase = 30 * time.Second
	backoffMax  = 10 * time.Minute
	// minInterval applies when ESI sends an Expires that has already passed.
	minInterval  = 10 * time.Second
	maxErrorText = 200
)

// ErrPaused means ESI is limiting this server, so nothing was requested.
var ErrPaused = errors.New("syncer: paused while ESI is limiting requests")

// TokenSource hands out ESI access tokens.
type TokenSource interface {
	AccessToken(ctx context.Context, charID int64) (string, error)
}

type key struct {
	charID   int64
	endpoint string
}

// Worker syncs every character in the store.
type Worker struct {
	st   *store.Store
	esi  *esi.Client
	tok  TokenSource
	now  func() time.Time
	logf func(string, ...any)

	slots chan struct{}
	wg    sync.WaitGroup

	mu    sync.Mutex
	locks map[key]chan struct{} // a pair is locked while its channel is full
}

// New builds a Worker.
func New(st *store.Store, c *esi.Client, tok TokenSource, now func() time.Time, logf func(string, ...any)) *Worker {
	return &Worker{st: st, esi: c, tok: tok, now: now, logf: logf, slots: make(chan struct{}, maxInFlight), locks: map[key]chan struct{}{}}
}

// Run syncs whatever is due every second until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	defer w.wg.Wait()
	for {
		w.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// tick starts a fetch for every due pair, waiting while all slots are in use.
func (w *Worker) tick(ctx context.Context) {
	if w.esi.Paused() {
		return
	}
	chars, err := w.st.ListCharacters(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logf("sync: list characters: %v", err)
		}
		return
	}
	for _, c := range chars {
		states, err := w.st.ListSyncState(ctx, c.ID)
		if err != nil {
			continue
		}
		for _, ep := range Milestone1 {
			i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == ep.Name })
			if usable(c, ep) != nil || (i >= 0 && w.now().Before(states[i].ExpiresAt)) {
				continue
			}
			lock := w.lock(c.ID, ep.Name)
			select {
			case lock <- struct{}{}:
			default:
				continue // already being fetched
			}
			select {
			case w.slots <- struct{}{}:
			case <-ctx.Done():
				<-lock
				return
			}
			w.wg.Go(func() {
				defer func() { <-w.slots; <-lock }()
				w.logFailure(ctx, c.ID, ep, w.fetchLocked(ctx, c.ID, ep))
			})
		}
	}
}

func (w *Worker) logFailure(ctx context.Context, charID int64, ep Endpoint, err error) {
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrPaused) {
		w.logf("sync: %s for character %d: %v", ep.Name, charID, err)
	}
}

// usable reports why a character's endpoint cannot be called, or nil.
func usable(c store.Character, ep Endpoint) error {
	if c.TokenStatus == store.TokenRevoked {
		return tokens.ErrRevoked
	}
	if ep.Scope != "" && !slices.Contains(c.Scopes, ep.Scope) {
		return fmt.Errorf("syncer: character %d has not granted %s", c.ID, ep.Scope)
	}
	return nil
}

// SyncNow fetches every endpoint of a character that is due, one by one.
func (w *Worker) SyncNow(ctx context.Context, charID int64) error {
	var errs []error
	for _, ep := range Milestone1 {
		c, err := w.st.GetCharacter(ctx, charID)
		if err != nil {
			return err
		}
		if c.TokenStatus == store.TokenRevoked {
			return tokens.ErrRevoked
		}
		if usable(c, ep) != nil {
			continue
		}
		err = w.fetch(ctx, charID, ep)
		if errors.Is(err, tokens.ErrRevoked) {
			return err
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// EnsureFresh fetches one endpoint when its cache window has passed.
func (w *Worker) EnsureFresh(ctx context.Context, charID int64, endpoint string) error {
	i := slices.IndexFunc(Milestone1, func(e Endpoint) bool { return e.Name == endpoint })
	if i < 0 {
		return fmt.Errorf("syncer: unknown endpoint %q", endpoint)
	}
	c, err := w.st.GetCharacter(ctx, charID)
	if err != nil {
		return err
	}
	if err := usable(c, Milestone1[i]); err != nil {
		return err
	}
	return w.fetch(ctx, charID, Milestone1[i])
}

func (w *Worker) lock(charID int64, endpoint string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := key{charID, endpoint}
	l := w.locks[k]
	if l == nil {
		l = make(chan struct{}, 1)
		w.locks[k] = l
	}
	return l
}

func (w *Worker) fetch(ctx context.Context, charID int64, ep Endpoint) error {
	l := w.lock(charID, ep.Name)
	select {
	case l <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-l }()
	return w.fetchLocked(ctx, charID, ep)
}

// fetchLocked requests one endpoint if it is still due and records the
// outcome. The caller holds the pair's lock.
func (w *Worker) fetchLocked(ctx context.Context, charID int64, ep Endpoint) error {
	st, _, err := w.st.GetSyncState(ctx, charID, ep.Name)
	if err != nil {
		return err
	}
	if w.now().Before(st.ExpiresAt) {
		return nil
	}
	if w.esi.Paused() {
		return ErrPaused
	}
	st.CharacterID, st.Endpoint = charID, ep.Name

	meta, grant, err := w.request(ctx, charID, ep, st.ETag)
	now := w.now()
	switch {
	case err == nil:
		if !meta.NotModified || meta.ETag != "" {
			st.ETag = meta.ETag
		}
		st.ExpiresAt, st.LastOK, st.LastError, st.Failures = meta.Expires, now, "", 0
		if earliest := now.Add(minInterval); st.ExpiresAt.Before(earliest) {
			st.ExpiresAt = earliest
		}
		return errors.Join(w.st.PutSyncState(ctx, st), w.clearMissingScopes(ctx, charID, ep))
	case errors.Is(err, tokens.ErrRevoked), errors.Is(err, ErrPaused), ctx.Err() != nil:
		return err // not ESI's failure: nothing to back off from
	}
	st.Failures++
	st.ExpiresAt = now.Add(min(backoffBase<<min(st.Failures-1, 10), backoffMax))
	st.LastError = err.Error()
	if len(st.LastError) > maxErrorText {
		st.LastError = st.LastError[:maxErrorText]
	}
	err = errors.Join(err, w.st.PutSyncState(ctx, st))
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status == http.StatusForbidden && ep.Scope != "" {
		err = errors.Join(err, w.st.ChangeTokenStatus(ctx, charID, grant, store.TokenOK, store.TokenMissingScopes))
	}
	return err
}

// clearMissingScopes undoes what an earlier 403 did, once every scope is
// granted and ESI no longer refuses any endpoint that needs one.
func (w *Worker) clearMissingScopes(ctx context.Context, charID int64, ep Endpoint) error {
	if ep.Scope == "" {
		return nil
	}
	c, err := w.st.GetCharacter(ctx, charID)
	if err != nil || c.TokenStatus != store.TokenMissingScopes {
		return err
	}
	for _, s := range sso.Scopes {
		if !slices.Contains(c.Scopes, s) {
			return nil
		}
	}
	states, err := w.st.ListSyncState(ctx, charID)
	if err != nil {
		return err
	}
	refused := (&esi.StatusError{Status: http.StatusForbidden}).Error()
	for _, e := range Milestone1 {
		if e.Scope != "" && slices.ContainsFunc(states, func(s store.SyncState) bool { return s.Endpoint == e.Name && s.LastError == refused }) {
			return nil
		}
	}
	return w.st.ChangeTokenStatus(ctx, charID, c.RefreshTokenEnc, store.TokenMissingScopes, store.TokenOK)
}

// request calls ESI and stores the data of a changed response. grant is the
// sealed refresh token behind the access token it used.
func (w *Worker) request(ctx context.Context, charID int64, ep Endpoint, etag string) (meta esi.Meta, grant []byte, err error) {
	token := ""
	if ep.Scope != "" {
		if token, err = w.tok.AccessToken(ctx, charID); err != nil {
			return meta, nil, err
		}
		c, err := w.st.GetCharacter(ctx, charID) // after AccessToken, which may have rotated it
		if err != nil {
			return meta, nil, err
		}
		grant = c.RefreshTokenEnc
	}
	v := ep.New()
	meta, err = w.esi.GetAuthed(ctx, ep.Path(charID), token, etag, v)
	if err != nil || meta.NotModified {
		return meta, grant, err
	}
	return meta, grant, ep.Apply(ctx, w, charID, v, w.now())
}
