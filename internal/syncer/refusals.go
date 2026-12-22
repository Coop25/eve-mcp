package syncer

import (
	"sync"
	"time"
)

// refusals are the structures whose names EVE did not tell a character lately.
// They are only kept in memory: what they are of is nobody else's business.
type refusals struct {
	mu    sync.Mutex
	until map[refusal]time.Time
}

type refusal struct {
	user            string
	char, structure int64
}

const maxRefusals = 50_000

func (r *refusals) add(user string, char, structure int64, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.until == nil || len(r.until) >= maxRefusals {
		r.until = map[refusal]time.Time{}
	}
	r.until[refusal{user, char, structure}] = now.Add(unknownLife)
}

func (r *refusals) has(user string, char, structure int64, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return now.Before(r.until[refusal{user, char, structure}])
}
