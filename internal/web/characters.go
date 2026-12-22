package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	stateCookie   = "eve_state"
	stateLifetime = 10 * time.Minute
	revokeTimeout = 10 * time.Second
	syncTimeout   = 2 * time.Minute
	syncWait      = 3 * time.Second

	unknownScopeText = "This server asked EVE for permissions that its application at EVE does not have yet. The admin has to add them at developers.eveonline.com. The README has the whole list, and so does the command “eve-mcp scopes”. After that, try again."
)

// eveState ties a sign-in at EVE to the panel session that started it: the
// character goes to whoever asked for it, or to nobody. what is a random value,
// followed by the character's ID if the sign-in is for a certain one.
func eveState(what, session string) string {
	m := hmac.New(sha256.New, []byte(session))
	m.Write([]byte("eve sign-in " + what))
	return what + "." + hex.EncodeToString(m.Sum(nil))
}

type characterCard struct {
	characterHealth
	Corporation, Alliance, Label string
	TotalSP                      int64
	HasSkills, HasQueue          bool
	Queued                       int       // skills still to finish
	QueueEnds                    time.Time // zero when nothing is training
}

type overviewData struct {
	Local    bool
	Now      time.Time
	Verdict  verdict
	Updated  time.Time // the newest data there is
	Todos    []todo
	Lacking  bool // a character has not been given every permission
	Waiting  int  // actions to decide on
	Cards    []characterCard
	Client   store.Connection // the one used last
	Programs int
}

func (s *userPages) overview(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	chars, err := sp.Store.ListCharacters(r.Context())
	if err != nil {
		s.fail(w, "list characters", err)
		return
	}
	conns, err := sp.Connections(r.Context())
	if err != nil {
		s.fail(w, "list MCP connections", err)
		return
	}
	d := overviewData{Local: s.local, Now: s.now(), Programs: len(conns), Waiting: waitingOf(r)}
	for i, c := range conns {
		if i == 0 || c.LastUsed.After(d.Client.LastUsed) {
			d.Client = c
		}
	}
	var health []characterHealth
	for _, c := range chars {
		card, err := s.card(r.Context(), sp, c, d.Now)
		if err != nil {
			s.fail(w, "read character", err)
			return
		}
		d.Cards, health = append(d.Cards, card), append(health, card.characterHealth)
		d.Lacking = d.Lacking || card.Lacks
		for _, it := range card.Items {
			if it.LastOK.After(d.Updated) {
				d.Updated = it.LastOK
			}
		}
	}
	d.Verdict, d.Todos = verdictOf(health), todosOf(health, len(conns) > 0)
	s.render(w, r, "overview", "Overview", d)
}

func (s *userPages) card(ctx context.Context, sp *accounts.Space, c store.Character, now time.Time) (characterCard, error) {
	card := characterCard{Corporation: security.Sanitize(c.CorporationName), Alliance: security.Sanitize(c.AllianceName), Label: c.AccountLabel}
	set, err := sp.Store.Skills(ctx, c.ID)
	if err == nil {
		card.TotalSP, card.HasSkills = set.TotalSP, true
	} else if !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	queue, _, err := sp.Store.Queue(ctx, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return card, err
	}
	card.HasQueue = err == nil
	for _, e := range queue {
		if e.FinishDate != nil && !e.FinishDate.After(now) {
			continue // finished since the last update
		}
		card.Queued++
		if e.FinishDate != nil && e.FinishDate.After(card.QueueEnds) {
			card.QueueEnds = *e.FinishDate
		}
	}
	states, err := sp.Store.ListSyncState(ctx, c.ID)
	card.characterHealth = healthOf(ctx, sp.Store, c, s.endpoints, security.Sanitize(c.Name), states, now)
	return card, err
}

func (s *userPages) addCharacter(w http.ResponseWriter, r *http.Request, _ *accounts.Space) {
	s.toEVE(w, r, randomState(), nil)
}

func (s *userPages) authorizeCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	if c, ok := s.character(w, r, sp); ok {
		s.authorize(w, r, c.ID, c.Options)
	}
}

// authorize asks at EVE for what a character needs for its options. Only that
// character is taken when the browser comes back.
func (s *userPages) authorize(w http.ResponseWriter, r *http.Request, id int64, options []string) {
	s.toEVE(w, r, randomState()+"."+strconv.FormatInt(id, 10), options)
}

func (s *userPages) toEVE(w http.ResponseWriter, r *http.Request, what string, options []string) {
	state := eveState(what, sessionOf(r))
	s.setCookie(w, stateCookie, state, "/callback", int(stateLifetime/time.Second))
	http.Redirect(w, r, s.sso.AuthorizeURL(state, perms.Scopes(options)), http.StatusSeeOther)
}

func (s *userPages) callback(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	s.setCookie(w, stateCookie, "", "/callback", -1) // a state works once
	q := r.URL.Query()
	what := q.Get("state")
	what = what[:max(strings.LastIndex(what, "."), 0)]
	if !stateMatches(r, stateCookie, q) || !hmac.Equal([]byte(q.Get("state")), []byte(eveState(what, sessionOf(r)))) {
		s.message(w, r, http.StatusBadRequest, "That didn't work", "This sign-in link is not valid or has expired. Start again from the overview.")
		return
	}
	_, wanted, _ := strings.Cut(what, ".") // the character it is for, "" for any
	failed := "No character was added"
	if wanted != "" {
		failed = "The character was not authorized"
	}
	if q.Get("code") == "" && strings.Contains(q.Get("error")+" "+q.Get("error_description"), "scope") {
		s.log.Warn("panel: EVE refused a sign-in: its application lacks permissions this server asks for")
		s.message(w, r, http.StatusBadGateway, failed, unknownScopeText)
		return
	}
	if q.Get("code") == "" {
		s.message(w, r, http.StatusBadRequest, failed, "EVE did not authorize the character. If you didn't cancel this yourself, try again.")
		return
	}
	signInFailed := func(what string, err error) {
		s.log.Error("panel: sign-in failed", "step", what, "err", err)
		s.message(w, r, http.StatusBadGateway, failed, "EVE's sign-in failed. Try again in a few minutes.")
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
	had, err := sp.Store.GetCharacter(r.Context(), id.CharacterID) // for its options
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, "read character", err)
		return
	}
	if wanted != "" && (wanted != strconv.FormatInt(id.CharacterID, 10) || err != nil) { // or it was removed meanwhile
		s.message(w, r, http.StatusConflict, failed, "At EVE you chose "+security.Sanitize(id.Name)+", but this sign-in was for another character. Nothing was changed. Start again from the overview and choose the right one.")
		return
	}
	status := store.TokenOK
	if len(perms.Missing(store.Character{Scopes: id.Scopes, Options: had.Options})) > 0 {
		status = store.TokenMissingScopes
	}
	if !s.sensitive(w, r, "character_added", security.Sanitize(id.Name)) {
		return
	}
	err = sp.AddCharacter(r.Context(), store.Character{ID: id.CharacterID, Name: id.Name, Scopes: id.Scopes,
		TokenStatus: status, RefreshTokenEnc: enc, AddedAt: s.now()})
	switch {
	case errors.Is(err, store.ErrClaimed):
		s.alerts.Notify("character_claimed", map[string]string{"user": who(r).Name, "source_ip": callerOf(r).ip})
		s.message(w, r, http.StatusConflict, "No character was added", "This character can't be added. Ask the admin.")
		return
	case errors.Is(err, store.ErrStopped):
		s.message(w, r, http.StatusForbidden, "No access", suspendedText)
		return
	case err != nil:
		s.fail(w, "store character", err)
		return
	}
	s.forget(sp.UserID(), id.CharacterID)
	if status == store.TokenMissingScopes && wanted == "" {
		// Added again without what its options need: ask for that too.
		s.authorize(w, r, id.CharacterID, had.Options)
		return
	}
	s.syncFor(r.Context(), sp, id.CharacterID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// syncFor syncs a character, and returns what to say about it. It waits only a
// moment, so that the next page usually has the new data; the sync goes on.
func (s *userPages) syncFor(ctx context.Context, sp *accounts.Space, id int64) (note string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		err := s.syncNow(ctx, sp, id)
		if err != nil {
			s.log.Warn("sync after panel action failed", "character", id, "err", err)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return "sync_failed"
		}
		return "synced"
	case <-time.After(syncWait):
		return "syncing"
	}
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
	s.back(w, r, "/", "removed_char")
}

func (s *userPages) syncCharacter(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	c, ok := s.character(w, r, sp)
	if !ok {
		return
	}
	s.back(w, r, "/", s.syncFor(r.Context(), sp, c.ID))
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
	s.back(w, r, "/", "labeled")
}
