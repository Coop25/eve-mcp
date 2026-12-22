package store

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func addUser(t *testing.T, s *Shared, n int) UserRow {
	t.Helper()
	u := UserRow{ID: fmt.Sprintf("%032d", n), Name: fmt.Sprintf("User %d", n), DiscordID: fmt.Sprintf("10%d", n), ClientID: fmt.Sprintf("client%d.access", n),
		Admin: n == 0, AddedAt: time.Unix(1000, 0).UTC()}
	must(t, s.AddUser(ctx, u))
	return u
}

func get(t *testing.T, s *Shared, id string) UserRow {
	t.Helper()
	u, ok, err := s.UserBy(ctx, ByID, id)
	if err != nil || !ok {
		t.Fatalf("user %s: %v %v", id, ok, err)
	}
	return u
}

func TestUsers_RoundTrip(t *testing.T) {
	s := newShared(t)
	addUser(t, s, 0)
	u := addUser(t, s, 1)
	must(t, s.SetTokenHash(ctx, u.ID, []byte{1, 2, 3}))
	must(t, s.TouchMCP(ctx, u.ID, time.Unix(2000, 0)))
	_, err := s.Claim(ctx, 90, u.ID)
	must(t, err)
	for key, v := range map[UserKey]string{ByID: u.ID, ByDiscord: u.DiscordID, ByClient: u.ClientID} {
		got, ok, err := s.UserBy(ctx, key, v)
		if err != nil || !ok || got.ID != u.ID || got.Name != u.Name || got.Admin || !bytes.Equal(got.TokenHash, []byte{1, 2, 3}) ||
			!got.LastMCP.Equal(time.Unix(2000, 0)) || !got.AddedAt.Equal(u.AddedAt) || got.Characters != 1 {
			t.Errorf("by %v: %+v %v %v", key, got, ok, err)
		}
	}
	if _, ok, err := s.UserBy(ctx, ByDiscord, "nobody"); ok || err != nil {
		t.Errorf("unknown: %v %v", ok, err)
	}
	if l, err := s.ListUsers(ctx); err != nil || len(l) != 2 || !l[0].Admin {
		t.Errorf("list: %+v %v", l, err)
	}
	must(t, s.DeleteUser(ctx, u.ID))
	if claims, err := s.Claims(ctx, u.ID); err != nil || len(claims) != 0 {
		t.Errorf("claims of a deleted user: %v %v", claims, err)
	}
}

func TestUsers_UniqueKeys(t *testing.T) {
	s := newShared(t)
	addUser(t, s, 0)
	a, b := addUser(t, s, 1), addUser(t, s, 2)
	for want, change := range map[string]func(*UserRow){
		"name":                 func(u *UserRow) { u.Name = "user 1" }, // case does not tell users apart
		"Discord ID":           func(u *UserRow) { u.DiscordID = a.DiscordID },
		"Cloudflare client ID": func(u *UserRow) { u.ClientID = a.ClientID },
	} {
		n := UserRow{ID: "new", Name: "New", DiscordID: "1", ClientID: "new.access"}
		change(&n)
		var used ErrInUse
		if err := s.AddUser(ctx, n); !errors.As(err, &used) || used.What != want {
			t.Errorf("add with the %s taken: %v", want, err)
		}
		e := b
		change(&e)
		if err := s.EditUser(ctx, b.ID, e.Name, e.DiscordID, e.ClientID); !errors.As(err, &used) || used.What != want {
			t.Errorf("edit with the %s taken: %v", want, err)
		}
	}
	if got := get(t, s, b.ID); got.Name != b.Name || got.Epoch != 0 {
		t.Errorf("a refused edit changed %+v", got)
	}
	must(t, s.EditUser(ctx, b.ID, "USER 2", b.DiscordID, "other.access")) // own values are no clash
}

func TestUsers_EpochRises(t *testing.T) {
	s := newShared(t)
	admin, a, b := addUser(t, s, 0), addUser(t, s, 1), addUser(t, s, 2)
	must(t, s.SetSuspended(ctx, a.ID, true))
	if u := get(t, s, a.ID); u.Epoch != 1 || !u.Suspended {
		t.Errorf("suspended: %+v", u)
	}
	must(t, s.SetSuspended(ctx, a.ID, false))
	if u := get(t, s, a.ID); u.Epoch != 1 || u.Suspended {
		t.Errorf("restored: %+v", u)
	}
	must(t, s.EditUser(ctx, a.ID, "A", a.DiscordID, a.ClientID))
	must(t, s.SetCutOff(ctx, true))
	must(t, s.SetCutOff(ctx, false))
	for id, want := range map[string]int64{admin.ID: 0, a.ID: 3, b.ID: 1} {
		if got := get(t, s, id).Epoch; got != want {
			t.Errorf("%s: epoch %d, want %d", id, got, want)
		}
	}
	if err := s.SetSuspended(ctx, "nobody", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("suspend nobody: %v", err)
	}
}

func TestClaim_OneOwner(t *testing.T) {
	s := newShared(t)
	addUser(t, s, 0)
	ids := []string{addUser(t, s, 1).ID, addUser(t, s, 2).ID}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := map[string]int{}
	for i := range 20 {
		wg.Go(func() {
			_, err := s.Claim(ctx, 90, ids[i%2])
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				won[ids[i%2]]++
			} else if !errors.Is(err, ErrClaimed) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatalf("claimed by %v", won)
	}
	var winner, loser = ids[0], ids[1]
	if won[winner] == 0 {
		winner, loser = loser, winner
	}
	if won[winner] != 10 {
		t.Errorf("the owner's own claims were refused: %v", won)
	}
	if added, err := s.Claim(ctx, 90, winner); added || err != nil {
		t.Errorf("second claim: %v %v", added, err)
	}
	must(t, s.Release(ctx, 90, loser)) // not theirs to release
	if _, err := s.Claim(ctx, 90, loser); !errors.Is(err, ErrClaimed) {
		t.Errorf("released by somebody else: %v", err)
	}
	must(t, s.Release(ctx, 90, winner))
	if added, err := s.Claim(ctx, 90, loser); !added || err != nil {
		t.Errorf("after release: %v %v", added, err)
	}
}

func TestCutOff_Persists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	for _, want := range []bool{false, true} {
		s, err := OpenShared(path)
		must(t, err)
		if got, err := s.CutOff(ctx); got != want || err != nil {
			t.Errorf("cut off %v %v, want %v", got, err, want)
		}
		must(t, s.SetCutOff(ctx, true))
		must(t, s.Close())
	}
}

func TestAudit_PerUser(t *testing.T) {
	s := newShared(t)
	for _, e := range []AuditEntry{{UserID: "a", Listener: "public", Tool: "mine"}, {UserID: "a", Listener: "panel", Tool: "(x)"}, {UserID: "b", Listener: "public", Tool: "theirs"}, {Listener: "public"}} {
		must(t, s.AddAudit(ctx, e))
	}
	l, err := s.RecentAuditOf(ctx, "a", 10)
	if err != nil || len(l) != 1 || l[0].Tool != "mine" || l[0].UserID != "a" {
		t.Errorf("%+v %v", l, err)
	}
	if l, err := s.RecentAudit(ctx, 10); err != nil || len(l) != 4 {
		t.Errorf("all: %+v %v", l, err)
	}
}
