// Package sso is the EVE Online SSO client: the authorization-code flow,
// token refresh and revocation, and access-token verification.
package sso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/jwtverify"
)

const (
	defaultAuthorizeURL = "https://login.eveonline.com/v2/oauth/authorize"
	defaultTokenURL     = "https://login.eveonline.com/v2/oauth/token"
	defaultRevokeURL    = "https://login.eveonline.com/v2/oauth/revoke"
	defaultJWKSURL      = "https://login.eveonline.com/oauth/jwks"

	httpTimeout      = 20 * time.Second
	maxResponseBytes = 1 << 20
)

// Scopes are the read scopes every character is asked for.
var Scopes = []string{
	"esi-skills.read_skills.v1", "esi-skills.read_skillqueue.v1", "esi-clones.read_clones.v1",
	"esi-clones.read_implants.v1", "esi-assets.read_assets.v1", "esi-universe.read_structures.v1",
	"esi-wallet.read_character_wallet.v1", "esi-markets.read_character_orders.v1",
	"esi-industry.read_character_jobs.v1", "esi-characters.read_blueprints.v1",
	"esi-planets.manage_planets.v1", "esi-location.read_location.v1",
	"esi-location.read_ship_type.v1", "esi-location.read_online.v1",
	"esi-fittings.read_fittings.v1", "esi-characters.read_loyalty.v1",
}

// ErrInvalidGrant means EVE no longer accepts the refresh token.
var ErrInvalidGrant = errors.New("sso: invalid_grant")

// Options configure a Client. Empty URLs, HTTP and Now get defaults.
type Options struct {
	ClientID, ClientSecret, CallbackURL        string
	AuthorizeURL, TokenURL, RevokeURL, JWKSURL string
	HTTP                                       *http.Client
	Now                                        func() time.Time
}

// Client talks to EVE SSO.
type Client struct {
	o    Options
	keys *jwtverify.Keys
}

// New builds a Client.
func New(o Options) *Client {
	def := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	def(&o.AuthorizeURL, defaultAuthorizeURL)
	def(&o.TokenURL, defaultTokenURL)
	def(&o.RevokeURL, defaultRevokeURL)
	def(&o.JWKSURL, defaultJWKSURL)
	if o.HTTP == nil {
		o.HTTP = &http.Client{
			Timeout: httpTimeout,
			// A 307 would send the refresh token to wherever it points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Client{o: o, keys: jwtverify.New(o.JWKSURL, o.HTTP, o.Now)}
}

// AuthorizeURL is where the browser signs a character in.
func (c *Client) AuthorizeURL(state string) string {
	return c.o.AuthorizeURL + "?" + url.Values{
		"response_type": {"code"},
		"client_id":     {c.o.ClientID},
		"redirect_uri":  {c.o.CallbackURL},
		"scope":         {strings.Join(Scopes, " ")},
		"state":         {state},
	}.Encode()
}

// Tokens are what the token endpoint issues.
type Tokens struct {
	AccessToken, RefreshToken string
	ExpiresAt                 time.Time
}

// Exchange trades an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, code string) (Tokens, error) {
	t, err := c.token(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}})
	if err == nil && t.RefreshToken == "" {
		return Tokens{}, errors.New("sso: no refresh token issued")
	}
	return t, err
}

// Refresh trades a refresh token for new tokens. EVE may rotate the refresh
// token; the returned one is always the one to keep.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	t, err := c.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	if err == nil && t.RefreshToken == "" {
		t.RefreshToken = refreshToken
	}
	return t, err
}

// Revoke withdraws a refresh token.
func (c *Client) Revoke(ctx context.Context, refreshToken string) error {
	_, err := c.post(ctx, c.o.RevokeURL, url.Values{"token": {refreshToken}, "token_type_hint": {"refresh_token"}})
	return err
}

func (c *Client) token(ctx context.Context, form url.Values) (Tokens, error) {
	body, err := c.post(ctx, c.o.TokenURL, form)
	if err != nil {
		return Tokens{}, err
	}
	var p struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &p); err != nil || p.AccessToken == "" {
		return Tokens{}, errors.New("sso: token response has no access token")
	}
	return Tokens{AccessToken: p.AccessToken, RefreshToken: p.RefreshToken,
		ExpiresAt: c.o.Now().Add(time.Duration(p.ExpiresIn) * time.Second)}, nil
}

// post sends a form with client authentication. Errors carry the HTTP status
// only, never response text, which could echo a code or token (SEC-40).
func (c *Client) post(ctx context.Context, endpoint string, form url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", config.UserAgent())
	req.SetBasicAuth(url.QueryEscape(c.o.ClientID), url.QueryEscape(c.o.ClientSecret))
	resp, err := c.o.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sso: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("sso: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var p struct {
			Error string `json:"error"`
		}
		if resp.StatusCode == http.StatusBadRequest && json.Unmarshal(body, &p) == nil && p.Error == "invalid_grant" {
			return nil, ErrInvalidGrant
		}
		return nil, fmt.Errorf("sso: HTTP %d", resp.StatusCode)
	}
	return body, nil
}
