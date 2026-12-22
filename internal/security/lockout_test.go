package security

import (
	"testing"
	"time"
)

func TestLockout_TripsAndExpires(t *testing.T) {
	now, starts := t0, 0
	l := NewLockout(func() time.Time { return now }, func() { starts++ })
	for range 4 {
		l.Fail()
	}
	if locked, _ := l.Locked(); locked {
		t.Fatal("locked after 4 failures")
	}
	l.Fail()
	locked, until := l.Locked()
	if !locked || !until.Equal(t0.Add(15*time.Minute)) || starts != 1 {
		t.Fatalf("locked %v until %v, onStart %d", locked, until, starts)
	}
	l.Fail()
	if _, u := l.Locked(); !u.Equal(until) || starts != 1 {
		t.Error("a failure while locked restarted the lockout")
	}
	now = t0.Add(15*time.Minute - time.Second)
	if locked, _ := l.Locked(); !locked {
		t.Error("unlocked early")
	}
	now = t0.Add(15 * time.Minute)
	if locked, _ := l.Locked(); locked {
		t.Error("still locked after 15 minutes")
	}
	l.Fail()
	if locked, _ := l.Locked(); locked {
		t.Error("old failures counted again")
	}
}

func TestLockout_WindowSlides(t *testing.T) {
	now := t0
	l := NewLockout(func() time.Time { return now }, nil)
	for range 4 {
		l.Fail()
	}
	now = now.Add(11 * time.Minute)
	l.Fail()
	if locked, _ := l.Locked(); locked {
		t.Error("failures older than 10 minutes counted")
	}
}

func TestLockout_Clear(t *testing.T) {
	l := NewLockout(func() time.Time { return t0 }, nil)
	for range 5 {
		l.Fail()
	}
	l.Clear()
	if locked, _ := l.Locked(); locked {
		t.Error("locked after Clear")
	}
	for range 4 {
		l.Fail()
	}
	if locked, _ := l.Locked(); locked {
		t.Error("Clear kept old failures")
	}
}

func TestUserLockouts(t *testing.T) {
	now := t0
	var started []string
	l := NewUserLockouts(func() time.Time { return now }, func(id string) { started = append(started, id) })
	for range 5 {
		l.Fail("a")
	}
	l.Fail("b")
	if locked, until := l.Locked("a"); !locked || !until.Equal(t0.Add(15*time.Minute)) {
		t.Errorf("a: %v %v", locked, until)
	}
	if locked, _ := l.Locked("b"); locked {
		t.Error("one user's failures locked another")
	}
	if len(started) != 1 || started[0] != "a" {
		t.Errorf("started %v", started)
	}
	l.Clear("a")
	if locked, _ := l.Locked("a"); locked {
		t.Error("still locked after Clear")
	}
}
