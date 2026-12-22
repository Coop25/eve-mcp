package sso

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
)

func TestAuthorizeURL_HasScopesAndState(t *testing.T) {
	c := New(Options{ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://eve.test/callback"})
	u, err := url.Parse(c.AuthorizeURL("st&ate"))
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != "https://login.eveonline.com/v2/oauth/authorize" {
		t.Errorf("endpoint %s", got)
	}
	q := u.Query()
	want := "esi-skills.read_skills.v1 esi-skills.read_skillqueue.v1 esi-clones.read_clones.v1 " +
		"esi-clones.read_implants.v1 esi-assets.read_assets.v1 esi-universe.read_structures.v1 " +
		"esi-wallet.read_character_wallet.v1 esi-markets.read_character_orders.v1 " +
		"esi-industry.read_character_jobs.v1 esi-characters.read_blueprints.v1 " +
		"esi-planets.manage_planets.v1 esi-location.read_location.v1 " +
		"esi-location.read_ship_type.v1 esi-location.read_online.v1 " +
		"esi-fittings.read_fittings.v1 esi-characters.read_loyalty.v1"
	if q.Get("scope") != want || len(Scopes) != 16 {
		t.Errorf("scope %q", q.Get("scope"))
	}
	if q.Get("state") != "st&ate" || q.Get("response_type") != "code" || q.Get("client_id") != "cid" || q.Get("redirect_uri") != "https://eve.test/callback" {
		t.Errorf("query %v", q)
	}
	if strings.Contains(u.String(), "sec") && !strings.Contains(want, "sec") {
		t.Error("client secret in the URL")
	}
}

// tokenServer answers with status and body and returns the last form it got.
func tokenServer(t *testing.T, status int, body string) (*Client, *url.Values) {
	form := &url.Values{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "cid" || p != "sec" {
			t.Errorf("basic auth %q %q %v", u, p, ok)
		}
		if r.Method != http.MethodPost || r.Header.Get("User-Agent") != config.UserAgent() {
			t.Errorf("%s, User-Agent %q", r.Method, r.Header.Get("User-Agent"))
		}
		_ = r.ParseForm()
		*form = r.PostForm
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	return New(Options{ClientID: "cid", ClientSecret: "sec", TokenURL: srv.URL, RevokeURL: srv.URL, Now: func() time.Time { return now }}), form
}

func TestExchange_BasicAuthAndForm(t *testing.T) {
	c, form := tokenServer(t, 200, `{"access_token":"at","expires_in":1199,"token_type":"Bearer","refresh_token":"rt"}`)
	tok, err := c.Exchange(context.Background(), "the-code")
	if err != nil {
		t.Fatal(err)
	}
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" {
		t.Errorf("form %v", form)
	}
	if tok.AccessToken != "at" || tok.RefreshToken != "rt" || !tok.ExpiresAt.Equal(time.Date(2026, 12, 22, 12, 19, 59, 0, time.UTC)) {
		t.Errorf("tokens expire %v", tok.ExpiresAt)
	}
}

func TestExchange_NoRefreshToken(t *testing.T) {
	c, _ := tokenServer(t, 200, `{"access_token":"at","expires_in":1199}`)
	if _, err := c.Exchange(context.Background(), "the-code"); err == nil {
		t.Fatal("exchange without a refresh token accepted")
	}
}

func TestRefresh_FormAndUnrotatedToken(t *testing.T) {
	c, form := tokenServer(t, 200, `{"access_token":"at","expires_in":1199}`)
	tok, err := c.Refresh(context.Background(), "old-rt")
	if err != nil || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "old-rt" {
		t.Fatalf("form %v err %v", form, err)
	}
	if tok.RefreshToken != "old-rt" {
		t.Error("the refresh token was lost when SSO did not rotate it")
	}
}

func TestRefresh_InvalidGrant(t *testing.T) {
	c, _ := tokenServer(t, 400, `{"error":"invalid_grant","error_description":"Token old-rt is bad"}`)
	_, err := c.Refresh(context.Background(), "old-rt")
	if !errors.Is(err, ErrInvalidGrant) || strings.Contains(err.Error(), "old-rt") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefresh_OtherErrorsAreNotInvalidGrant(t *testing.T) {
	for _, r := range []struct {
		status int
		body   string
	}{{400, `{"error":"invalid_client"}`}, {503, `{"error":"invalid_grant"}`}, {502, "<html>old-rt</html>"}} {
		c, _ := tokenServer(t, r.status, r.body)
		_, err := c.Refresh(context.Background(), "old-rt")
		if err == nil || errors.Is(err, ErrInvalidGrant) || strings.Contains(err.Error(), "old-rt") {
			t.Errorf("%d %s: err = %v", r.status, r.body, err)
		}
	}
}

func TestRevoke(t *testing.T) {
	c, form := tokenServer(t, 200, "")
	if err := c.Revoke(context.Background(), "rt"); err != nil {
		t.Fatal(err)
	}
	if form.Get("token") != "rt" || form.Get("token_type_hint") != "refresh_token" {
		t.Errorf("form %v", form)
	}
	c, _ = tokenServer(t, 500, "")
	if c.Revoke(context.Background(), "rt") == nil {
		t.Error("500 is not an error")
	}
}

func TestTokenRequestsDoNotFollowRedirects(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := New(Options{ClientID: "cid", ClientSecret: "sec", TokenURL: srv.URL})
	if _, err := c.Refresh(context.Background(), "rt"); err == nil || leaked {
		t.Fatalf("err %v, refresh token sent to the redirect target: %v", err, leaked)
	}
}
