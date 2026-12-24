// Package oauth is the login for MCP clients: a small OAuth 2.1 server with
// a few fixed public clients, as the MCP specification of 2025-11-25 asks for.
// Who the person is, the panel finds out; the tokens are accounts' business.
package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
)

const (
	// ClientID is what an MCP client on the person's own computer calls
	// itself. It has no secret: what protects a login is that it is only sent
	// to that computer.
	ClientID = accounts.LocalClient
	// ChatGPT and Claude on the web call themselves by the address of a
	// document about them. It is never fetched: what matters of it is in
	// clients.
	chatGPTID = "https://chatgpt.com/oauth/client.json"
	claudeID  = "https://claude.ai/oauth/mcp-oauth-client-metadata"

	// The paths on the panel's host.
	AuthorizePath = "/oauth/authorize"
	TokenPath     = "/oauth/token"
	RevokePath    = "/oauth/revoke"
	MetadataPath  = "/.well-known/oauth-authorization-server"

	resourceMetadataPath = "/.well-known/oauth-protected-resource"

	codeLife     = time.Minute
	maxCodes     = 1000
	maxState     = 1024
	maxFormBytes = 16 << 10
)

// Server is the OAuth server. The zero value of the unexported fields is ready.
type Server struct {
	Users    *accounts.Registry
	Issuer   string // the panel's origin
	Resource string // the public address of /mcp
	Now      func() time.Time
	Log      *slog.Logger
	// Forged is told of a request with a code or token this server never made.
	Forged func(r *http.Request)

	mu    sync.Mutex
	codes map[string]*login
}

// login is what a code stands for.
type login struct {
	user    accounts.User
	req     Request
	expires time.Time

	used, usedAgain bool
	connID          string // once used
}

// Request is a client's checked wish to be connected.
type Request struct{ ClientID, RedirectURI, State, Challenge string }

// WebClient is the name of a client that runs on the web, or "" for one on the
// person's own computer.
func (r Request) WebClient() string { return clients[r.ClientID].name }

// RequestError says what is wrong with an authorization request.
type RequestError string

func (e RequestError) Error() string { return string(e) }

// client is somebody who may ask for a login.
type client struct {
	name     string // of one on the web
	redirect string // the only address its logins are sent to; "" is this computer
}

// clients are all there are (SEC-80). There is no registration.
var clients = map[string]client{
	ClientID:  {},
	chatGPTID: {"ChatGPT", "https://chatgpt.com/connector_platform_oauth_redirect"},
	claudeID:  {"Claude", "https://claude.ai/api/mcp/auth_callback"},
}

func (c client) mayGoTo(uri string) bool {
	if c.redirect != "" {
		return uri == c.redirect
	}
	m := loopback.FindStringSubmatch(uri)
	if m == nil {
		return false
	}
	port, err := strconv.ParseUint(m[1], 10, 16)
	return err == nil && port != 0
}

var (
	loopback  = regexp.MustCompile(`^http://(?:localhost|127\.0\.0\.1):([1-9][0-9]{0,4})/callback$`)
	challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	verifier  = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

// Parse checks an authorization request. What is wrong is for the person to
// read: nothing is sent to an address that was not checked.
func (s *Server) Parse(q url.Values) (Request, error) {
	for name, v := range q {
		if len(v) > 1 {
			return Request{}, RequestError(name + " is given twice")
		}
	}
	r := Request{ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge")}
	c, known := clients[r.ClientID]
	switch {
	case !known:
		return Request{}, RequestError("the client ID is not " + ClientID + ", ChatGPT's or Claude's")
	case !c.mayGoTo(r.RedirectURI):
		return Request{}, RequestError("the login would be sent to an address that does not belong to this program")
	case q.Get("response_type") != "code":
		return Request{}, RequestError("response_type is not code")
	case q.Get("code_challenge_method") != "S256" || !challenge.MatchString(r.Challenge):
		return Request{}, RequestError("the client does not use PKCE with S256")
	case q.Get("resource") != s.Resource:
		return Request{}, RequestError("the client asks for another server than " + s.Resource)
	case len(r.State) > maxState:
		return Request{}, RequestError("state is too long")
	}
	return r, nil
}

func (s *Server) back(r Request, q url.Values) string {
	if r.State != "" {
		q.Set("state", r.State)
	}
	q.Set("iss", s.Issuer)
	return r.RedirectURI + "?" + q.Encode()
}

// Grant is u agreeing to a request. It returns where to send their browser.
func (s *Server) Grant(u accounts.User, r Request) string {
	code, now := s.Users.NewCode(), s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.codes == nil || len(s.codes) >= maxCodes {
		s.codes = map[string]*login{}
	}
	for c, l := range s.codes {
		if !now.Before(l.expires) {
			delete(s.codes, c)
		}
	}
	s.codes[code] = &login{user: u, req: r, expires: now.Add(codeLife)}
	return s.back(r, url.Values{"code": {code}})
}

// Deny is where to send the browser of somebody who does not agree.
func (s *Server) Deny(r Request) string {
	return s.back(r, url.Values{"error": {"access_denied"}})
}

// redeem uses a code up. The second use of one ends what the first began: it
// was seen by somebody else.
func (s *Server) redeem(ctx context.Context, form url.Values) (accounts.Tokens, error) {
	s.mu.Lock()
	l := s.codes[form.Get("code")]
	if l == nil || !s.Now().Before(l.expires) {
		s.mu.Unlock()
		return accounts.Tokens{}, accounts.ErrEnded
	}
	if l.used {
		l.usedAgain = true
		connID := l.connID
		s.mu.Unlock()
		if connID != "" {
			s.end(ctx, l.user.ID, connID)
		}
		return accounts.Tokens{}, accounts.ErrEnded
	}
	l.used = true
	s.mu.Unlock()

	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if !verifier.MatchString(form.Get("code_verifier")) ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(l.req.Challenge)) != 1 ||
		form.Get("client_id") != l.req.ClientID || form.Get("redirect_uri") != l.req.RedirectURI || form.Get("resource") != s.Resource {
		return accounts.Tokens{}, accounts.ErrEnded
	}
	t, connID, err := s.Users.Connect(ctx, l.user, l.req.ClientID)
	if err != nil {
		return accounts.Tokens{}, err
	}
	s.mu.Lock()
	l.connID = connID
	again := l.usedAgain
	s.mu.Unlock()
	if again {
		s.end(ctx, l.user.ID, connID)
		return accounts.Tokens{}, accounts.ErrEnded
	}
	return t, nil
}

func (s *Server) end(ctx context.Context, userID, connID string) {
	s.Log.Warn("an MCP login code was used twice; the connection was ended", "user", userID)
	if err := s.Users.EndConnection(context.WithoutCancel(ctx), userID, connID); err != nil {
		s.Log.Error("connection not ended", "err", err)
	}
}

// form reads a client's request; false means the answer is already sent.
func form(w http.ResponseWriter, r *http.Request) bool {
	// Clients are programs. A web page has no business here.
	if len(r.Header.Values("Origin")) > 0 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	err := r.ParseForm()
	if _, known := clients[r.PostForm.Get("client_id")]; err != nil || !known {
		refuse(w, http.StatusBadRequest, "invalid_client")
		return false
	}
	return true
}

// Token is the token endpoint.
func (s *Server) Token(w http.ResponseWriter, r *http.Request) {
	if !form(w, r) {
		return
	}
	var t accounts.Tokens
	var err error
	switch f := r.PostForm; f.Get("grant_type") {
	case "authorization_code":
		if err = accounts.ErrForged; s.Users.IsCode(f.Get("code")) {
			t, err = s.redeem(r.Context(), f)
		}
	case "refresh_token":
		if res := f.Get("resource"); res != "" && res != s.Resource {
			refuse(w, http.StatusBadRequest, "invalid_target")
			return
		}
		t, err = s.Users.Renew(r.Context(), f.Get("refresh_token"), f.Get("client_id"))
	default:
		refuse(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	switch {
	case err == nil:
		answer(w, http.StatusOK, map[string]any{"access_token": t.Access, "token_type": "Bearer",
			"expires_in": int(t.Expires / time.Second), "refresh_token": t.Refresh})
	case errors.Is(err, accounts.ErrForged):
		s.Forged(r)
		refuse(w, http.StatusBadRequest, "invalid_grant")
	case errors.Is(err, accounts.ErrEnded):
		refuse(w, http.StatusBadRequest, "invalid_grant")
	case errors.Is(err, accounts.ErrStopped): // it may keep its login for later
		refuse(w, http.StatusServiceUnavailable, "temporarily_unavailable")
	default:
		s.Log.Error("MCP login failed", "err", err)
		refuse(w, http.StatusInternalServerError, "server_error")
	}
}

// Revoke is the revocation endpoint: a client that logs out.
func (s *Server) Revoke(w http.ResponseWriter, r *http.Request) {
	if !form(w, r) {
		return
	}
	err := s.Users.Revoke(r.Context(), r.PostForm.Get("token"), r.PostForm.Get("client_id"))
	if errors.Is(err, accounts.ErrForged) {
		s.Forged(r)
	} else if err != nil {
		s.Log.Error("MCP logout failed", "err", err)
		refuse(w, http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// Metadata tells clients where to log in.
func (s *Server) Metadata(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, map[string]any{
		"issuer":                   s.Issuer,
		"authorization_endpoint":   s.Issuer + AuthorizePath,
		"token_endpoint":           s.Issuer + TokenPath,
		"revocation_endpoint":      s.Issuer + RevokePath,
		"response_types_supported": []string{"code"},
		"grant_types_supported":    []string{"authorization_code", "refresh_token"},
		// Every login can be renewed. ChatGPT only counts on it when told so.
		"scopes_supported":                               []string{"offline_access"},
		"client_id_metadata_document_supported":          true,
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"authorization_response_iss_parameter_supported": true,
	})
}

// Resource is the MCP host's part: it says which server logs people in.
type Resource struct {
	Path   string // where Handler belongs
	Header string // WWW-Authenticate for a request without a good token

	body map[string]any
}

// NewResource describes the MCP endpoint at address, which issuer logs in for.
func NewResource(address, issuer string) (Resource, error) {
	u, err := url.Parse(address)
	if err != nil {
		return Resource{}, err
	}
	path := resourceMetadataPath + strings.TrimSuffix(u.Path, "/")
	return Resource{Path: path, Header: `Bearer resource_metadata="` + u.Scheme + "://" + u.Host + path + `"`,
		body: map[string]any{"resource": address, "authorization_servers": []string{issuer}, "bearer_methods_supported": []string{"header"}}}, nil
}

func (m Resource) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, m.body)
}

func refuse(w http.ResponseWriter, status int, code string) {
	answer(w, status, map[string]any{"error": code})
}

func answer(w http.ResponseWriter, status int, v map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
