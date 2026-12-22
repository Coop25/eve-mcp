package store

import "testing"

func TestAddSetting_OnlyOnce(t *testing.T) {
	s := newStore(t)
	if added, err := s.AddSetting(ctx, "k", "1"); !added || err != nil {
		t.Fatalf("%v %v", added, err)
	}
	if added, err := s.AddSetting(ctx, "k", "2"); added || err != nil {
		t.Fatalf("second: %v %v", added, err)
	}
	if v, _, _ := s.GetSetting(ctx, "k"); v != "1" {
		t.Errorf("value %q", v)
	}
}
