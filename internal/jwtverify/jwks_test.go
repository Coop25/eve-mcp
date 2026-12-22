package jwtverify

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/testjwt"
)

func TestKeys_Verify(t *testing.T) {
	iss := testjwt.New(t, "k1")
	now := time.Now()
	k := New(iss.Srv.URL, nil, func() time.Time { return now })
	ctx := context.Background()
	claims := map[string]any{"sub": "x"}

	payload, err := k.Verify(ctx, iss.Token(claims))
	if err != nil || string(payload) != `{"sub":"x"}` {
		t.Fatalf("payload %s, %v", payload, err)
	}

	good := iss.Token(claims)
	parts := strings.Split(good, ".")
	other := testjwt.New(t, "k1")
	bad := map[string]string{
		"not a JWT":           "abc",
		"empty":               "",
		"alg none":            iss.TokenWith(map[string]any{"alg": "none", "kid": "k1"}, claims),
		"alg HS256":           iss.TokenWith(map[string]any{"alg": "HS256", "kid": "k1"}, claims),
		"no signature":        parts[0] + "." + parts[1] + ".",
		"payload of another":  parts[0] + "." + strings.Split(iss.Token(map[string]any{"sub": "y"}), ".")[1] + "." + parts[2],
		"signed by other key": other.Token(claims),
		"EC key ID":           iss.TokenWith(map[string]any{"alg": "RS256", "kid": "ec"}, claims),
	}
	for name, tok := range bad {
		if _, err := k.Verify(ctx, tok); err == nil {
			t.Errorf("%s: accepted", name)
		} else if errors.Is(err, ErrKeysUnavailable) {
			t.Errorf("%s: reported as unavailable keys", name)
		}
	}
}

func TestKeys_CacheAndRefetch(t *testing.T) {
	iss := testjwt.New(t, "k1")
	now := time.Now()
	k := New(iss.Srv.URL, nil, func() time.Time { return now })
	ctx := context.Background()
	old := iss.Token(map[string]any{})
	for range 3 {
		if _, err := k.Verify(ctx, old); err != nil {
			t.Fatal(err)
		}
	}
	if iss.Hits() != 1 {
		t.Fatalf("hits = %d, want 1", iss.Hits())
	}
	iss.Rotate("k2")
	if _, err := k.Verify(ctx, iss.Token(map[string]any{})); err != nil {
		t.Fatal(err)
	}
	if iss.Hits() != 2 {
		t.Fatalf("hits = %d, want 2", iss.Hits())
	}
	if _, err := k.Verify(ctx, old); err == nil {
		t.Fatal("token of a withdrawn key accepted")
	}
	hits := iss.Hits()
	now = now.Add(61 * time.Minute)
	if _, err := k.Verify(ctx, iss.Token(map[string]any{})); err != nil || iss.Hits() != hits+1 {
		t.Fatalf("after an hour: hits %d, %v", iss.Hits(), err)
	}
	iss.SetDown(true)
	now = now.Add(61 * time.Minute)
	if _, err := k.Verify(ctx, iss.Token(map[string]any{})); !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("JWKS down: %v", err)
	}
}

func TestStrings_StringOrArray(t *testing.T) {
	for in, want := range map[string][]string{`"a"`: {"a"}, `["a","b"]`: {"a", "b"}, `null`: nil} {
		var s Strings
		if err := json.Unmarshal([]byte(in), &s); err != nil || !slices.Equal(s, want) {
			t.Errorf("%s: %v %v", in, s, err)
		}
	}
	var s Strings
	if json.Unmarshal([]byte(`5`), &s) == nil {
		t.Error("number accepted")
	}
}

// A caller hanging up must not turn a forged token into "keys unavailable",
// which does not count towards the lockout.
func TestKeys_CancelledCallerStillGetsAVerdict(t *testing.T) {
	iss := testjwt.New(t, "k1")
	k := New(iss.Srv.URL, nil, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := k.Verify(ctx, iss.TokenWith(map[string]any{"alg": "RS256", "kid": "forged"}, map[string]any{}))
	if err == nil || errors.Is(err, ErrKeysUnavailable) {
		t.Errorf("err = %v", err)
	}
}
