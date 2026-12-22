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
	"github.com/Coop25/eve-mcp/internal/perms"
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
	refusals refusals
	users    Users
	esi      *esi.Client
	tok      TokenSource
	now      func() time.Time
	logf     func(string, ...any)
	// Set these before Run: Prices lets it record net worth, and Types tells
	// ships and containers from other items. Either may be nil.
	Prices Prices
	Types  Types

	endpoints []Endpoint // all; tests take fewer

	slots chan struct{}
	wg    sync.WaitGroup

	mu    sync.Mutex
	locks map[key]chan struct{} // a pair is locked while its channel is full
}

// New builds a Worker.
func New(users Users, c *esi.Client, tok TokenSource, now func() time.Time, logf func(string, ...any)) *Worker {
	return &Worker{users: users, esi: c, tok: tok, now: now, logf: logf, endpoints: Endpoints, slots: make(chan struct{}, maxInFlight), locks: map[key]chan struct{}{}}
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
			for _, ep := range w.endpoints {
				i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == ep.Name })
				if usable(c, ep) == nil && (i < 0 || !w.now().Before(NextDue(ep, states[i]))) && Applies(ctx, sp.Store, c, ep) {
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
	for _, ep := range w.endpoints {
		c, err := sp.Store.GetCharacter(ctx, charID)
		if err != nil {
			return err
		}
		if c.TokenStatus == store.TokenRevoked {
			return tokens.ErrRevoked
		}
		if usable(c, ep) != nil || !Applies(ctx, sp.Store, c, ep) {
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
	i := slices.IndexFunc(w.endpoints, func(e Endpoint) bool { return e.Name == endpoint })
	if i < 0 {
		return fmt.Errorf("syncer: unknown endpoint %q", endpoint)
	}
	c, err := sp.Store.GetCharacter(ctx, charID)
	if err != nil {
		return err
	}
	if err := usable(c, w.endpoints[i]); err != nil {
		return err
	}
	if !Applies(ctx, sp.Store, c, w.endpoints[i]) {
		return ErrNotAllowed
	}
	return w.fetch(ctx, job{sp, charID, w.endpoints[i]})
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

	meta, c, err := w.request(ctx, j, st.ETag)
	save := func() error {
		if c.ID == 0 { // it did not get as far as asking EVE
			return db.PutSyncState(ctx, st)
		}
		return db.PutSyncStateOf(ctx, st, ep.Option, ofCorp(ep, c)...)
	}
	now := w.now()
	var paused *esi.PausedError
	switch {
	case err == nil:
		if !meta.NotModified || meta.ETag != "" {
			st.ETag = meta.ETag
		}
		st.ExpiresAt, st.LastOK, st.LastError, st.Failures = meta.Expires, now, "", 0
		if earliest := now.Add(minInterval); st.ExpiresAt.Before(earliest) {
			st.ExpiresAt = earliest
		}
		return errors.Join(save(), w.clearMissingScopes(ctx, j))
	case errors.As(err, &paused): // for this character; the others go on
		st.ExpiresAt = paused.Until
		return errors.Join(ErrPaused, save())
	case errors.Is(err, tokens.ErrRevoked), errors.Is(err, store.ErrOptionOff), errors.Is(err, store.ErrOtherCorporation), ctx.Err() != nil:
		return err // not ESI's failure: nothing to back off from
	}
	st.Failures++
	st.ExpiresAt = now.Add(Backoff(st.Failures))
	st.LastError = err.Error()
	if len(st.LastError) > maxErrorText {
		st.LastError = st.LastError[:maxErrorText]
	}
	err = errors.Join(err, save())
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status == http.StatusForbidden && ep.Scope != "" && ep.Option != perms.Corporation { // there it is about roles
		err = errors.Join(err, db.ChangeTokenStatus(ctx, charID, c.RefreshTokenEnc, store.TokenOK, store.TokenMissingScopes))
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
	if len(perms.Missing(c)) > 0 {
		return nil
	}
	states, err := db.ListSyncState(ctx, charID)
	if err != nil {
		return err
	}
	for _, e := range w.endpoints {
		if e.Scope != "" && e.Option != perms.Corporation && slices.ContainsFunc(states, func(s store.SyncState) bool { return s.Endpoint == e.Name && s.LastError == refused }) {
			return nil
		}
	}
	return db.ChangeTokenStatus(ctx, charID, c.RefreshTokenEnc, store.TokenMissingScopes, store.TokenOK)
}

// request runs the endpoint. c is the character it asked for: with the sealed
// refresh token behind the access token, and in the corporation at that time.
func (w *Worker) request(ctx context.Context, j job, etag string) (meta esi.Meta, c store.Character, err error) {
	f := &Fetch{Store: j.sp.Store, Now: w.now(), w: w, sp: j.sp, ep: j.ep, etag: etag}
	if j.ep.Scope != "" {
		if f.tok, err = w.tok.AccessToken(ctx, j.sp, j.charID); err != nil {
			return meta, c, err
		}
	}
	if f.Char, err = j.sp.Store.GetCharacter(ctx, j.charID); err != nil { // after AccessToken, which may have rotated it
		return meta, c, err
	}
	meta, err = j.ep.Fetch(ctx, f)
	return meta, f.Char, err
}
