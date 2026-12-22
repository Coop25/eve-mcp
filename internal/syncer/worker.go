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

	"github.com/Coop25/eve-mcp/internal/accounts"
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
	AccessToken(ctx context.Context, sp *accounts.Space, charID int64) (string, error)
}

// Users says whose characters to sync.
type Users interface {
	Active(ctx context.Context) ([]*accounts.Space, error)
}

// job is one pair to fetch.
type job struct {
	sp     *accounts.Space
	charID int64
	ep     Endpoint
}

type key struct {
	userID   string
	charID   int64
	endpoint string
}

// Worker syncs every active user's characters.
type Worker struct {
	users Users
	esi   *esi.Client
	tok   TokenSource
	now   func() time.Time
	logf  func(string, ...any)

	slots chan struct{}
	wg    sync.WaitGroup

	mu    sync.Mutex
	locks map[key]chan struct{} // a pair is locked while its channel is full
}

// New builds a Worker.
func New(users Users, c *esi.Client, tok TokenSource, now func() time.Time, logf func(string, ...any)) *Worker {
	return &Worker{users: users, esi: c, tok: tok, now: now, logf: logf, slots: make(chan struct{}, maxInFlight), locks: map[key]chan struct{}{}}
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
	jobs, err := w.due(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logf("sync: list what is due: %v", err)
		}
		return
	}
	for _, j := range jobs {
		lock := w.lock(j)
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
			ctx, cancel := j.sp.Bind(ctx)
			defer cancel()
			w.logFailure(ctx, j, w.fetchLocked(ctx, j))
		})
	}
}

// due lists the pairs whose time has come. Users take turns, so that one with
// many characters does not hold up the others.
func (w *Worker) due(ctx context.Context) ([]job, error) {
	spaces, err := w.users.Active(ctx)
	if err != nil {
		return nil, err
	}
	var all []job
	var lists [][]job
	for _, sp := range spaces {
		chars, err := sp.Store.ListCharacters(ctx)
		if err != nil {
			w.logf("sync: list characters of user %s: %v", sp.UserID(), err)
			continue
		}
		var list []job
		for _, c := range chars {
			states, err := sp.Store.ListSyncState(ctx, c.ID)
			if err != nil {
				continue
			}
			for _, ep := range Milestone1 {
				i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == ep.Name })
				if usable(c, ep) == nil && (i < 0 || !w.now().Before(states[i].ExpiresAt)) {
					list = append(list, job{sp, c.ID, ep})
				}
			}
		}
		lists = append(lists, list)
	}
	for i, more := 0, true; more; i++ {
		more = false
		for _, l := range lists {
			if i < len(l) {
				all, more = append(all, l[i]), true
			}
		}
	}
	return all, nil
}

func (w *Worker) logFailure(ctx context.Context, j job, err error) {
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrPaused) {
		w.logf("sync: %s for character %d: %v", j.ep.Name, j.charID, err)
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

// refused is the LastError of an endpoint ESI has no permission for.
var refused = (&esi.StatusError{Status: http.StatusForbidden}).Error()

// Allowed reports whether an endpoint of a character can be synced: false
// means that the character has to be authorized again first.
func Allowed(c store.Character, ep Endpoint, st store.SyncState) bool {
	return usable(c, ep) == nil && (ep.Scope == "" || st.LastError != refused)
}

// Backoff is how long a pair waits after that many failures in a row.
func Backoff(failures int) time.Duration {
	return min(backoffBase<<min(max(failures, 1)-1, 10), backoffMax)
}

// SyncNow fetches every endpoint of a user's character that is due, one by one.
func (w *Worker) SyncNow(ctx context.Context, sp *accounts.Space, charID int64) error {
	ctx, cancel := sp.Bind(ctx)
	defer cancel()
	var errs []error
	for _, ep := range Milestone1 {
		c, err := sp.Store.GetCharacter(ctx, charID)
		if err != nil {
			return err
		}
		if c.TokenStatus == store.TokenRevoked {
			return tokens.ErrRevoked
		}
		if usable(c, ep) != nil {
			continue
		}
		err = w.fetch(ctx, job{sp, charID, ep})
		if errors.Is(err, tokens.ErrRevoked) {
			return err
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// EnsureFresh fetches one endpoint of a user's character when its cache window
// has passed.
func (w *Worker) EnsureFresh(ctx context.Context, sp *accounts.Space, charID int64, endpoint string) error {
	ctx, cancel := sp.Bind(ctx)
	defer cancel()
	i := slices.IndexFunc(Milestone1, func(e Endpoint) bool { return e.Name == endpoint })
	if i < 0 {
		return fmt.Errorf("syncer: unknown endpoint %q", endpoint)
	}
	c, err := sp.Store.GetCharacter(ctx, charID)
	if err != nil {
		return err
	}
	if err := usable(c, Milestone1[i]); err != nil {
		return err
	}
	return w.fetch(ctx, job{sp, charID, Milestone1[i]})
}

func (w *Worker) lock(j job) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := key{j.sp.UserID(), j.charID, j.ep.Name}
	l := w.locks[k]
	if l == nil {
		l = make(chan struct{}, 1)
		w.locks[k] = l
	}
	return l
}

func (w *Worker) fetch(ctx context.Context, j job) error {
	l := w.lock(j)
	select {
	case l <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-l }()
	return w.fetchLocked(ctx, j)
}

// fetchLocked requests one endpoint if it is still due and records the
// outcome. The caller holds the pair's lock.
func (w *Worker) fetchLocked(ctx context.Context, j job) error {
	db, charID, ep := j.sp.Store, j.charID, j.ep
	st, _, err := db.GetSyncState(ctx, charID, ep.Name)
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

	meta, grant, err := w.request(ctx, j, st.ETag)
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
		return errors.Join(db.PutSyncState(ctx, st), w.clearMissingScopes(ctx, j))
	case errors.Is(err, tokens.ErrRevoked), errors.Is(err, ErrPaused), ctx.Err() != nil:
		return err // not ESI's failure: nothing to back off from
	}
	st.Failures++
	st.ExpiresAt = now.Add(Backoff(st.Failures))
	st.LastError = err.Error()
	if len(st.LastError) > maxErrorText {
		st.LastError = st.LastError[:maxErrorText]
	}
	err = errors.Join(err, db.PutSyncState(ctx, st))
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status == http.StatusForbidden && ep.Scope != "" {
		err = errors.Join(err, db.ChangeTokenStatus(ctx, charID, grant, store.TokenOK, store.TokenMissingScopes))
	}
	return err
}

// clearMissingScopes undoes what an earlier 403 did, once every scope is
// granted and ESI no longer refuses any endpoint that needs one.
func (w *Worker) clearMissingScopes(ctx context.Context, j job) error {
	db, charID, ep := j.sp.Store, j.charID, j.ep
	if ep.Scope == "" {
		return nil
	}
	c, err := db.GetCharacter(ctx, charID)
	if err != nil || c.TokenStatus != store.TokenMissingScopes {
		return err
	}
	for _, s := range sso.Scopes {
		if !slices.Contains(c.Scopes, s) {
			return nil
		}
	}
	states, err := db.ListSyncState(ctx, charID)
	if err != nil {
		return err
	}
	for _, e := range Milestone1 {
		if e.Scope != "" && slices.ContainsFunc(states, func(s store.SyncState) bool { return s.Endpoint == e.Name && s.LastError == refused }) {
			return nil
		}
	}
	return db.ChangeTokenStatus(ctx, charID, c.RefreshTokenEnc, store.TokenMissingScopes, store.TokenOK)
}

// request calls ESI and stores the data of a changed response. grant is the
// sealed refresh token behind the access token it used.
func (w *Worker) request(ctx context.Context, j job, etag string) (meta esi.Meta, grant []byte, err error) {
	charID, ep := j.charID, j.ep
	token := ""
	if ep.Scope != "" {
		if token, err = w.tok.AccessToken(ctx, j.sp, charID); err != nil {
			return meta, nil, err
		}
		c, err := j.sp.Store.GetCharacter(ctx, charID) // after AccessToken, which may have rotated it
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
	return meta, grant, ep.Apply(ctx, w, j.sp.Store, charID, v, w.now())
}
