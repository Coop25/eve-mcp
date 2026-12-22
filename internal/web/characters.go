package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/sso"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	stateCookie   = "eve_state"
	stateLifetime = 10 * time.Minute
	revokeTimeout = 10 * time.Second
	syncTimeout   = 2 * time.Minute
)

// eveState ties a sign-in at EVE to the panel session that started it: the
// character goes to whoever asked for it, or to nobody.
func eveState(random, session string) string {
	m := hmac.New(sha256.New, []byte(session))
	m.Write([]byte("eve sign-in " + random))
	return random + "." + hex.EncodeToString(m.Sum(nil))
}

type characterCard struct {
	ID                                              int64
	Name, Corporation, Alliance, Label, TokenStatus string
	TotalSP                                         int64
	Synced                                          bool
	QueueEnds                                       time.Time // zero when nothing is training
	Endpoints                                       []store.SyncState
}

func (s *userPages) characters(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	chars, err := sp.Store.ListCharacters(r.Context())
	if err != nil {
		s.fail(w, "list characters", err)
		return
	}
	var cards []characterCard
	for _, c := range chars {
		card, err := s.card(r.Context(), sp, c)
		if err != nil {
			s.fail(w, "read character", err)
			return
		}
		cards = append(cards, card)
	}
	s.render(w, r, "characters", "Characters", charactersData{Local: s.local, Cards: cards})
}

type charactersData struct {
	Local bool
	Cards []characterCard
}

func (s *userPages) card(ctx context.Context, sp *accounts.Space, c store.Character) (characterCard, error) {
	card := characterCard{ID: c.ID, Name: security.Sanitize(c.Name), Corporation: security.Sanitize(c.CorporationName),
		Alliance: security.Sanitize(c.AllianceName), Label: c.AccountLabel, TokenStatus: c.TokenStatus}
	set, err := sp.Store.Skills(ctx, c.ID)
	if err == nil {
		card.TotalSP, card.Synced = set.TotalSP, true
	} else if !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	queue, _, err := sp.Store.Queue(ctx, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	for _, e := range queue {
		if e.FinishDate != nil && e.FinishDate.After(card.QueueEnds) {
			card.QueueEnds = *e.FinishDate
		}
	}
	card.Endpoints, err = sp.Store.ListSyncState(ctx, c.ID)
	return card, err
}

func (s *userPages) addCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	state := eveState(randomState(), sessionOf(r))
	s.setCookie(w, stateCookie, state, "/callback", int(stateLifetime/time.Second))
	http.Redirect(w, r, s.sso.AuthorizeURL(state), http.StatusSeeOther)
}

func (s *userPages) callback(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	s.setCookie(w, stateCookie, "", "/callback", -1) // a state works once
	q := r.URL.Query()
	random, _, _ := strings.Cut(q.Get("state"), ".")
	if !stateMatches(r, stateCookie, q) || !hmac.Equal([]byte(q.Get("state")), []byte(eveState(random, sessionOf(r)))) {
		http.Error(w, "This sign-in link is not valid or has expired. Start again from the panel.", http.StatusBadRequest)
		return
	}
	if q.Get("code") == "" {
		http.Error(w, "EVE did not authorize the character. Start again from the panel.", http.StatusBadRequest)
		return
	}
	signInFailed := func(what string, err error) {
		s.log.Error("panel: sign-in failed", "step", what, "err", err)
		http.Error(w, "EVE sign-in failed. Start again from the panel.", http.StatusBadGateway)
	}
	tok, err := s.sso.Exchange(r.Context(), q.Get("code"))
	if err != nil {
		signInFailed("exchange", err)
		return
	}
	id, err := s.sso.Verify(r.Context(), tok.AccessToken)
	if err != nil {
		signInFailed("verify", err)
		return
	}
	enc, err := sp.Box.Seal([]byte(tok.RefreshToken))
	if err != nil {
		s.fail(w, "seal refresh token", err)
		return
	}
	status := store.TokenOK
	for _, want := range sso.Scopes {
		if !slices.Contains(id.Scopes, want) {
			status = store.TokenMissingScopes
		}
	}
	if !s.sensitive(w, r, "character_added", security.Sanitize(id.Name)) {
		return
	}
	err = sp.AddCharacter(r.Context(), store.Character{ID: id.CharacterID, Name: id.Name, Scopes: id.Scopes,
		TokenStatus: status, RefreshTokenEnc: enc, AddedAt: s.now()})
	switch {
	case errors.Is(err, store.ErrClaimed):
		s.alerts.Notify("character_claimed", map[string]string{"user": who(r).Name, "source_ip": callerOf(r).ip})
		http.Error(w, "This character can't be added. Ask the admin.", http.StatusConflict)
		return
	case errors.Is(err, store.ErrStopped):
		http.Error(w, suspendedText, http.StatusForbidden)
		return
	case err != nil:
		s.fail(w, "store character", err)
		return
	}
	s.forget(sp.UserID(), id.CharacterID)
	s.log.Info("character signed in", "character", id.CharacterID, "status", status)
	s.syncInBackground(r.Context(), sp, id.CharacterID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *userPages) syncInBackground(ctx context.Context, sp *accounts.Space, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
	go func() {
		defer cancel()
		if err := s.syncNow(ctx, sp, id); err != nil {
			s.log.Warn("sync after panel action failed", "character", id, "err", err)
		}
	}()
}

// character loads the user's {id} character, answering 404 or 500 itself.
func (s *userPages) character(w http.ResponseWriter, r *http.Request, sp *accounts.Space) (store.Character, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Character{}, false
	}
	c, err := sp.Store.GetCharacter(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return c, false
	}
	if err != nil {
		s.fail(w, "read character", err)
		return c, false
	}
	return c, true
}

func (s *userPages) removeCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	if !s.sensitive(w, r, "character_removed", security.Sanitize(c.Name)) {
		return
	}
	// Best effort: a character EVE cannot revoke right now is still removed.
	if rt, err := sp.Box.Open(c.RefreshTokenEnc); err != nil {
		s.log.Warn("removed character's token cannot be opened to revoke it", "character", c.ID)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), revokeTimeout)
		if err := s.sso.Revoke(ctx, string(rt)); err != nil {
			s.log.Warn("removed character's grant was not revoked at EVE", "character", c.ID, "err", err)
		}
		cancel()
	}
	if err := sp.RemoveCharacter(r.Context(), c.ID); err != nil {
		s.fail(w, "remove character", err)
		return
	}
	s.forget(sp.UserID(), c.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *userPages) syncCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	s.syncInBackground(r.Context(), sp, c.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *userPages) labelCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	if err := sp.Store.SetAccountLabel(r.Context(), c.ID, security.Sanitize(r.PostFormValue("label"))); err != nil {
		s.fail(w, "label character", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
