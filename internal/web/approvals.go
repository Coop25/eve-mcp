package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/actions"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	// actionTimeout ends an action before the HTTP server's write timeout does.
	actionTimeout = 45 * time.Second
	pastActions   = 30
)

type waitingKey struct{}

// withWaiting notes how many of the user's actions wait, for the menu.
func (s *server) withWaiting(r *http.Request, sp *accounts.Space) *http.Request {
	if r.Method != http.MethodGet || s.Local {
		return r
	}
	l, err := sp.Store.WaitingActions(r.Context(), s.now())
	if err != nil {
		s.log.Error("panel: waiting actions not counted", "err", err)
	}
	return r.WithContext(context.WithValue(r.Context(), waitingKey{}, len(l)))
}

func waitingOf(r *http.Request) int {
	n, _ := r.Context().Value(waitingKey{}).(int)
	return n
}

type waitingAction struct {
	ID, Character, Title string
	Lines                []actions.Line
	Asked, Void          time.Time
	Blocked              string // why it can't be approved
}

type pastAction struct {
	At                       time.Time
	Character, What, Summary string
	State                    verdict
	Result                   string
}

type approvalsData struct {
	Waiting []waitingAction
	Past    []pastAction
}

// actionStates are what became of an action, in people's words.
var actionStates = map[string]verdict{
	store.ActionRunning:  {"wait", "Being sent"},
	store.ActionDone:     {"good", "Done"},
	store.ActionFailed:   {"bad", "Not done"},
	store.ActionUnknown:  {"warn", "Unknown whether it was sent"},
	store.ActionRejected: {"wait", "Rejected"},
	store.ActionVoid:     {"wait", "Void: not answered within an hour"},
}

func (s *userPages) approvals(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	var d approvalsData
	now := s.now()
	chars, err := sp.Store.ListCharacters(r.Context())
	if err != nil {
		s.fail(w, "list characters", err)
		return
	}
	of := map[int64]store.Character{}
	for _, c := range chars {
		of[c.ID] = c
	}
	waiting, err := sp.Store.WaitingActions(r.Context(), now)
	if err != nil {
		s.fail(w, "list waiting actions", err)
		return
	}
	for _, a := range waiting {
		v := waitingAction{ID: a.ID, Character: security.Sanitize(of[a.CharacterID].Name), Asked: a.CreatedAt, Void: a.CreatedAt.Add(store.ActionLife)}
		b, err := actions.Load(a)
		if err != nil {
			v.Title, v.Blocked = "Something unreadable", "This can't be shown, so it can't be approved."
		} else {
			v.Title, v.Lines, v.Blocked = b.Kind().Title, b.Lines(), actions.Blocked(of[a.CharacterID], b.Kind())
		}
		d.Waiting = append(d.Waiting, v)
	}
	past, err := sp.Store.PastActions(r.Context(), now, pastActions)
	if err != nil {
		s.fail(w, "list past actions", err)
		return
	}
	for _, a := range past {
		v := pastAction{At: a.CreatedAt, Character: security.Sanitize(of[a.CharacterID].Name), What: "Something unreadable", State: actionStates[a.State], Result: a.Result}
		if b, err := actions.Load(a); err == nil {
			v.What, v.Summary = b.Kind().Title, b.Summary()
		}
		d.Past = append(d.Past, v)
	}
	s.render(w, r, "approvals", "Approvals", d)
}

// approve does what the page showed: the stored action, whatever else the
// form says. It goes on if the browser leaves, but never happens twice.
func (s *userPages) approve(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), actionTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	a, err := sp.Store.Action(ctx, r.PathValue("id"), s.now())
	if err != nil {
		s.undecided(w, r, err)
		return
	}
	if a.State == store.ActionWaiting {
		c, err := sp.Store.GetCharacter(ctx, a.CharacterID)
		if err != nil {
			s.undecided(w, r, err)
			return
		}
		if b, err := actions.Load(a); err != nil || actions.Blocked(c, b.Kind()) != "" {
			s.back(w, r, "/approvals", "action_blocked")
			return
		}
	}
	recorded := true
	call := func(ctx context.Context, charID int64, c syncer.Call) (esi.Meta, error) {
		return s.call(ctx, sp, charID, c)
	}
	state, err := actions.Approve(ctx, sp.Store, call, a.ID, s.now(), func(k actions.Kind) bool {
		recorded = s.sensitive(w, r, "action_approved", k.Title)
		return recorded
	})
	switch {
	case !recorded: // answered already
	case err != nil && state == "":
		s.undecided(w, r, err)
	case err != nil: // it ran, but that could not be stored; the page will say unknown
		s.log.Error("panel: result of an action not stored", "err", err)
		s.back(w, r, "/approvals", "action_"+state)
	default:
		s.back(w, r, "/approvals", "action_"+state)
	}
}

func (s *userPages) reject(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	a, err := sp.Store.RejectAction(r.Context(), r.PathValue("id"), s.now())
	if err != nil {
		s.undecided(w, r, err)
		return
	}
	title := a.Kind
	if b, err := actions.Load(a); err == nil {
		title = b.Kind().Title
	}
	s.note(r, security.AuditEntry{UserID: sp.UserID(), Tool: "(action_rejected)", Outcome: "requested", Args: title})
	s.back(w, r, "/approvals", "action_rejected")
}

// undecided answers when an action could not be decided on.
func (s *userPages) undecided(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrDecided):
		s.back(w, r, "/approvals", "action_decided")
	case errors.Is(err, store.ErrOptionOff):
		s.back(w, r, "/approvals", "action_blocked")
	default:
		s.fail(w, "decide on an action", err)
	}
}
