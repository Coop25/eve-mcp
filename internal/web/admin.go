package web

import (
	"errors"
	"net/http"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// adminPages are the pages about the server and its users. They are the only
// ones that get the registry.
type adminPages struct {
	*view
	users *accounts.Registry
	audit *security.Audit
	bans  *security.Bans
}

type adminData struct {
	Local, CutOff bool
	Problem       string
	Users         []accounts.User
	New           accounts.NewUser // what was typed, to be corrected
}

func (s *adminPages) admin(w http.ResponseWriter, r *http.Request) {
	s.show(w, r, http.StatusOK, adminData{})
}

func (s *adminPages) show(w http.ResponseWriter, r *http.Request, status int, d adminData) {
	var err error
	if d.Users, err = s.users.List(r.Context()); err != nil {
		s.fail(w, "list users", err)
		return
	}
	if d.CutOff, err = s.users.Shared().CutOff(r.Context()); err != nil {
		s.fail(w, "read cut-off", err)
		return
	}
	d.Local = s.local
	s.renderStatus(w, r, status, "admin", "Admin", d)
}

// done answers an action: back to the page, or what was wrong.
func (s *adminPages) done(w http.ResponseWriter, r *http.Request, what string, err error, typed accounts.NewUser) {
	var in accounts.InputError
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
	case errors.As(err, &in):
		s.show(w, r, http.StatusBadRequest, adminData{Problem: in.Error(), New: typed})
	case errors.Is(err, accounts.ErrAdmin):
		s.show(w, r, http.StatusBadRequest, adminData{Problem: "The admin's own entry follows the server's settings."})
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.fail(w, what, err)
	}
}

func typedUser(r *http.Request) accounts.NewUser {
	return accounts.NewUser{Name: r.PostFormValue("name"), DiscordID: r.PostFormValue("discord_id")}
}

func (s *adminPages) addUser(w http.ResponseWriter, r *http.Request) {
	n := typedUser(r)
	if s.sensitive(w, r, "user_added", security.Sanitize(n.Name)) {
		s.done(w, r, "add user", s.users.Add(r.Context(), n), n)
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
		s.done(w, r, "edit user", s.users.Edit(r.Context(), u.ID, typedUser(r)), accounts.NewUser{})
	}
}

func (s *adminPages) suspendUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "user_suspended", u.Name) {
		s.done(w, r, "suspend user", s.users.Suspend(r.Context(), u.ID), accounts.NewUser{})
	}
}

func (s *adminPages) restoreUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "user_restored", u.Name) {
		s.done(w, r, "restore user", s.users.Restore(r.Context(), u.ID), accounts.NewUser{})
	}
}

func (s *adminPages) removeUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.target(w, r)
	if !ok {
		return
	}
	if r.PostFormValue("confirm") != u.Name {
		s.done(w, r, "", accounts.InputError("Nobody was removed: type the user's name exactly to confirm."), accounts.NewUser{})
		return
	}
	if s.sensitive(w, r, "user_removed", u.Name) {
		s.done(w, r, "remove user", s.users.Remove(r.Context(), u.ID), accounts.NewUser{})
	}
}

// disconnectUser ends a user's MCP connections, the admin's own as well.
func (s *adminPages) disconnectUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.target(w, r); ok && s.sensitive(w, r, "mcp_disconnected", u.Name) {
		s.done(w, r, "disconnect user", s.users.Disconnect(r.Context(), u.ID), accounts.NewUser{})
	}
}

func (s *adminPages) disconnectAll(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "mcp_disconnected_all", "") {
		s.done(w, r, "disconnect everyone", s.users.DisconnectAll(r.Context()), accounts.NewUser{})
	}
}

func (s *adminPages) cutOff(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "cut_off", "") {
		s.done(w, r, "cut off", s.users.CutOff(r.Context(), true), accounts.NewUser{})
	}
}

func (s *adminPages) letIn(w http.ResponseWriter, r *http.Request) {
	if s.sensitive(w, r, "let_back_in", "") {
		s.done(w, r, "let back in", s.users.CutOff(r.Context(), false), accounts.NewUser{})
	}
}

type auditRow struct {
	security.AuditEntry
	User       string
	HiddenArgs bool
}

// auditPage shows everybody's entries. What members asked for is theirs, so
// their arguments are left out.
func (s *adminPages) auditPage(w http.ResponseWriter, r *http.Request) {
	entries, err := s.audit.Recent(r.Context(), auditRows)
	if err != nil {
		s.fail(w, "read audit log", err)
		return
	}
	users, err := s.users.List(r.Context())
	if err != nil {
		s.fail(w, "list users", err)
		return
	}
	names := map[string]string{"": ""}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	rows := make([]auditRow, len(entries))
	for i, e := range entries {
		name, known := names[e.UserID]
		if !known {
			name = "removed user"
		}
		rows[i] = auditRow{AuditEntry: e, User: name}
		if e.UserID != "" && e.UserID != who(r).ID {
			rows[i].HiddenArgs, rows[i].Args = e.Args != "", ""
		}
	}
	bans, err := s.bans.List(r.Context())
	if err != nil {
		s.fail(w, "read bans", err)
		return
	}
	s.render(w, r, "audit", "Audit", struct {
		Bans []security.Ban
		Rows []auditRow
	}{bans, rows})
}

func (s *adminPages) removeBan(w http.ResponseWriter, r *http.Request) {
	addr := security.Sanitize(r.PostFormValue("addr"))
	if !s.sensitive(w, r, "ip_unbanned", addr) {
		return
	}
	if err := s.bans.Remove(r.Context(), addr); err != nil {
		s.fail(w, "remove ban", err)
		return
	}
	http.Redirect(w, r, "/audit", http.StatusSeeOther)
}
