// Package actions is what can be done in the game: what each kind of action
// needs, sends, and how it is shown to the person who decides on it. What is
// shown and what is sent both follow from the stored body alone.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
	"github.com/Coop25/eve-mcp/internal/tokens"
)

// Problem is why an action cannot be asked for, for the caller to read.
type Problem string

func (p Problem) Error() string { return string(p) }

func problemf(format string, args ...any) error { return Problem(fmt.Sprintf(format, args...)) }

// Kind is what all actions of one kind have in common.
type Kind struct {
	Name, Title   string
	Option, Scope string // both needed
	Direct        bool   // runs without being approved
}

// Line is one fact about an action.
type Line struct {
	Label, Text string
	Long        bool // text somebody wrote, maybe of many lines
	Warn        bool
}

// Body is one action, ready to be sent. It is stored as JSON.
type Body interface {
	Kind() Kind
	// Lines say all that will be sent, and to whom.
	Lines() []Line
	// Summary is one line about it.
	Summary() string
	check() error
	requests(charID int64) []request
}

// request is one call to EVE; the kind has the rest.
type request struct {
	method, path string
	body         any
}

// bodies make an empty body by the name of its kind.
var bodies = map[string]func() Body{}

func register(list ...func() Body) struct{} {
	for _, f := range list {
		bodies[f().Kind().Name] = f
	}
	return struct{}{}
}

// Call makes a request for a character. It checks the option and permission.
type Call func(ctx context.Context, charID int64, r syncer.Call) (esi.Meta, error)

// Blocked is why a character cannot do this kind now, or "".
func Blocked(c store.Character, k Kind) string {
	switch {
	case !perms.On(c, k.Option):
		return "This is turned off for the character."
	case c.TokenStatus == store.TokenRevoked || !slices.Contains(c.Scopes, k.Scope):
		return "The character has to be authorized again first: EVE has not given permission for this."
	}
	return ""
}

func pack(charID int64, b Body, direct bool) (store.Action, error) {
	k := b.Kind()
	if k.Direct != direct {
		return store.Action{}, fmt.Errorf("actions: %s: direct is %v", k.Name, k.Direct)
	}
	if err := b.check(); err != nil {
		return store.Action{}, err
	}
	j, err := json.Marshal(b)
	return store.Action{CharacterID: charID, Option: k.Option, Kind: k.Name, Body: j}, err
}

// Ask puts an action down for the user to decide on. Nothing is sent.
func Ask(ctx context.Context, st *store.User, charID int64, b Body, now time.Time) error {
	a, err := pack(charID, b, false)
	if err != nil {
		return err
	}
	err = st.AskAction(ctx, a, now)
	if errors.Is(err, store.ErrTooMany) {
		return Problem("too many actions are waiting for a decision already; some have to be decided first")
	}
	return err
}

// Do runs an action that needs no approval.
func Do(ctx context.Context, st *store.User, call Call, charID int64, b Body, now time.Time) (state, result string, err error) {
	a, err := pack(charID, b, true)
	if err != nil {
		return "", "", err
	}
	id, err := st.StartAction(ctx, a, now)
	if errors.Is(err, store.ErrTooMany) {
		return "", "", Problem("too many of these in the last hour; try again later")
	}
	if err != nil {
		return "", "", err
	}
	state, result = run(ctx, call, charID, b)
	return state, result, st.FinishAction(context.WithoutCancel(ctx), id, state, result)
}

// Load reads an action's body and checks it again.
func Load(a store.Action) (Body, error) {
	f := bodies[a.Kind]
	if f == nil {
		return nil, errors.New("actions: unknown kind")
	}
	b := f()
	dec := json.NewDecoder(bytes.NewReader(a.Body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(b); err != nil {
		return nil, errors.New("actions: the stored body is not readable")
	}
	if b.Kind().Name != a.Kind || b.Kind().Option != a.Option {
		return nil, errors.New("actions: the stored body is of another kind")
	}
	return b, b.check()
}

// Approve runs a waiting action, once: whoever comes second gets
// store.ErrDecided. record is called before anything is sent; if it says
// false, nothing is.
func Approve(ctx context.Context, st *store.User, call Call, id string, now time.Time, record func(Kind) bool) (state string, err error) {
	a, err := st.ClaimAction(ctx, id, now)
	if err != nil {
		return "", err
	}
	state, result := store.ActionFailed, "Nothing was sent: the action could not be read."
	if b, err := Load(a); err == nil {
		if result = "Nothing was sent: the decision could not be recorded."; record(b.Kind()) {
			state, result = run(ctx, call, a.CharacterID, b)
		}
	}
	return state, st.FinishAction(context.WithoutCancel(ctx), id, state, result)
}

func run(ctx context.Context, call Call, charID int64, b Body) (state, result string) {
	k := b.Kind()
	list := b.requests(charID)
	for i, r := range list {
		_, err := call(ctx, charID, syncer.Call{Option: k.Option, Scope: k.Scope, Method: r.method, Path: r.path, Body: r.body})
		if err == nil {
			continue
		}
		state, result = failure(err)
		if len(list) > 1 {
			result = fmt.Sprintf("Done for %d of %d, then stopped. %s", i, len(list), result)
		}
		return state, result
	}
	return store.ActionDone, ""
}

// failure tells what certainly did not happen from what may have.
func failure(err error) (state, result string) {
	var se *esi.StatusError
	switch {
	case errors.Is(err, syncer.ErrNotAllowed), errors.Is(err, tokens.ErrRevoked), errors.Is(err, store.ErrNotFound):
		return store.ActionFailed, "Not sent: the character does not have the option or EVE's permission for this any more."
	case errors.Is(err, syncer.ErrNotSent):
		return store.ActionFailed, "Not sent: EVE's sign-in did not answer. Try again in a few minutes."
	case errors.As(err, new(*esi.PausedError)):
		return store.ActionFailed, "Not sent: EVE is limiting requests right now."
	case errors.As(err, &se) && strings.Contains(se.Body, "ContactCostNotApproved"):
		return store.ActionFailed, "EVE refused it: a recipient charges for mail from strangers (CSPA), and this server never agrees to pay."
	case errors.As(err, &se) && se.Status >= 400 && se.Status < 500:
		var e struct{ Error string }
		_ = json.Unmarshal([]byte(se.Body), &e)
		if e.Error = security.Sanitize(e.Error); e.Error != "" {
			e.Error = ": " + e.Error
		}
		return store.ActionFailed, fmt.Sprintf("EVE refused it (HTTP %d)%s", se.Status, e.Error)
	}
	return store.ActionUnknown, "EVE gave no clear answer, so nobody knows whether this happened. Look in the game before trying again."
}

func post(path string, body any) request { return request{http.MethodPost, path, body} }
func put(path string, body any) request  { return request{http.MethodPut, path, body} }
func del(format string, args ...any) request {
	return request{http.MethodDelete, fmt.Sprintf(format, args...), nil}
}
