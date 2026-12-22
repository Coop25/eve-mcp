package store

import (
	"testing"
	"time"
)

func TestSyncState_UpsertAndList(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	if _, ok, err := s.GetSyncState(ctx, 7, "skills"); ok || err != nil {
		t.Fatalf("missing: %v %v", ok, err)
	}
	must(t, s.PutSyncState(ctx, SyncState{CharacterID: 7, Endpoint: "skills", LastError: "HTTP 503", Failures: 2, ExpiresAt: t0}))
	want := SyncState{CharacterID: 7, Endpoint: "skills", ETag: `"x"`, ExpiresAt: t0.Add(time.Hour), LastOK: t0}
	must(t, s.PutSyncState(ctx, want))
	got, ok, err := s.GetSyncState(ctx, 7, "skills")
	if err != nil || !ok || got != want {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	must(t, s.PutSyncState(ctx, SyncState{CharacterID: 7, Endpoint: "attributes"}))
	l, err := s.ListSyncState(ctx, 7)
	if err != nil || len(l) != 2 || l[0].Endpoint != "attributes" || !l[0].LastOK.IsZero() || !l[0].ExpiresAt.IsZero() || l[1] != want {
		t.Fatalf("list %+v %v", l, err)
	}
}
