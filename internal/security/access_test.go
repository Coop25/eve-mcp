package security

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/jwtverify"
	"github.com/Coop25/eve-mcp/internal/testjwt"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
)

const (
	team     = "team.cloudflareaccess.com"
	aud      = "app-aud"
	clientID = "abc.access"
)

// toIssuer sends every request to the fake issuer and records its URL.
type toIssuer struct {
	target string
	asked  string
}

func (r *toIssuer) RoundTrip(req *http.Request) (*http.Response, error) {
	r.asked = req.URL.String()
	u, _ := url.Parse(r.target)
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(req)
}

func accessVerifier(t *testing.T) (*AccessVerifier, *testjwt.Issuer, *toIssuer) {
	iss := testjwt.New(t, "cf1")
	rt := &toIssuer{target: iss.Srv.URL}
	return NewAccessVerifier(team, aud, clientID, &http.Client{Transport: rt}, func() time.Time { return t0 }), iss, rt
}

func accessClaims(kv ...any) map[string]any {
	c := map[string]any{"aud": []string{aud}, "iss": "https://" + team, "exp": t0.Add(time.Minute).Unix(),
		"iat": t0.Unix(), "common_name": clientID, "type": "app", "sub": ""}
	for i := 0; i < len(kv); i += 2 {
		c[kv[i].(string)] = kv[i+1]
	}
	return c
}

func request(assertions ...string) *http.Request {
	r := httptest.NewRequest("POST", "/mcp", nil)
	for _, a := range assertions {
		r.Header.Add("Cf-Access-Jwt-Assertion", a)
	}
	return r
}

func TestAccess_Valid(t *testing.T) {
	v, iss, rt := accessVerifier(t)
	id, err := v.Verify(ctx, request(iss.Token(accessClaims())))
	if err != nil || id.Name != clientID {
		t.Fatalf("%+v %v", id, err)
	}
	if rt.asked != "https://team.cloudflareaccess.com/cdn-cgi/access/certs" {
		t.Errorf("keys fetched from %s", rt.asked)
	}
}

func TestAccess_Rejects(t *testing.T) {
	v, iss, _ := accessVerifier(t)
	good := iss.Token(accessClaims())
	bad := map[string]*http.Request{
		"header missing":     request(),
		"empty header":       request(""),
		"two headers":        request(good, good),
		"HS256":              request(iss.TokenWith(map[string]any{"alg": "HS256", "kid": "cf1"}, accessClaims())),
		"wrong aud":          request(iss.Token(accessClaims("aud", []string{"other"}))),
		"wrong iss":          request(iss.Token(accessClaims("iss", "https://evil.cloudflareaccess.com"))),
		"expired":            request(iss.Token(accessClaims("exp", t0.Unix()))),
		"no exp":             request(iss.Token(accessClaims("exp", nil))),
		"not yet valid":      request(iss.Token(accessClaims("nbf", t0.Add(time.Hour).Unix()))),
		"wrong common_name":  request(iss.Token(accessClaims("common_name", "other.access"))),
		"no common_name":     request(iss.Token(accessClaims("common_name", ""))),
		"bad signature":      request(good[:strings.LastIndexByte(good, '.')+1] + strings.Repeat("A", 342)),
		"signed by stranger": request(testjwt.New(t, "cf1").Token(accessClaims())),
	}
	for name, r := range bad {
		if id, err := v.Verify(ctx, r); err == nil || id.Name != "" {
			t.Errorf("%s: accepted (%+v)", name, id)
		}
	}
}

func TestAccess_EmptyConfigNeverMatches(t *testing.T) {
	iss := testjwt.New(t, "cf1")
	v := NewAccessVerifier(team, "", "", &http.Client{Transport: &toIssuer{target: iss.Srv.URL}}, func() time.Time { return t0 })
	if _, err := v.Verify(ctx, request(iss.Token(accessClaims("aud", []string{""}, "common_name", "")))); err == nil {
		t.Error("empty aud and common_name accepted")
	}
}

func TestAccess_KeysUnavailable(t *testing.T) {
	v, iss, _ := accessVerifier(t)
	iss.SetDown(true)
	if _, err := v.Verify(ctx, request(iss.Token(accessClaims()))); !errors.Is(err, jwtverify.ErrKeysUnavailable) {
		t.Errorf("err = %v", err)
	}
}

func TestAccess_Owner(t *testing.T) {
	iss := testjwt.New(t, "cf1")
	verifier := func(aud, email string) *AccessVerifier {
		return NewOwnerVerifier(team, aud, email, &http.Client{Transport: &toIssuer{target: iss.Srv.URL}}, func() time.Time { return t0 })
	}
	owner := func(kv ...any) *http.Request {
		return request(iss.Token(accessClaims(append([]any{"common_name", nil, "sub", "user-id", "email", "Me@example.com"}, kv...)...)))
	}
	if id, err := verifier(aud, "me@Example.com").Verify(ctx, owner()); err != nil || id.Name != "me@example.com" {
		t.Errorf("%+v %v", id, err)
	}
	for name, r := range map[string]*http.Request{
		"no assertion":        request(),
		"somebody else":       owner("email", "you@example.com"),
		"no email":            owner("email", nil),
		"service token":       request(iss.Token(accessClaims())),
		"service token+email": owner("common_name", clientID),
		"MCP application":     owner("aud", []string{"mcp-aud"}),
		"expired":             owner("exp", t0.Unix()),
	} {
		if id, err := verifier(aud, "me@example.com").Verify(ctx, r); err == nil || id.Name != "" {
			t.Errorf("%s: accepted (%+v)", name, id)
		}
	}
	if _, err := verifier(aud, "").Verify(ctx, owner("email", "")); err == nil {
		t.Error("empty email accepted")
	}
}
