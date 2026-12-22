// Package jwtverify checks RS256 JWT signatures against a cached JWKS. It is
// shared by EVE SSO and Cloudflare Access; claims are the caller's to check.
package jwtverify

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Coop25/eve-mcp/internal/config"
)

const (
	cacheFor     = time.Hour
	fetchTimeout = 10 * time.Second
	maxJWKSBytes = 1 << 20
	minKeyBits   = 2048
)

// ErrKeysUnavailable means the JWKS could not be fetched, so the token was
// neither accepted nor found to be bad.
var ErrKeysUnavailable = errors.New("jwt: signing keys unavailable")

// Keys verifies signatures against the JWKS at one URL.
type Keys struct {
	url  string
	http *http.Client
	now  func() time.Time

	fetches singleflight.Group

	mu      sync.Mutex // guards the cache; not held while fetching
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

// New builds a verifier. A nil client gets a default; a nil now is time.Now.
func New(url string, hc *http.Client, now func() time.Time) *Keys {
	if hc == nil {
		hc = &http.Client{Timeout: fetchTimeout}
	}
	if now == nil {
		now = time.Now
	}
	return &Keys{url: url, http: hc, now: now}
}

// Verify checks the token's RS256 signature and returns its payload JSON.
func (k *Keys) Verify(ctx context.Context, token string) ([]byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("jwt: not a JWT")
	}
	enc := base64.RawURLEncoding.Strict()
	rawHeader, err1 := enc.DecodeString(parts[0])
	payload, err2 := enc.DecodeString(parts[1])
	sig, err3 := enc.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, errors.New("jwt: malformed encoding")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(rawHeader, &header); err != nil {
		return nil, errors.New("jwt: malformed header")
	}
	if header.Alg != "RS256" {
		return nil, errors.New("jwt: algorithm is not RS256")
	}
	key, err := k.key(ctx, header.Kid)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return nil, errors.New("jwt: bad signature")
	}
	return payload, nil
}

// key returns the public key kid, fetching the JWKS when the cache is stale
// or does not have it.
func (k *Keys) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if key := k.cached(kid); key != nil {
		return key, nil
	}
	// Detached from the caller: hanging up must not turn a forged token into
	// "keys unavailable", which is not held against anyone.
	v, err, _ := k.fetches.Do("", func() (any, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()
		keys, err := k.fetch(fctx)
		if err != nil {
			return nil, err
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		k.keys, k.fetched = keys, k.now()
		return keys, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeysUnavailable, err)
	}
	if key := v.(map[string]*rsa.PublicKey)[kid]; key != nil {
		return key, nil
	}
	return nil, errors.New("jwt: unknown key ID")
}

func (k *Keys) cached(kid string) *rsa.PublicKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.now().Sub(k.fetched) >= cacheFor {
		return nil
	}
	return k.keys[kid]
}

func (k *Keys) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.UserAgent())
	resp, err := k.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct{ Kty, Kid, Alg, N, E string }
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJWKSBytes)).Decode(&set); err != nil {
		return nil, err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, j := range set.Keys {
		if j.Kty != "RSA" || (j.Alg != "" && j.Alg != "RS256") {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(j.N)
		e, err2 := base64.RawURLEncoding.DecodeString(j.E)
		if err1 != nil || err2 != nil {
			continue
		}
		key := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if key.N.BitLen() >= minKeyBits && key.E > 1 {
			keys[j.Kid] = key
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("no usable RSA keys")
	}
	return keys, nil
}

// Strings is a claim that may be one string or an array of strings.
type Strings []string

// UnmarshalJSON accepts both forms.
func (s *Strings) UnmarshalJSON(b []byte) error {
	var one string
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &one); err != nil {
			return err
		}
		*s = Strings{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*s = many
	return nil
}
