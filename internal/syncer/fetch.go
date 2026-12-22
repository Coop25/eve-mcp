package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/tokens"
)

const (
	pagesAtOnce = 4
	// maxPages stops at an amount of data nobody has.
	maxPages = 500
	// Names of characters and structures can change, and EVE may answer later
	// what it did not today, such as after getting docking rights.
	nameLife    = 30 * 24 * time.Hour
	unknownLife = 24 * time.Hour
	// firstStructure is where the IDs of player structures begin. Items have
	// such IDs too: don't ask for their names.
	firstStructure = 1_000_000_000_000
	// maxFailedNames is how many structures may fail in one go.
	maxFailedNames = 3
)

// Fetch is one run of an endpoint.
type Fetch struct {
	Char  store.Character
	Store *store.User
	Now   time.Time

	w    *Worker
	sp   *accounts.Space
	ep   Endpoint
	etag string
	tok  string
}

// Owner is the ID the endpoint's paths are about: the corporation's for
// corporation data, else the character's.
func (f *Fetch) Owner() int64 {
	if f.ep.Option == perms.Corporation {
		return f.Char.CorporationID
	}
	return f.Char.ID
}

// base is what the paths about the Owner begin with.
func (f *Fetch) base() string {
	if f.ep.Option == perms.Corporation {
		return fmt.Sprintf("/corporations/%d", f.Owner())
	}
	return fmt.Sprintf("/characters/%d", f.Owner())
}

// ofCorp is the corporation the data is of: nothing for other data.
func ofCorp(ep Endpoint, c store.Character) []int64 {
	if ep.Option == perms.Corporation {
		return []int64{c.CorporationID}
	}
	return nil
}

// Get requests a path.
func (f *Fetch) Get(ctx context.Context, path string, out any) (esi.Meta, error) {
	return f.w.esi.Do(ctx, esi.Request{Path: path, Character: f.Char.ID, Token: f.tok, Out: out})
}

// Post is Get for the few reads that take a body.
func (f *Fetch) Post(ctx context.Context, path string, body, out any) (esi.Meta, error) {
	return f.w.esi.Do(ctx, esi.Request{Method: http.MethodPost, Path: path, Character: f.Char.ID, Token: f.tok, Body: body, Out: out})
}

// first says whether the endpoint never succeeded before.
func (f *Fetch) first(ctx context.Context) (bool, error) {
	st, _, err := f.Store.GetSyncState(ctx, f.Char.ID, f.ep.Name)
	return st.LastOK.IsZero(), err
}

// Put stores v as the endpoint's document.
func (f *Fetch) Put(ctx context.Context, v any) error {
	return f.Store.PutDocument(ctx, f.Char.ID, f.ep.Option, f.ep.Name, v, f.Now, ofCorp(f.ep, f.Char)...)
}

// Record adds to one of the endpoint's Kinds.
func (f *Fetch) Record(ctx context.Context, kind string, list []store.Record) error {
	if !slices.Contains(f.ep.Kinds, kind) {
		return fmt.Errorf("syncer: %s does not declare the kind %s", f.ep.Name, kind)
	}
	_, err := f.Store.PutRecords(ctx, f.Char.ID, f.ep.Option, kind, list, ofCorp(f.ep, f.Char)...)
	return err
}

// Names is Worker.Names with the fetch's character.
func (f *Fetch) Names(ctx context.Context, ids []int64) (map[int64]store.Name, error) {
	return f.w.Names(ctx, f.sp, f.Char.ID, ids)
}

// Pages requests every page of a path.
func Pages[T any](ctx context.Context, f *Fetch, path string) ([]T, esi.Meta, error) {
	var first []T
	meta, err := f.Get(ctx, path, &first)
	if err != nil || meta.Pages <= 1 {
		return first, meta, err
	}
	if meta.Pages > maxPages {
		return nil, meta, fmt.Errorf("syncer: %d pages", meta.Pages)
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	pages := make([][]T, meta.Pages)
	pages[0] = first
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pagesAtOnce)
	for i := 1; i < meta.Pages; i++ {
		g.Go(func() error {
			_, err := f.Get(gctx, fmt.Sprintf("%s%spage=%d", path, sep, i+1), &pages[i])
			var se *esi.StatusError
			if errors.As(err, &se) && se.Status == http.StatusNotFound { // the list got shorter meanwhile
				return nil
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, meta, err
	}
	return slices.Concat(pages...), meta, nil
}

// one requests a path that has the owner's ID in it, with the ETag of last
// time, and hands a changed answer to apply.
func one[T any](path string, apply func(ctx context.Context, f *Fetch, v *T) error) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (esi.Meta, error) {
		v := new(T)
		meta, err := f.w.esi.Do(ctx, esi.Request{Path: fmt.Sprintf(path, f.Owner()), Character: f.Char.ID, Token: f.tok, ETag: f.etag, Out: v})
		if err != nil || meta.NotModified {
			return meta, err
		}
		return meta, apply(ctx, f, v)
	}
}

// doc stores the answer, a T, as the endpoint's document.
func doc[T any](path string) func(context.Context, *Fetch) (esi.Meta, error) {
	return one(path, func(ctx context.Context, f *Fetch, v *T) error { return f.Put(ctx, v) })
}

// characterDoc is doc for the one path of corporation data about the character.
func characterDoc[T any](path string) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (esi.Meta, error) {
		v := new(T)
		meta, err := f.Get(ctx, fmt.Sprintf(path, f.Char.ID), v)
		if err != nil {
			return meta, err
		}
		meta.ETag = ""
		return meta, f.Put(ctx, v)
	}
}

// pagedDoc stores all pages as the endpoint's document, a []T.
func pagedDoc[T any](path string) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (esi.Meta, error) {
		list, meta, err := Pages[T](ctx, f, fmt.Sprintf(path, f.Owner()))
		if err != nil {
			return meta, err
		}
		meta.ETag = "" // of the first page only
		if list == nil {
			list = []T{}
		}
		return meta, f.Put(ctx, list)
	}
}

// history keeps every entry of all pages, as records of kind, forever. key is
// an entry's ID and time.
func history[T any](path, kind string, key func(T) (int64, time.Time)) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (esi.Meta, error) {
		list, meta, err := Pages[T](ctx, f, fmt.Sprintf(path, f.Owner()))
		if err != nil {
			return meta, err
		}
		meta.ETag = ""
		records, err := recordsOf(list, key)
		if err != nil {
			return meta, err
		}
		return meta, f.Record(ctx, kind, records)
	}
}

func recordsOf[T any](list []T, key func(T) (int64, time.Time)) ([]store.Record, error) {
	out := make([]store.Record, len(list))
	for i, e := range list {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out[i].ID, out[i].At = key(e)
		out[i].Body = b
	}
	return out, nil
}

// Call is one request a tool makes for a character right now. Nothing of it is
// stored.
type Call struct {
	Option, Scope string // both needed; Option may be ""
	Method, Path  string // Method "" is GET
	Body, Out     any
}

// ErrNotAllowed means that a character lacks the option or the permission.
var ErrNotAllowed = errors.New("syncer: the character does not have the option or permission for this")

// ErrNotSent means that a request never went to EVE.
var ErrNotSent = errors.New("syncer: not sent")

// Call makes a request with a character's token.
func (w *Worker) Call(ctx context.Context, sp *accounts.Space, charID int64, r Call) (esi.Meta, error) {
	ctx, cancel := sp.Bind(ctx)
	defer cancel()
	c, err := sp.Store.GetCharacter(ctx, charID)
	if err != nil {
		return esi.Meta{}, err
	}
	if c.TokenStatus == store.TokenRevoked {
		return esi.Meta{}, tokens.ErrRevoked
	}
	if r.Scope == "" || !perms.On(c, r.Option) || !slices.Contains(c.Scopes, r.Scope) {
		return esi.Meta{}, ErrNotAllowed
	}
	tok, err := w.tok.AccessToken(ctx, sp, charID)
	if err != nil {
		return esi.Meta{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return w.esi.Do(ctx, esi.Request{Method: r.Method, Path: r.Path, Character: charID, Token: tok, Body: r.Body, Out: r.Out})
}

// Public makes a request that needs no character.
func (w *Worker) Public(ctx context.Context, method, path string, body, out any) (esi.Meta, error) {
	return w.esi.Do(ctx, esi.Request{Method: method, Path: path, Body: body, Out: out})
}

// Names tells what IDs stand for: characters, corporations, alliances,
// stations, systems, structures and so on, but not items. What is not stored
// yet is asked for, a structure's name with charID's token. The result has
// every ID; Name is "" when EVE does not say. An error comes with what is
// known without EVE.
func (w *Worker) Names(ctx context.Context, sp *accounts.Space, charID int64, ids []int64) (map[int64]store.Name, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id int64) bool { return id <= 0 })
	have, err := sp.Store.Names(ctx, ids)
	if err != nil {
		return nil, err
	}
	now := w.now()
	var plain, structures []int64
	for _, id := range ids {
		n, ok := have[id]
		life := nameLife
		if n.Name == "" {
			life = unknownLife
		}
		if ok && now.Sub(n.UpdatedAt) < life {
			continue
		}
		if !ok {
			have[id] = store.Name{ID: id}
		}
		if id >= firstStructure {
			structures = append(structures, id)
		} else {
			plain = append(plain, id)
		}
	}
	var fresh []store.Name
	var errs []error
	if len(plain) > 0 {
		got, err := w.esi.Names(ctx, plain)
		errs = append(errs, err)
		found := map[int64]esi.Named{}
		for _, g := range got {
			found[g.ID] = g
		}
		for _, id := range plain {
			if g, ok := found[id]; ok || err == nil { // else it may have one all the same
				fresh = append(fresh, store.Name{ID: id, Name: g.Name, Category: g.Category, UpdatedAt: now})
			}
		}
	}
	failed := 0
	for _, id := range structures {
		if w.refusals.has(sp.UserID(), charID, id, now) {
			continue
		}
		n := store.Name{ID: id, Category: "structure", UpdatedAt: now}
		var s struct {
			Name     string `json:"name"`
			SystemID int64  `json:"solar_system_id"`
		}
		_, err := w.Call(ctx, sp, charID, Call{Scope: "esi-universe.read_structures.v1", Path: fmt.Sprintf("/universe/structures/%d", id), Out: &s})
		var se *esi.StatusError
		switch {
		case err == nil:
			n.Name, n.SystemID = s.Name, s.SystemID
			fresh = append(fresh, n)
			continue
		case !errors.As(err, &se):
			errs = append(errs, err)
			failed = maxFailedNames // the others would fail too
		case se.Status == http.StatusForbidden, se.Status == http.StatusNotFound:
			// Another of the user's characters may be allowed to see it, so
			// this is not stored for all of them.
			w.refusals.add(sp.UserID(), charID, id, now)
			continue
		default:
			errs = append(errs, err)
			failed++
		}
		if failed >= maxFailedNames {
			break
		}
	}
	for _, n := range fresh {
		have[n.ID] = n
	}
	if len(fresh) > 0 {
		// Also what was found before the time was up.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		errs = append(errs, sp.Store.PutNames(sctx, fresh))
		cancel()
	}
	return have, errors.Join(errs...)
}

// SetOptions changes a character's options and deletes the data of those
// turned off.
func SetOptions(ctx context.Context, sp *accounts.Space, c store.Character, options []string) error {
	var gone store.Synced
	for _, ep := range Endpoints {
		if ep.Option != "" && !slices.Contains(options, ep.Option) {
			gone.Endpoints, gone.Kinds = append(gone.Endpoints, ep.Name), append(gone.Kinds, ep.Kinds...)
		}
	}
	return sp.Store.SetOptions(ctx, c.ID, options, gone)
}

// ofCorporation is the data that is about a character's corporation.
func ofCorporation(all []Endpoint) (s store.Synced) {
	for _, ep := range all {
		if ep.Option == perms.Corporation {
			s.Endpoints, s.Kinds = append(s.Endpoints, ep.Name), append(s.Kinds, ep.Kinds...)
		}
	}
	return s
}

// Applies reports whether an endpoint is for a character at all: its option is
// on, and the character has a role in its corporation that EVE wants for it.
func Applies(ctx context.Context, st *store.User, c store.Character, ep Endpoint) bool {
	return len(Applying(ctx, st, c, []Endpoint{ep})) == 1
}

// Applying are those of the endpoints that are for a character. It reads the
// character's roles once at most.
func Applying(ctx context.Context, st *store.User, c store.Character, all []Endpoint) (out []Endpoint) {
	roles := sync.OnceValue(func() []string {
		var r Roles
		if _, err := st.Document(ctx, c.ID, rolesDoc, &r); err != nil {
			return nil
		}
		return r.Roles
	})
	for _, ep := range all {
		switch {
		case !perms.On(c, ep.Option):
		case ep.Option != perms.Corporation, ep.Name == rolesDoc:
			out = append(out, ep)
		case c.CorporationID < firstPlayerCorp: // not known yet, or an NPC corporation
		case len(ep.Roles) == 0, slices.ContainsFunc(ep.Roles, func(want string) bool { return slices.Contains(roles(), want) }):
			out = append(out, ep)
		}
	}
	return out
}

// NextDue is when an endpoint is fetched again by itself.
func NextDue(ep Endpoint, st store.SyncState) time.Time {
	if st.Failures > 0 || st.LastOK.IsZero() {
		return st.ExpiresAt
	}
	if t := st.LastOK.Add(ep.Every); t.After(st.ExpiresAt) {
		return t
	}
	return st.ExpiresAt
}

// Find returns an endpoint by name.
func Find(name string) (Endpoint, bool) {
	i := slices.IndexFunc(Endpoints, func(e Endpoint) bool { return e.Name == name })
	if i < 0 {
		return Endpoint{}, false
	}
	return Endpoints[i], true
}
