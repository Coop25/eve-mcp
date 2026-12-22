package web

import (
	"context"
	"net/http"

	"github.com/Coop25/eve-mcp/internal/store"
)

// MCPTokenKey is the setting holding the MCP bearer token.
const MCPTokenKey = "mcp_token"

// EnsureMCPToken returns the MCP bearer token, creating it on first use.
func EnsureMCPToken(ctx context.Context, st *store.Store) (string, error) {
	if _, err := st.AddSetting(ctx, MCPTokenKey, randomToken()); err != nil {
		return "", err
	}
	token, _, err := st.GetSetting(ctx, MCPTokenKey)
	return token, err
}

type connectData struct {
	LANURL, PublicURL string
	Token             string // only on a reveal
}

func (s *server) connect(w http.ResponseWriter, _ *http.Request) { s.renderConnect(w, "") }

func (s *server) renderConnect(w http.ResponseWriter, token string) {
	s.render(w, "connect", "Connect", connectData{LANURL: s.PublicURL + "/mcp", PublicURL: s.PublicMCPURL, Token: token})
}

func (s *server) reveal(w http.ResponseWriter, r *http.Request) {
	if !s.sensitive(w, r, "token_revealed", "") {
		return
	}
	token, err := EnsureMCPToken(r.Context(), s.Store)
	if err != nil {
		s.fail(w, "read MCP token", err)
		return
	}
	s.renderConnect(w, token)
}

func (s *server) rotate(w http.ResponseWriter, r *http.Request) {
	if !s.sensitive(w, r, "token_rotated", "") {
		return
	}
	if err := s.Store.SetSetting(r.Context(), MCPTokenKey, randomToken()); err != nil {
		s.fail(w, "rotate MCP token", err)
		return
	}
	http.Redirect(w, r, "/connect", http.StatusSeeOther)
}
