package security

import (
	"sync"
	"time"
)

const (
	lockoutFailures = 5
	lockoutWindow   = 10 * time.Minute
	lockoutFor      = 15 * time.Minute
)

// Lockout closes the public listener after repeated failed checks (SEC-13).
type Lockout struct {
	now     func() time.Time
	onStart func()

	mu       sync.Mutex
	failures []time.Time
	until    time.Time
}

// NewLockout builds a Lockout; onStart (may be nil) runs when one begins.
func NewLockout(now func() time.Time, onStart func()) *Lockout {
	return &Lockout{now: now, onStart: onStart}
}

// Fail counts one failed check.
func (l *Lockout) Fail() {
	if l.fail() && l.onStart != nil {
		l.onStart()
	}
}

func (l *Lockout) fail() (started bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Before(l.until) {
		return false
	}
	recent := l.failures[:0]
	for _, t := range l.failures {
		if now.Sub(t) < lockoutWindow {
			recent = append(recent, t)
		}
	}
	l.failures = append(recent, now)
	if len(l.failures) < lockoutFailures {
		return false
	}
	l.failures, l.until = nil, now.Add(lockoutFor)
	return true
}

// Locked reports whether the listener is locked, and until when.
func (l *Lockout) Locked() (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now().Before(l.until), l.until
}

// Clear ends a lockout and forgets past failures.
func (l *Lockout) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures, l.until = nil, time.Time{}
}

// UserLockouts are one Lockout per user, for failures behind that user's own
// Access token: guessing at one user's MCP token does not stop the others.
type UserLockouts struct {
	now     func() time.Time
	onStart func(userID string)

	mu sync.Mutex
	m  map[string]*Lockout
}

// NewUserLockouts builds a UserLockouts; onStart (may be nil) runs when a
// user's lockout begins.
func NewUserLockouts(now func() time.Time, onStart func(userID string)) *UserLockouts {
	return &UserLockouts{now: now, onStart: onStart, m: map[string]*Lockout{}}
}

func (l *UserLockouts) of(userID string) *Lockout {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m[userID] == nil {
		l.m[userID] = NewLockout(l.now, func() {
			if l.onStart != nil {
				l.onStart(userID)
			}
		})
	}
	return l.m[userID]
}

// Fail counts one wrong MCP token for a user.
func (l *UserLockouts) Fail(userID string) { l.of(userID).Fail() }

// Locked reports whether MCP is locked for a user, and until when.
func (l *UserLockouts) Locked(userID string) (bool, time.Time) { return l.of(userID).Locked() }

// Clear ends a user's lockout.
func (l *UserLockouts) Clear(userID string) { l.of(userID).Clear() }
