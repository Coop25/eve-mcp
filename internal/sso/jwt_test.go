package sso

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/testjwt"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func verifier(t *testing.T) (*Client, *testjwt.Issuer) {
	iss := testjwt.New(t, "JWT-Signature-Key")
	return New(Options{ClientID: "cid", ClientSecret: "sec", JWKSURL: iss.Srv.URL, Now: func() time.Time { return now }}), iss
}

// claims are a good token's claims with overrides (key, value pairs).
func claims(kv ...any) map[string]any {
	c := map[string]any{
		"iss": "https://login.eveonline.com", "aud": []string{"cid", "EVE Online"}, "sub": "CHARACTER:EVE:2112345678",
		"name": "Test Pilot", "scp": []string{"esi-skills.read_skills.v1", "esi-clones.read_clones.v1"},
		"exp": now.Add(20 * time.Minute).Unix(), "azp": "cid",
	}
	for i := 0; i < len(kv); i += 2 {
		c[kv[i].(string)] = kv[i+1]
	}
	return maps.Clone(c)
}

func TestVerify_Valid(t *testing.T) {
	c, iss := verifier(t)
	for _, issuer := range []string{"https://login.eveonline.com", "login.eveonline.com"} {
		id, err := c.Verify(context.Background(), iss.Token(claims("iss", issuer)))
		if err != nil {
			t.Fatal(err)
		}
		if id.CharacterID != 2112345678 || id.Name != "Test Pilot" || !id.Expiry.Equal(now.Add(20*time.Minute)) ||
			!slices.Equal(id.Scopes, []string{"esi-skills.read_skills.v1", "esi-clones.read_clones.v1"}) {
			t.Errorf("got %+v", id)
		}
	}
}

func TestVerify_ScopeAsString(t *testing.T) {
	c, iss := verifier(t)
	id, err := c.Verify(context.Background(), iss.Token(claims("scp", "esi-skills.read_skills.v1")))
	if err != nil || !slices.Equal(id.Scopes, []string{"esi-skills.read_skills.v1"}) {
		t.Fatalf("%+v %v", id, err)
	}
}

func TestVerify_Rejects(t *testing.T) {
	c, iss := verifier(t)
	good := iss.Token(claims())
	bad := map[string]string{
		"wrong alg":         iss.TokenWith(map[string]any{"alg": "HS256", "kid": "JWT-Signature-Key"}, claims()),
		"wrong aud":         iss.Token(claims("aud", []string{"other", "EVE Online"})),
		"aud without EVE":   iss.Token(claims("aud", "cid")),
		"wrong iss":         iss.Token(claims("iss", "https://evil.example")),
		"expired by 2m":     iss.Token(claims("exp", now.Add(-2*time.Minute).Unix())),
		"no exp":            iss.Token(claims("exp", 0)),
		"bad signature":     good[:strings.LastIndexByte(good, '.')+1] + strings.Repeat("A", 342),
		"sub not character": iss.Token(claims("sub", "CORPORATION:EVE:1")),
		"sub not a number":  iss.Token(claims("sub", "CHARACTER:EVE:x")),
		"sub zero":          iss.Token(claims("sub", "CHARACTER:EVE:0")),
		"no name":           iss.Token(claims("name", "")),
	}
	for name, tok := range bad {
		if id, err := c.Verify(context.Background(), tok); err == nil {
			t.Errorf("%s: accepted as %+v", name, id)
		}
	}
}

func TestVerify_UnknownKidRefetchesOnce(t *testing.T) {
	c, iss := verifier(t)
	if _, err := c.Verify(context.Background(), iss.Token(claims())); err != nil {
		t.Fatal(err)
	}
	iss.Rotate("new-key")
	if _, err := c.Verify(context.Background(), iss.Token(claims())); err != nil {
		t.Fatal(err)
	}
	if iss.Hits() != 2 {
		t.Fatalf("JWKS fetched %d times, want 2", iss.Hits())
	}
}
