package store

import (
	"crypto/rand"
	"path/filepath"
	"testing"
	"time"
)

func TestLastBackup(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s, err := OpenShared(filepath.Join(t.TempDir(), "s.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if at, err := s.LastBackup(t.Context()); err != nil || !at.IsZero() {
		t.Fatalf("before any backup: %v %v", at, err)
	}
	want := time.Date(2026, 12, 22, 4, 15, 0, 0, time.UTC)
	if err := s.SetLastBackup(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if at, err := s.LastBackup(t.Context()); err != nil || !at.Equal(want) {
		t.Fatalf("got %v %v", at, err)
	}
}
