package secret

import (
	"bytes"
	"crypto/rand"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	var key [32]byte
	_, _ = rand.Read(key[:])
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBox_RoundTrip(t *testing.T) {
	b := newBox(t)
	s1, err1 := b.Seal([]byte("refresh"))
	s2, err2 := b.Seal([]byte("refresh"))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if bytes.Equal(s1, s2) {
		t.Error("two seals of the same value are equal")
	}
	if bytes.Contains(s1, []byte("refresh")) {
		t.Error("sealed value contains the plaintext")
	}
	if got, err := b.Open(s1); err != nil || string(got) != "refresh" {
		t.Errorf("Open = %q, %v", got, err)
	}
}

func TestBox_TamperFails(t *testing.T) {
	b := newBox(t)
	s, _ := b.Seal([]byte("refresh"))
	for i := range s {
		bad := bytes.Clone(s)
		bad[i] ^= 1
		if _, err := b.Open(bad); err == nil {
			t.Fatalf("byte %d flipped, still opens", i)
		}
	}
	if _, err := b.Open(s[:5]); err == nil {
		t.Error("short input opens")
	}
	if _, err := newBox(t).Open(s); err == nil {
		t.Error("another key opens it")
	}
}
