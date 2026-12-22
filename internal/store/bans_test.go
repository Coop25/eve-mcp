package store

import (
	"testing"
	"time"
)

func TestBans(t *testing.T) {
	s := newShared(t)
	b := Ban{Addr: "203.0.113.9", Reason: "5 failed sign-ins", Country: "US", At: time.Unix(1000, 0).UTC()}
	if added, err := s.AddBan(ctx, b); !added || err != nil {
		t.Fatalf("%v %v", added, err)
	}
	if added, err := s.AddBan(ctx, Ban{Addr: b.Addr, Reason: "other"}); added || err != nil {
		t.Fatalf("second: %v %v", added, err)
	}
	must(t, func() error { _, err := s.AddBan(ctx, Ban{Addr: "2001:db8::/64", At: time.Unix(2000, 0)}); return err }())
	got, err := s.ListBans(ctx, 10)
	if err != nil || len(got) != 2 || got[0].Addr != "2001:db8::/64" || got[1] != b {
		t.Fatalf("%+v %v", got, err)
	}
	if banned, err := s.IsBanned(ctx, b.Addr); !banned || err != nil {
		t.Errorf("%v %v", banned, err)
	}
	for _, there := range []bool{true, false} {
		if lifted, err := s.RemoveBan(ctx, b.Addr); lifted != there || err != nil {
			t.Errorf("lifted %v, want %v, %v", lifted, there, err)
		}
	}
	if banned, err := s.IsBanned(ctx, b.Addr); banned || err != nil {
		t.Errorf("after removal: %v %v", banned, err)
	}
}
