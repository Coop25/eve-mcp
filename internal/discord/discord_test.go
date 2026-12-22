package discord

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const redirect = "https://eve.example.com/login/callback"

func fake(t *testing.T, tokenStatus int, token, user string) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			id, secret, _ := r.BasicAuth()
			if r.Method != "POST" || id != "cid" || secret != "cs" || r.PostForm.Get("code") != "the-code" ||
				r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("redirect_uri") != redirect {
				t.Errorf("token request %s %v", r.Method, r.PostForm)
			}
			w.WriteHeader(tokenStatus)
			_, _ = w.Write([]byte(token))
		case "/me":
			if r.Header.Get("Authorization") != "Bearer at-seed" {
				t.Errorf("Authorization %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(user))
		}
	}))
	t.Cleanup(srv.Close)
	return New(Options{ClientID: "cid", ClientSecret: "cs", TokenURL: srv.URL + "/token", UserURL: srv.URL + "/me"})
}

func TestAuthorizeURL(t *testing.T) {
	u, err := url.Parse(New(Options{ClientID: "cid"}).AuthorizeURL("st&ate", redirect))
	q := u.Query()
	if err != nil || u.Host != "discord.com" || q.Get("scope") != "identify" || q.Get("state") != "st&ate" || q.Get("redirect_uri") != redirect || q.Get("response_type") != "code" || q.Get("client_id") != "cid" {
		t.Errorf("%v %v", u, err)
	}
}

func TestIdentify(t *testing.T) {
	const token = `{"access_token":"at-seed","token_type":"Bearer","scope":"identify"}`
	for user, want := range map[string]User{
		`{"id":"80351110224678912","username":"x","mfa_enabled":true}`:  {"80351110224678912", true},
		`{"id":"80351110224678912","username":"x","mfa_enabled":false}`: {"80351110224678912", false},
		`{"id":"80351110224678912","username":"x"}`:                     {"80351110224678912", false}, // not known to be on
	} {
		if got, err := fake(t, 200, token, user).Identify(context.Background(), "the-code", redirect); err != nil || got != want {
			t.Errorf("%s: %+v %v", user, got, err)
		}
	}
	for name, c := range map[string]struct {
		*Client
		rejected bool
	}{
		"refused":      {fake(t, 400, `{"error":"invalid_grant","code":"the-code"}`, ""), true},
		"wrong secret": {fake(t, 401, `{"error":"invalid_client"}`, ""), false}, // our fault, not the visitor's
		"outage":       {fake(t, 503, ``, ""), false},
		"no token":     {fake(t, 200, `{}`, ""), false},
		"no id":        {fake(t, 200, token, `{"message":"at-seed"}`), false},
		"bad id":       {fake(t, 200, token, `{"id":"<b>"}`), false},
	} {
		got, err := c.Identify(context.Background(), "the-code", redirect)
		if err == nil || got != (User{}) || errors.Is(err, ErrRejected) != c.rejected {
			t.Errorf("%s: %+v %v", name, got, err)
		} else if strings.Contains(err.Error(), "the-code") || strings.Contains(err.Error(), "at-seed") {
			t.Errorf("%s: error repeats a credential: %v", name, err)
		}
	}
}
