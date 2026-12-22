// Package discord finds out which Discord user is signing in. It keeps no
// token: the user's ID, and whether they use two-factor authentication, is all
// the panel needs.
package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
)

const (
	defaultAuthorizeURL = "https://discord.com/oauth2/authorize"
	defaultTokenURL     = "https://discord.com/api/oauth2/token"
	defaultUserURL      = "https://discord.com/api/users/@me"

	httpTimeout      = 15 * time.Second
	maxResponseBytes = 1 << 20
)

// ErrRejected means Discord did not accept the code: it was made up, used
// before, or too old.
var ErrRejected = errors.New("discord: the code was rejected")

// User is who signed in.
type User struct {
	ID  string
	MFA bool // has two-factor authentication on
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

// Options configure a Client. Empty URLs mean Discord's own.
type Options struct {
	ClientID, ClientSecret string
	TokenURL, UserURL      string
}

// Client talks to Discord's OAuth2 API.
type Client struct {
	o    Options
	http *http.Client
}

// New builds a Client.
func New(o Options) *Client {
	if o.TokenURL == "" {
		o.TokenURL = defaultTokenURL
	}
	if o.UserURL == "" {
		o.UserURL = defaultUserURL
	}
	return &Client{o: o, http: &http.Client{
		Timeout: httpTimeout,
		// A redirect could take the client secret elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// AuthorizeURL is where the browser signs in. It asks for nothing but who
// the user is.
func (c *Client) AuthorizeURL(state, redirect string) string {
	return defaultAuthorizeURL + "?" + url.Values{
		"client_id": {c.o.ClientID}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {"identify"}, "state": {state},
	}.Encode()
}

// Identify exchanges the code Discord sent back for who the user is. Errors
// never repeat what Discord answered.
func (c *Client) Identify(ctx context.Context, code, redirect string) (User, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return User{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(c.o.ClientID), url.QueryEscape(c.o.ClientSecret))
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := c.do(req, &tok); err != nil {
		if errors.Is(err, statusError(http.StatusBadRequest)) {
			return User{}, ErrRejected
		}
		return User{}, fmt.Errorf("discord token: %w", err)
	}
	if tok.AccessToken == "" {
		return User{}, errors.New("discord token: none in the answer")
	}
	if req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.o.UserURL, nil); err != nil {
		return User{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	var user struct {
		ID  string `json:"id"`
		MFA bool   `json:"mfa_enabled"`
	}
	if err := c.do(req, &user); err != nil {
		return User{}, fmt.Errorf("discord user: %w", err)
	}
	if _, err := strconv.ParseUint(user.ID, 10, 64); err != nil {
		return User{}, errors.New("discord user: no ID in the answer")
	}
	return User{ID: user.ID, MFA: user.MFA}, nil
}

func (c *Client) do(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", config.UserAgent())
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusError(resp.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out) != nil {
		return errors.New("malformed answer")
	}
	return nil
}
