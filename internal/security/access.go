// Package security holds the controls shared by both listeners: Cloudflare
// Access verification, lockout, audit log, alerts, log redaction and output
// sanitizing. See docs/security.
package security

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/jwtverify"
)

const accessHeader = "Cf-Access-Jwt-Assertion"

// AccessIdentity is the service token Cloudflare Access let through.
type AccessIdentity struct{ Name string } // its client ID

// AccessVerifier checks the JWT Cloudflare Access adds to every request it
// lets through (SEC-10).
type AccessVerifier struct {
	issuer, aud string
	keys        *jwtverify.Keys
	now         func() time.Time
}

// NewAccessVerifier accepts the service tokens of the Access application aud
// of the team at teamDomain, and no people. Whose token it is, is for the
// caller to find out.
func NewAccessVerifier(teamDomain, aud string, hc *http.Client, now func() time.Time) *AccessVerifier {
	issuer := "https://" + teamDomain
	return &AccessVerifier{issuer: issuer, aud: aud, now: now, keys: jwtverify.New(issuer+"/cdn-cgi/access/certs", hc, now)}
}

// Verify checks a request's Access JWT. An error wrapping
// jwtverify.ErrKeysUnavailable means it could not be checked; deny it all the
// same.
func (v *AccessVerifier) Verify(ctx context.Context, r *http.Request) (AccessIdentity, error) {
	h := r.Header.Values(accessHeader)
	if len(h) != 1 {
		return AccessIdentity{}, errors.New("access: want exactly one assertion header")
	}
	payload, err := v.keys.Verify(ctx, h[0])
	if err != nil {
		return AccessIdentity{}, err
	}
	var p struct {
		Iss        string            `json:"iss"`
		Aud        jwtverify.Strings `json:"aud"`
		Exp        float64           `json:"exp"`
		Nbf        float64           `json:"nbf"`
		CommonName string            `json:"common_name"`
		Email      string            `json:"email"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return AccessIdentity{}, errors.New("access: malformed claims")
	}
	now := float64(v.now().Unix())
	switch {
	case p.Iss != v.issuer:
		return AccessIdentity{}, errors.New("access: wrong issuer")
	case v.aud == "" || !slices.Contains(p.Aud, v.aud):
		return AccessIdentity{}, errors.New("access: wrong audience")
	case p.Exp <= now:
		return AccessIdentity{}, errors.New("access: expired")
	case p.Nbf > now+60:
		return AccessIdentity{}, errors.New("access: not valid yet")
	case p.CommonName == "" || p.Email != "":
		return AccessIdentity{}, errors.New("access: not a service token")
	}
	return AccessIdentity{Name: p.CommonName}, nil
}
