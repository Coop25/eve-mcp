package web

import (
	"net/http"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/store"
)

type connectData struct {
	Local     bool
	PublicURL string
	HasToken  bool
	Token     string // only in answer to making it
}

func (s *userPages) connect(w http.ResponseWriter, r *http.Request, _ *accounts.Space) {
	s.render(w, r, "connect", "Connect", connectData{Local: s.local, PublicURL: s.mcpURL, HasToken: who(r).TokenHash != nil})
}

// newToken replaces the user's MCP token and shows it, this once.
func (s *userPages) newToken(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	if !s.sensitive(w, r, "token_created", "") {
		return
	}
	token, err := sp.NewToken(r.Context())
	if err != nil {
		s.fail(w, "make MCP token", err)
		return
	}
	s.render(w, r, "connect", "Connect", connectData{Local: s.local, PublicURL: s.mcpURL, HasToken: true, Token: token})
}

// activity lists the user's own MCP calls.
func (s *userPages) activity(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	rows, err := sp.Activity(r.Context(), auditRows)
	if err != nil {
		s.fail(w, "read activity", err)
		return
	}
	s.render(w, r, "activity", "Activity", struct{ Rows []store.AuditEntry }{rows})
}

// clearLockout reopens MCP for the user, and for everybody when it is the
// admin who asks.
func (s *userPages) clearLockout(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	if !s.sensitive(w, r, "lockout_cleared", "") {
		return
	}
	s.userLockouts.Clear(sp.UserID())
	if who(r).Admin {
		s.lockout.Clear()
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
