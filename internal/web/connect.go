package web

import (
	"errors"
	"net/http"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/store"
)

type connectData struct {
	PublicURL, ClientID string
	Connections         []store.Connection
}

func (s *userPages) connect(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	l, err := sp.Connections(r.Context())
	if err != nil {
		s.fail(w, "list MCP connections", err)
		return
	}
	s.render(w, r, "connect", "Connect", connectData{PublicURL: s.mcpURL, ClientID: oauth.ClientID, Connections: l})
}

// disconnect ends one of the user's own connections.
func (s *userPages) disconnect(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	err := sp.Disconnect(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "disconnect", err)
		return
	}
	s.back(w, r, "/connect", "disconnected")
}

type consentData struct {
	Problem string // why this cannot be agreed to
	Name    string
	Client  string // one on the web, or "" for one on this computer
	Action  string // where the answer goes
}

// consent asks the user whether to connect the MCP client that sent them here.
// It always asks: otherwise any program on their computer could connect itself
// unseen.
func (s *userPages) consent(w http.ResponseWriter, r *http.Request, _ *accounts.Space) {
	if req, ok := s.request(w, r); ok {
		s.render(w, r, "consent", "Connect to your account?", consentData{Name: who(r).Name, Client: req.WebClient(), Action: r.URL.RequestURI()})
	}
}

// request checks what the client asks for, telling the user if it is not right.
func (s *userPages) request(w http.ResponseWriter, r *http.Request) (oauth.Request, bool) {
	req, err := s.oauth.Parse(r.URL.Query())
	if err != nil {
		s.renderStatus(w, r, http.StatusBadRequest, "consent", "This can't be connected", consentData{Problem: err.Error()})
	}
	return req, err == nil
}

func (s *userPages) decide(w http.ResponseWriter, r *http.Request, _ *accounts.Space) {
	req, ok := s.request(w, r)
	if !ok {
		return
	}
	if r.PostFormValue("answer") != "connect" {
		http.Redirect(w, r, s.oauth.Deny(req), http.StatusSeeOther)
		return
	}
	if s.sensitive(w, r, "mcp_connected", "") {
		http.Redirect(w, r, s.oauth.Grant(who(r), req), http.StatusSeeOther)
	}
}

// activity lists the user's own MCP calls.
func (s *userPages) activity(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	p := pageOf(r)
	rows, err := sp.Activity(r.Context(), pageRows+1, p.skip())
	if err != nil {
		s.fail(w, "read activity", err)
		return
	}
	s.render(w, r, "activity", "Activity", struct {
		Rows []store.AuditEntry
		pager
	}{p.cut(&rows), p})
}
