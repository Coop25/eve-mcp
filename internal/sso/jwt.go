package sso

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/jwtverify"
)

// expiryLeeway allows for clock skew between this server and EVE.
const expiryLeeway = 60 * time.Second

// Identity is the character an access token belongs to.
type Identity struct {
	CharacterID int64
	Name        string
	Scopes      []string
	Expiry      time.Time
}

// Verify checks an access token's signature and claims.
func (c *Client) Verify(ctx context.Context, accessToken string) (Identity, error) {
	payload, err := c.keys.Verify(ctx, accessToken)
	if err != nil {
		return Identity{}, err
	}
	var p struct {
		Iss, Sub, Name string
		Aud, Scp       jwtverify.Strings
		Exp            float64
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return Identity{}, errors.New("sso: malformed token claims")
	}
	if p.Iss != "login.eveonline.com" && p.Iss != "https://login.eveonline.com" {
		return Identity{}, errors.New("sso: wrong token issuer")
	}
	if c.o.ClientID == "" || !slices.Contains(p.Aud, c.o.ClientID) || !slices.Contains(p.Aud, "EVE Online") {
		return Identity{}, errors.New("sso: wrong token audience")
	}
	exp := time.Unix(int64(p.Exp), 0).UTC()
	if !exp.After(c.o.Now().Add(-expiryLeeway)) {
		return Identity{}, errors.New("sso: token expired")
	}
	idText, ok := strings.CutPrefix(p.Sub, "CHARACTER:EVE:")
	id, err := strconv.ParseInt(idText, 10, 64)
	if !ok || err != nil || id <= 0 {
		return Identity{}, errors.New("sso: token subject is not a character")
	}
	if p.Name == "" {
		return Identity{}, errors.New("sso: token has no character name")
	}
	return Identity{CharacterID: id, Name: p.Name, Scopes: p.Scp, Expiry: exp}, nil
}
