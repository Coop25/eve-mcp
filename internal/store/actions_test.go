package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func askMail(t *testing.T, u *User, at time.Time) string {
	t.Helper()
	if err := u.AskAction(ctx, Action{CharacterID: 7, Option: "act_social", Kind: "send_mail", Body: []byte(`{"x":1}`)}, at); err != nil {
		t.Fatal(err)
	}
	l, err := u.WaitingActions(ctx, at)
	if err != nil || len(l) == 0 {
		t.Fatal(l, err)
	}
	return l[len(l)-1].ID
}

func TestClaimAction_OnlyOneWins(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_social")
	id := askMail(t, u, t0)
	var won atomic.Int32
	var g sync.WaitGroup
	for range 20 {
		g.Go(func() {
			a, err := u.ClaimAction(ctx, id, t0.Add(time.Minute))
			if err == nil {
				won.Add(1)
				if string(a.Body) != `{"x":1}` || a.Option != "act_social" || a.Kind != "send_mail" || a.State != ActionRunning {
					t.Errorf("%+v", a)
				}
			} else if !errors.Is(err, ErrDecided) {
				t.Error(err)
			}
		})
	}
	g.Wait()
	if won.Load() != 1 {
		t.Errorf("%d claims", won.Load())
	}
	// Cut short here, it is never sent again and never said to be done.
	if a, err := u.Action(ctx, id, t0.Add(10*time.Minute)); err != nil || a.State != ActionUnknown {
		t.Errorf("%+v %v", a, err)
	}
	if _, err := u.ClaimAction(ctx, id, t0.Add(10*time.Minute)); !errors.Is(err, ErrDecided) {
		t.Errorf("claimed again: %v", err)
	}
	if err := u.FinishAction(ctx, id, ActionDone, "r"); err != nil {
		t.Fatal(err)
	}
	if err := u.FinishAction(ctx, id, ActionFailed, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("finished twice: %v", err)
	}
	if a, _ := u.Action(ctx, id, t0.Add(48*time.Hour)); a.State != ActionDone || a.Result != "r" {
		t.Errorf("%+v", a)
	}
}

func TestActions_VoidAfterAnHour(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_social")
	id := askMail(t, u, t0)
	at := t0.Add(ActionLife)
	if a, _ := u.Action(ctx, id, at.Add(-time.Millisecond)); a.State != ActionWaiting {
		t.Errorf("just before: %s", a.State)
	}
	for name, f := range map[string]func() error{
		"claim":  func() error { _, err := u.ClaimAction(ctx, id, at); return err },
		"reject": func() error { _, err := u.RejectAction(ctx, id, at); return err },
	} {
		if err := f(); !errors.Is(err, ErrDecided) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if l, _ := u.WaitingActions(ctx, at); len(l) != 0 {
		t.Errorf("waiting: %+v", l)
	}
	if l, _ := u.PastActions(ctx, at, 5); len(l) != 1 || l[0].State != ActionVoid {
		t.Errorf("past: %+v", l)
	}
	// Once somebody noticed, not even a clock set back revives it.
	askMail(t, u, at)
	if _, err := u.ClaimAction(ctx, id, t0); !errors.Is(err, ErrDecided) {
		t.Errorf("clock set back: %v", err)
	}
}

func TestActions_Limits(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_social", "act_ui")
	mail := Action{CharacterID: 7, Option: "act_social", Kind: "send_mail", Body: []byte(`{}`)}
	for i := range maxWaiting {
		if err := u.AskAction(ctx, mail, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := u.AskAction(ctx, mail, t0.Add(time.Minute)); !errors.Is(err, ErrTooMany) {
		t.Errorf("one more waiting: %v", err)
	}
	if err := u.AskAction(ctx, mail, t0.Add(ActionLife)); err != nil {
		t.Errorf("after the first is void: %v", err)
	}

	way := Action{CharacterID: 7, Option: "act_ui", Kind: "set_waypoint", Body: []byte(`{}`)}
	for i := range maxDirect {
		if _, err := u.StartAction(ctx, way, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := u.StartAction(ctx, way, t0.Add(59*time.Minute)); !errors.Is(err, ErrTooMany) {
		t.Errorf("one more at once: %v", err)
	}
	if _, err := u.StartAction(ctx, way, t0.Add(directSpan)); err != nil {
		t.Errorf("an hour later: %v", err)
	}
	// However many others there are, all that wait are listed.
	if l, _ := u.WaitingActions(ctx, t0.Add(ActionLife)); len(l) != maxWaiting {
		t.Errorf("%d waiting", len(l))
	}
}

func TestActions_OldOnesAreDeleted(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_ui")
	way := Action{CharacterID: 7, Option: "act_ui", Kind: "set_waypoint", Body: []byte(`{}`)}
	if err := u.write(ctx, func(tx *sql.Tx) error { // many a minute, quickly
		for i := range keepNewest + 30 {
			if _, err := tx.Exec("INSERT INTO actions (id, character_id, kind, body, state, created_at, decided_at) VALUES (?, 7, 'act_ui/set_waypoint', '{}', 'done', ?, ?)",
				fmt.Sprint(i), toMillis(t0)+int64(i), toMillis(t0)+int64(i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(2 * time.Hour)
	if _, err := u.StartAction(ctx, way, at); err != nil {
		t.Fatal(err)
	}
	if l, _ := u.PastActions(ctx, at, 1000); len(l) > keepNewest+1 || len(l) < keepNewest {
		t.Errorf("%d kept", len(l))
	}
	at = at.Add(keepActions + time.Hour)
	if _, err := u.StartAction(ctx, way, at); err != nil {
		t.Fatal(err)
	}
	if l, _ := u.PastActions(ctx, at, 1000); len(l) != 1 {
		t.Errorf("%d after a month", len(l))
	}
}

func TestActions_NeedTheOption(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_social", "act_ui")
	mail := askMail(t, u, t0)
	if _, err := u.StartAction(ctx, Action{CharacterID: 7, Option: "act_ui", Kind: "set_waypoint", Body: []byte(`{}`)}, t0); err != nil {
		t.Fatal(err)
	}
	// Taken away in the instant before the claim.
	if _, err := u.db.Exec("UPDATE characters SET options = 'act_ui'"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.ClaimAction(ctx, mail, t0); !errors.Is(err, ErrOptionOff) {
		t.Errorf("claim: %v", err)
	}
	if err := u.AskAction(ctx, Action{CharacterID: 7, Option: "act_social", Kind: "send_mail", Body: []byte(`{}`)}, t0); !errors.Is(err, ErrOptionOff) {
		t.Errorf("ask: %v", err)
	}
	if err := u.SetOptions(ctx, 7, []string{"act_ui"}, Synced{}); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Action(ctx, mail, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("the mail outlives its option: %v", err)
	}
	if l, _ := u.PastActions(ctx, t0, 5); len(l) != 1 {
		t.Errorf("left: %+v", l)
	}
}

// After a restore a character can be somebody else's by now.
func TestActions_OfHiddenCharacters(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "act_social")
	id := askMail(t, u, t0)
	u.Hide([]int64{7})
	_, get := u.Action(ctx, id, t0)
	_, claim := u.ClaimAction(ctx, id, t0)
	ask := u.AskAction(ctx, Action{CharacterID: 7, Option: "act_social", Kind: "send_mail"}, t0)
	l, _ := u.WaitingActions(ctx, t0)
	if got := fmt.Sprint(get, claim, ask, len(l)); got != strings.Repeat(ErrNotFound.Error()+" ", 3)+"0" {
		t.Error(got)
	}
}
