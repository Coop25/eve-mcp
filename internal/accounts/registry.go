// Package accounts knows who the server's users are and keeps them apart. It
// is the only package that deals with several users; see Space for what the
// rest gets.
package accounts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	sharedFile  = "eve-mcp.db"
	refFile     = "eve-items.db"
	usersDir    = "users"
	adminName   = "Admin"
	maxNameLen  = 50
	revokeLimit = 30 * time.Second // for all of a removed user's characters
)

// ErrAdmin is returned for what cannot be done to the admin.
var ErrAdmin = errors.New("accounts: not possible for the admin")

// InputError says what is wrong with something the admin typed.
type InputError string

func (e InputError) Error() string { return string(e) }

// User is one user of the server.
type User = store.UserRow

// NewUser is what the admin says about a member.
type NewUser struct{ Name, DiscordID string }

// Options are what Open needs.
type Options struct {
	Dir            string   // holds every database
	Key            [32]byte // EVE_MCP_SECRET_KEY
	AdminDiscordID string
	Revoke         func(ctx context.Context, refreshToken string) error // ends a grant at EVE
	Alert          func(kind string, fields map[string]string)
	Log            *slog.Logger
	Now            func() time.Time // nil is time.Now
}

// Registry is all the users.
type Registry struct {
	o        Options
	st       *store.Shared
	tokenKey []byte

	// mu guards spaces, and holds a change of who may do what together with
	// its effect on their space, so that no older decision is applied later.
	mu     sync.Mutex
	spaces map[string]*Space
}

// OpenShared opens the shared database in dir.
func OpenShared(dir string, key [32]byte) (*store.Shared, error) {
	return store.OpenShared(filepath.Join(dir, sharedFile), secret.Derive(key, "file shared"))
}

// OpenRef opens EVE's reference data in dir.
func OpenRef(dir string) (*store.Ref, error) { return store.OpenRef(filepath.Join(dir, refFile)) }

func (o Options) userKey(userID string) []byte { return secret.Derive(o.Key, "file user "+userID) }

// Open puts a restored backup in place, opens the databases in o.Dir, makes the admin as the options say, and
// finishes removals that were interrupted. A user whose file is unusable does
// not keep the others from being served.
func Open(ctx context.Context, o Options) (*Registry, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if err := swapIn(o.Dir, o.Now(), o.Log, func() error { return nil }); err != nil {
		return nil, fmt.Errorf("put the restored backup in place: %w", err)
	}
	st, err := OpenShared(o.Dir, o.Key)
	if err != nil {
		return nil, err
	}
	r := &Registry{o: o, st: st, tokenKey: secret.Derive(o.Key, "mcp tokens"), spaces: map[string]*Space{}}
	if err := r.start(ctx); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *Registry) start(ctx context.Context) error {
	if err := r.ensureAdmin(ctx); err != nil {
		return err
	}
	users, err := r.st.ListUsers(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, u := range users {
		known[u.ID+".db"] = true
		if u.Removing {
			if err := r.finishRemoval(ctx, u); err != nil {
				r.o.Log.Error("a user's removal is not finished", "user", u.ID, "err", err)
			}
			continue
		}
		if _, err := r.Space(ctx, u.ID); err != nil {
			r.o.Log.Error("a user's database cannot be used", "user", u.ID, "err", err)
			r.o.Alert("user_file_unusable", map[string]string{"user": u.Name})
		}
	}
	files, err := filepath.Glob(filepath.Join(r.o.Dir, usersDir, "*.db"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if !known[filepath.Base(f)] {
			r.o.Log.Warn("a database belongs to no user; it is left alone", "file", filepath.Base(f))
			r.o.Alert("user_file_unknown", map[string]string{"file": filepath.Base(f)})
		}
	}
	return nil
}

func (r *Registry) ensureAdmin(ctx context.Context) error {
	users, err := r.st.ListUsers(ctx)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(users, func(u User) bool { return u.Admin }); i >= 0 {
		u := users[i]
		if u.DiscordID == r.o.AdminDiscordID {
			return nil
		}
		return adminClash(r.st.EditUser(ctx, u.ID, u.Name, r.o.AdminDiscordID))
	}
	return adminClash(r.create(ctx, User{Name: adminName, DiscordID: r.o.AdminDiscordID, Admin: true}))
}

// adminClash names the setting behind a value that a member already has.
func adminClash(err error) error {
	var used store.ErrInUse
	if !errors.As(err, &used) {
		return err
	}
	return errors.New("DISCORD_OWNER_ID belongs to a member; remove or edit that member first")
}

// create makes a user and their file. The file comes first: one without a
// user is only reported at the next start, a user without one is broken.
func (r *Registry) create(ctx context.Context, u User) error {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	u.ID, u.AddedAt = hex.EncodeToString(id), r.o.Now()
	st, err := store.CreateUser(r.path(u.ID), u.ID, r.o.userKey(u.ID))
	if err != nil {
		return err
	}
	if err := st.Close(); err != nil {
		return err
	}
	if err := r.st.AddUser(ctx, u); err != nil {
		return errors.Join(err, r.deleteFiles(u.ID))
	}
	return nil
}

func (r *Registry) path(userID string) string {
	return r.o.path(userID)
}

func (r *Registry) deleteFiles(userID string) error {
	var errs []error
	for _, suffix := range []string{"-journal", ""} { // the main file last, so a failure is retried
		if err := os.Remove(r.path(userID) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close closes every database. Nothing may use a Space afterwards.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, sp := range r.spaces {
		sp.halt(store.WriteTokens)
		_ = sp.Store.Close()
		delete(r.spaces, id)
	}
	_ = r.st.Close()
}

// Shared is the database that belongs to no user.
func (r *Registry) Shared() *store.Shared { return r.st }

// Get finds a user by ID. Like ByDiscord it does not find one who is being
// removed.
func (r *Registry) Get(ctx context.Context, id string) (User, bool, error) {
	return r.find(ctx, store.ByID, id)
}

// ByDiscord finds the user with that Discord account.
func (r *Registry) ByDiscord(ctx context.Context, discordID string) (User, bool, error) {
	return r.find(ctx, store.ByDiscord, discordID)
}

func (r *Registry) find(ctx context.Context, key store.UserKey, v string) (User, bool, error) {
	u, ok, err := r.st.UserBy(ctx, key, v)
	if err != nil || !ok || u.Removing {
		return User{}, false, err
	}
	return u, true, nil
}

// List returns every user, the admin first.
func (r *Registry) List(ctx context.Context) ([]User, error) { return r.st.ListUsers(ctx) }

// MayUsePanel reports whether u, just read, may use the panel.
func (r *Registry) MayUsePanel(ctx context.Context, u User) (bool, error) {
	cut, err := r.st.CutOff(ctx)
	return err == nil && active(u, cut), err
}

// MayUseMCP reports whether u, just read, may use MCP. A cut-off closes it for
// the admin too.
func (r *Registry) MayUseMCP(ctx context.Context, u User) (bool, error) {
	cut, err := r.st.CutOff(ctx)
	return err == nil && !cut && active(u, cut), err
}

func active(u User, cut bool) bool { return !u.Suspended && !u.Removing && (u.Admin || !cut) }

// Space returns a user's space, opening it on first use.
func (r *Registry) Space(ctx context.Context, userID string) (*Space, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sp := r.spaces[userID]; sp != nil {
		return sp, nil
	}
	u, ok, err := r.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrNotFound
	}
	cut, err := r.st.CutOff(ctx)
	if err != nil {
		return nil, err
	}
	sp, err := r.open(ctx, u)
	if err == nil {
		apply(sp, u, cut)
	}
	return sp, err
}

func apply(sp *Space, u User, cut bool) {
	if active(u, cut) {
		sp.revive()
	} else {
		sp.halt(store.WriteTokens)
	}
}

// open opens a user's file. The caller holds mu.
func (r *Registry) open(ctx context.Context, u User) (*Space, error) {
	box, err := secret.ForUser(r.o.Key, u.ID)
	if err != nil {
		return nil, err
	}
	st, err := store.OpenUser(r.path(u.ID), u.ID, r.o.userKey(u.ID))
	if err != nil {
		return nil, err
	}
	if err := r.reconcile(ctx, u, st); err != nil {
		_ = st.Close()
		return nil, err
	}
	sp := newSpace(u.ID, st, box, r.st)
	r.spaces[u.ID] = sp
	return sp, nil
}

// reconcile matches a user's claims with the characters in their file. They
// differ after a crash or when files of different ages were restored.
func (r *Registry) reconcile(ctx context.Context, u User, st *store.User) error {
	chars, err := st.ListCharacters(ctx)
	if err != nil {
		return err
	}
	claims, err := r.st.Claims(ctx, u.ID)
	if err != nil {
		return err
	}
	var hide []int64
	for _, c := range chars {
		_, err := r.st.Claim(ctx, c.ID, u.ID)
		if errors.Is(err, store.ErrClaimed) {
			hide = append(hide, c.ID)
			r.o.Log.Warn("a character is another user's; it is not served", "user", u.ID, "character", c.ID)
			r.o.Alert("character_claim_conflict", map[string]string{"user": u.Name})
		} else if err != nil {
			return err
		}
	}
	st.Hide(hide)
	for _, id := range claims {
		if !slices.ContainsFunc(chars, func(c store.Character) bool { return c.ID == id }) {
			if err := r.st.Release(ctx, id, u.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Active returns the spaces of everybody whose data may be synced, the admin
// first. It also puts into effect what changed in the database since the last
// call, which is how "eve-mcp cut-off" reaches a running server.
func (r *Registry) Active(ctx context.Context) ([]*Space, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	users, err := r.st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	cut, err := r.st.CutOff(ctx)
	if err != nil {
		return nil, err
	}
	var out []*Space
	for _, u := range users {
		sp := r.spaces[u.ID]
		if u.Removing || sp == nil { // unusable, or not opened since it was added
			if u.Removing || !active(u, cut) {
				continue
			}
			if sp, err = r.open(ctx, u); err != nil {
				continue // reported at the start
			}
		}
		apply(sp, u, cut)
		if active(u, cut) {
			out = append(out, sp)
		}
	}
	return out, nil
}

// Watch calls Active again and again until ctx ends, so that a change made by
// another process takes effect even while no sync is due.
func (r *Registry) Watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := r.Active(ctx); err != nil && ctx.Err() == nil {
			r.o.Log.Error("users not read", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

var discordIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

func (n NewUser) checked() (NewUser, error) {
	n.Name = strings.TrimSpace(security.Sanitize(n.Name))
	n.DiscordID = strings.TrimSpace(n.DiscordID)
	if n.Name == "" || utf8.RuneCountInString(n.Name) > maxNameLen {
		return n, InputError(fmt.Sprintf("The name must have 1 to %d characters.", maxNameLen))
	}
	if !discordIDPattern.MatchString(n.DiscordID) {
		return n, InputError("The Discord ID must be the number from Copy User ID, not a name.")
	}
	return n, nil
}

func inputError(err error) error {
	var used store.ErrInUse
	if errors.As(err, &used) {
		return InputError("That " + used.What + " already belongs to a user.")
	}
	return err
}

// Add adds a member. An InputError says what to correct.
func (r *Registry) Add(ctx context.Context, n NewUser) error {
	n, err := n.checked()
	if err != nil {
		return err
	}
	return inputError(r.create(ctx, User{Name: n.Name, DiscordID: n.DiscordID}))
}

// member finds a user who is not the admin.
func (r *Registry) member(ctx context.Context, id string) (User, error) {
	u, ok, err := r.Get(ctx, id)
	switch {
	case err != nil:
		return u, err
	case !ok:
		return u, store.ErrNotFound
	case u.Admin:
		return u, ErrAdmin
	}
	return u, nil
}

// Rename changes a member's name and ends their panel sessions. Their Discord
// account cannot be changed: whoever has it gets their data, and the admin
// could put in one of their own (SEC-73).
func (r *Registry) Rename(ctx context.Context, id, name string) error {
	u, err := r.member(ctx, id)
	if err != nil {
		return err
	}
	n, err := NewUser{Name: name, DiscordID: u.DiscordID}.checked()
	if err != nil {
		return err
	}
	return inputError(r.st.EditUser(ctx, id, n.Name, n.DiscordID))
}

// Suspend stops a member at once: panel, MCP and syncing.
func (r *Registry) Suspend(ctx context.Context, id string) error { return r.suspend(ctx, id, true) }

// Restore undoes Suspend.
func (r *Registry) Restore(ctx context.Context, id string) error { return r.suspend(ctx, id, false) }

func (r *Registry) suspend(ctx context.Context, id string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, err := r.member(ctx, id)
	if err != nil || u.Suspended == on {
		return err
	}
	if err := r.st.SetSuspended(ctx, id, on); err != nil {
		return err
	}
	u.Suspended = on
	if sp := r.spaces[id]; sp != nil {
		cut, err := r.st.CutOff(ctx)
		if err != nil {
			cut = true // stopped until Active knows better
		}
		apply(sp, u, cut)
	}
	return nil
}

// CutOff stops every member and all of MCP, or ends that.
func (r *Registry) CutOff(ctx context.Context, on bool) error {
	if err := r.st.SetCutOff(ctx, on); err != nil {
		return err
	}
	_, err := r.Active(ctx)
	return err
}

// Remove deletes a member and all their data and revokes their grants at EVE.
// They are locked out from the start, whatever happens later.
func (r *Registry) Remove(ctx context.Context, id string) error {
	ctx = context.WithoutCancel(ctx)
	r.mu.Lock()
	u, err := r.member(ctx, id)
	if err == nil {
		err = r.st.SetRemoving(ctx, id)
	}
	if sp := r.spaces[id]; sp != nil && err == nil {
		sp.halt(store.WriteNothing)
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.finishRemoval(ctx, u)
}

func (r *Registry) finishRemoval(ctx context.Context, u User) error {
	r.mu.Lock()
	sp, err := r.spaces[u.ID], error(nil)
	if sp == nil {
		if sp, err = r.open(ctx, u); err != nil {
			r.o.Log.Warn("removed user's grants cannot be revoked", "user", u.ID, "err", err)
			sp = nil
		}
	}
	delete(r.spaces, u.ID)
	r.mu.Unlock()
	if sp != nil {
		sp.halt(store.WriteNothing)
		r.revokeAll(ctx, sp)
		if err := sp.Store.Close(); err != nil {
			return err
		}
	}
	if err := r.deleteFiles(u.ID); err != nil {
		return err
	}
	return r.st.DeleteUser(ctx, u.ID)
}

// revokeAll ends a user's grants at EVE as far as EVE answers in time.
func (r *Registry) revokeAll(ctx context.Context, sp *Space) {
	ctx, cancel := context.WithTimeout(ctx, revokeLimit)
	defer cancel()
	chars, err := sp.Store.ListCharacters(ctx)
	if err != nil {
		r.o.Log.Warn("removed user's grants not revoked", "user", sp.id, "err", err)
	}
	for _, c := range chars {
		token, err := sp.Box.Open(c.RefreshTokenEnc)
		if err == nil {
			err = r.o.Revoke(ctx, string(token))
		}
		if err != nil {
			r.o.Log.Warn("removed user's grant was not revoked at EVE", "character", c.ID, "err", err)
		}
	}
}
