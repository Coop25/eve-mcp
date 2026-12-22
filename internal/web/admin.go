package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// members is the part of accounts.Registry the admin needs. The rest of it
// leads to people's data.
type members interface {
	List(ctx context.Context) ([]accounts.User, error)
	Get(ctx context.Context, id string) (accounts.User, bool, error)
	Add(ctx context.Context, n accounts.NewUser) error
	Rename(ctx context.Context, id, name string) error
	Suspend(ctx context.Context, id string) error
	Restore(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Disconnect(ctx context.Context, id string) error
	DisconnectAll(ctx context.Context) error
	CutOff(ctx context.Context, on bool) error
}

// adminPages are the pages about the server and its users. They have no way
// to anybody's space.
type adminPages struct {
	*view
	users members
	state interface {
		CutOff(ctx context.Context) (bool, error)
		LastBackup(ctx context.Context) (time.Time, error)
	}
	audit *security.Audit
	bans  *security.Bans
	items interface {
		RefBuild(ctx context.Context) (string, error)
	}
	version  string
	alertsOn bool
}

type peopleData struct {
	Local, CutOff bool
	Problem       string
	Users         []accounts.User
	Open          string           // the ID of whom this is about, "" for a new user
	Typed         accounts.NewUser // what was typed, to be corrected
}

func (s *adminPages) people(w http.ResponseWriter, r *http.Request) {
	s.show(w, r, http.StatusOK, peopleData{})
}

func (s *adminPages) show(w http.ResponseWriter, r *http.Request, status int, d peopleData) {
	var err error
	if d.Users, err = s.users.List(r.Context()); err != nil {
		s.fail(w, "list users", err)
		return
	}
	if d.CutOff, err = s.state.CutOff(r.Context()); err != nil {
		s.fail(w, "read cut-off", err)
		return
	}
	d.Local = s.local
	s.renderStatus(w, r, status, "people", "People", d)
}

// done answers an action: back to the page with a note, or what was wrong.
func (s *adminPages) done(w http.ResponseWriter, r *http.Request, note string, err error, d peopleData) {
	var in accounts.InputError
	switch {
	case err == nil:
		s.back(w, r, "/admin", note)
	case errors.As(err, &in):
		d.Problem = in.Error()
		s.show(w, r, http.StatusBadRequest, d)
	case errors.Is(err, accounts.ErrAdmin):
		s.show(w, r, http.StatusBadRequest, peopleData{Problem: "The admin's own entry follows the server's settings."})
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.fail(w, note, err)
	}
}

func typedUser(r *http.Request) accounts.NewUser {
	return accounts.NewUser{Name: r.PostFormValue("name"), DiscordID: r.PostFormValue("discord_id")}
}

func (s *adminPages) addUser(w http.ResponseWriter, r *http.Request) {
	n := typedUser(r)
	if s.sensitive(w, r, "user_added", security.Sanitize(n.Name)) {
		s.done(w, r, "user_added", s.users.Add(r.Context(), n), peopleData{Typed: n})
	}
}

// target finds the {id} user, answering 404 or 500 itself.
func (s *adminPages) target(w http.ResponseWriter, r *http.Request) (accounts.User, bool) {
	u, ok, err := s.users.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, "read user", err)
	} else if !ok {
		http.NotFound(w, r)
	}
	return u, ok && err == nil
}

func (s *adminPages) editUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "user_edited", u.Name) {
		s.done(w, r, "user_edited", s.users.Rename(r.Context(), u.ID, r.PostFormValue("name")), peopleData{Open: u.ID, Typed: typedUser(r)})
	}
}

func (s *adminPages) suspendUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "user_suspended", u.Name) {
		s.done(w, r, "user_suspended", s.users.Suspend(r.Context(), u.ID), peopleData{})
	}
}

func (s *adminPages) restoreUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "user_restored", u.Name) {
		s.done(w, r, "user_restored", s.users.Restore(r.Context(), u.ID), peopleData{})
	}
}

func (s *adminPages) removeUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.target(w, r)
	if !ok {
		return
	}
	if r.PostFormValue("confirm") != u.Name {
		s.done(w, r, "", accounts.InputError("Nobody was removed: type the user's name exactly to confirm."), peopleData{Open: u.ID})
		return
	}
	if s.sensitive(w, r, "user_removed", u.Name) {
		s.done(w, r, "user_removed", s.users.Remove(r.Context(), u.ID), peopleData{})
	}
}

// disconnectUser ends a user's MCP connections, the admin's own as well.
func (s *adminPages) disconnectUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "mcp_disconnected", u.Name) {
		s.done(w, r, "mcp_ended", s.users.Disconnect(r.Context(), u.ID), peopleData{})
	}
}

func (s *adminPages) disconnectAll(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "mcp_disconnected_all", "") {
		s.done(w, r, "mcp_ended_all", s.users.DisconnectAll(r.Context()), peopleData{})
	}
}

func (s *adminPages) cutOff(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "cut_off", "") {
		s.done(w, r, "cut_off", s.users.CutOff(r.Context(), true), peopleData{})
	}
}

func (s *adminPages) letIn(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "let_back_in", "") {
		s.done(w, r, "let_in", s.users.CutOff(r.Context(), false), peopleData{})
	}
}
