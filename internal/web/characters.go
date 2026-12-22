package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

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

type characterCard struct {
	ID                                              int64
	Name, Corporation, Alliance, Label, TokenStatus string
	TotalSP                                         int64
	Synced                                          bool
	QueueEnds                                       time.Time // zero when nothing is training
	Endpoints                                       []store.SyncState
}

func (s *server) characters(w http.ResponseWriter, r *http.Request) {
	chars, err := s.Store.ListCharacters(r.Context())
	if err != nil {
		s.fail(w, "list characters", err)
		return
	}
	var cards []characterCard
	for _, c := range chars {
		card, err := s.card(r.Context(), c)
		if err != nil {
			s.fail(w, "read character", err)
			return
		}
		cards = append(cards, card)
	}
	s.render(w, "characters", "Characters", cards)
}

func (s *server) card(ctx context.Context, c store.Character) (characterCard, error) {
	card := characterCard{ID: c.ID, Name: security.Sanitize(c.Name), Corporation: security.Sanitize(c.CorporationName),
		Alliance: security.Sanitize(c.AllianceName), Label: c.AccountLabel, TokenStatus: c.TokenStatus}
	set, err := s.Store.Skills(ctx, c.ID)
	if err == nil {
		card.TotalSP, card.Synced = set.TotalSP, true
	} else if !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	queue, _, err := s.Store.Queue(ctx, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	for _, e := range queue {
		if e.FinishDate != nil && e.FinishDate.After(card.QueueEnds) {
			card.QueueEnds = *e.FinishDate
		}
	}
	card.Endpoints, err = s.Store.ListSyncState(ctx, c.ID)
	return card, err
}

func setStateCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: value, Path: "/callback", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func (s *server) addCharacter(w http.ResponseWriter, r *http.Request) {
	state := randomState()
	setStateCookie(w, state, int(stateLifetime/time.Second))
	http.Redirect(w, r, s.SSO.AuthorizeURL(state), http.StatusSeeOther)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	setStateCookie(w, "", -1) // a state works once
	q := r.URL.Query()
	c, err := r.Cookie(stateCookie)
	if err != nil || c.Value == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(q.Get("state"))) != 1 {
		http.Error(w, "This sign-in link is not valid or has expired. Start again from the panel.", http.StatusBadRequest)
		return
	}
	if q.Get("code") == "" {
		http.Error(w, "EVE did not authorize the character. Start again from the panel.", http.StatusBadRequest)
		return
	}
	signInFailed := func(what string, err error) {
		s.Log.Error("panel: sign-in failed", "step", what, "err", err)
		http.Error(w, "EVE sign-in failed. Start again from the panel.", http.StatusBadGateway)
	}
	tok, err := s.SSO.Exchange(r.Context(), q.Get("code"))
	if err != nil {
		signInFailed("exchange", err)
		return
	}
	id, err := s.SSO.Verify(r.Context(), tok.AccessToken)
	if err != nil {
		signInFailed("verify", err)
		return
	}
	enc, err := s.Box.Seal([]byte(tok.RefreshToken))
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
	err = s.Store.UpsertCharacter(r.Context(), store.Character{ID: id.CharacterID, Name: id.Name, Scopes: id.Scopes,
		TokenStatus: status, RefreshTokenEnc: enc, AddedAt: s.Now()})
	if err != nil {
		s.fail(w, "store character", err)
		return
	}
	s.Forget(id.CharacterID)
	s.Log.Info("character signed in", "character", id.CharacterID, "status", status)
	s.syncInBackground(r.Context(), id.CharacterID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) syncInBackground(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
	go func() {
		defer cancel()
		if err := s.SyncNow(ctx, id); err != nil {
			s.Log.Warn("sync after panel action failed", "character", id, "err", err)
		}
	}()
}

// character loads the {id} character, answering 404 or 500 itself.
func (s *server) character(w http.ResponseWriter, r *http.Request) (store.Character, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Character{}, false
	}
	c, err := s.Store.GetCharacter(r.Context(), id)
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

func (s *server) removeCharacter(w http.ResponseWriter, r *http.Request) {
	c, ok := s.character(w, r)
	if !ok {
		return
	}
	if !s.sensitive(w, r, "character_removed", security.Sanitize(c.Name)) {
		return
	}
	// Best effort: a character EVE cannot revoke right now is still removed.
	if rt, err := s.Box.Open(c.RefreshTokenEnc); err != nil {
		s.Log.Warn("removed character's token cannot be opened to revoke it", "character", c.ID)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), revokeTimeout)
		if err := s.SSO.Revoke(ctx, string(rt)); err != nil {
			s.Log.Warn("removed character's grant was not revoked at EVE", "character", c.ID, "err", err)
		}
		cancel()
	}
	if err := s.Store.DeleteCharacter(r.Context(), c.ID); err != nil {
		s.fail(w, "remove character", err)
		return
	}
	s.Forget(c.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) syncCharacter(w http.ResponseWriter, r *http.Request) {
	c, ok := s.character(w, r)
	if !ok {
		return
	}
	s.syncInBackground(r.Context(), c.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) labelCharacter(w http.ResponseWriter, r *http.Request) {
	c, ok := s.character(w, r)
	if !ok {
		return
	}
	if err := s.Store.SetAccountLabel(r.Context(), c.ID, security.Sanitize(r.PostFormValue("label"))); err != nil {
		s.fail(w, "label character", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
