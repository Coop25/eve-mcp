// Package testjwt signs JWTs with keys generated at run time and serves their
// JWKS. Only tests import it.
package testjwt

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Issuer is a fake token issuer with one current key.
type Issuer struct {
	t   testing.TB
	Srv *httptest.Server // serves the JWKS on every path

	mu   sync.Mutex
	key  *rsa.PrivateKey
	kid  string
	hits int
	down bool
}

// New starts an issuer whose current key has the ID kid.
func New(t testing.TB, kid string) *Issuer {
	i := &Issuer{t: t}
	i.Rotate(kid)
	i.Srv = httptest.NewServer(i)
	t.Cleanup(i.Srv.Close)
	return i
}

// Rotate replaces the current key.
func (i *Issuer) Rotate(kid string) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		i.t.Fatal(err)
	}
	i.mu.Lock()
	i.key, i.kid = key, kid
	i.mu.Unlock()
}

// SetDown makes the JWKS endpoint answer 503.
func (i *Issuer) SetDown(down bool) { i.mu.Lock(); i.down = down; i.mu.Unlock() }

// Hits is how often the JWKS was fetched.
func (i *Issuer) Hits() int { i.mu.Lock(); defer i.mu.Unlock(); return i.hits }

// ServeHTTP serves the JWKS, with an EC key beside the RSA one as EVE has.
func (i *Issuer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.hits++
	if i.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{
		{"kty": "EC", "kid": "ec", "alg": "ES256", "crv": "P-256", "x": "AA", "y": "AA"},
		{"kty": "RSA", "kid": i.kid, "alg": "RS256", "use": "sig", "n": b64(i.key.N.Bytes()), "e": b64(big.NewInt(int64(i.key.E)).Bytes())},
	}})
}

// Token signs claims with the current key.
func (i *Issuer) Token(claims map[string]any) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.TokenWith(map[string]any{"alg": "RS256", "typ": "JWT", "kid": i.kid}, claims)
}

// TokenWith signs claims under any header, always with RS256 and the current key.
func (i *Issuer) TokenWith(header, claims map[string]any) string {
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, i.key, crypto.SHA256, sum[:])
	if err != nil {
		i.t.Fatal(err)
	}
	return input + "." + b64(sig)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
