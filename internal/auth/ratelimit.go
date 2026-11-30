package auth

import (
	"sync"
	"time"
)

// Limiter limits failed logins per key (the client IP): after 5 failures
// within 15 minutes, further attempts are refused until the oldest failure in
// the window expires (SPEC §12). Memory is bounded; safe for concurrent use.
type Limiter struct {
	mu          sync.Mutex
	maxFailures int
	window      time.Duration
	maxKeys     int
	now         func() time.Time
	fails       map[string][]time.Time // failures within the window, oldest first
}

// NewLimiter returns a Limiter with the SPEC defaults, tracking at most
// 10 000 addresses. now may be nil.
func NewLimiter(now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{maxFailures: 5, window: 15 * time.Minute, maxKeys: 10000, now: now, fails: map[string][]time.Time{}}
}

// Allow reports whether key may attempt a login now; if not, retryAfter says
// how long to wait.
func (l *Limiter) Allow(key string) (retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	f := l.prune(key, now)
	if len(f) < l.maxFailures {
		return 0, true
	}
	return f[0].Add(l.window).Sub(now), false
}

// Fail records a failed attempt for key.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	f := l.prune(key, now)
	if f == nil && len(l.fails) >= l.maxKeys {
		for k := range l.fails {
			l.prune(k, now)
		}
		if len(l.fails) >= l.maxKeys {
			l.evictStalest()
		}
	}
	l.fails[key] = append(f, now)
}

// Success clears the failures of key.
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}

// prune drops expired failures of key and returns the rest. Callers hold mu.
func (l *Limiter) prune(key string, now time.Time) []time.Time {
	f := l.fails[key]
	i := 0
	for i < len(f) && now.Sub(f[i]) >= l.window {
		i++
	}
	if f = f[i:]; len(f) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = f
	return f
}

// evictStalest forgets the key whose latest failure is oldest. Only reached
// with maxKeys distinct live source addresses. Callers hold mu.
func (l *Limiter) evictStalest() {
	var key string
	var latest time.Time
	for k, f := range l.fails {
		if last := f[len(f)-1]; key == "" || last.Before(latest) {
			key, latest = k, last
		}
	}
	delete(l.fails, key)
}
