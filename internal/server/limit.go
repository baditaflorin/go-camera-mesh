package server

import (
	"sync"
	"time"
)

// failLimiter slows down guessing: after a few failures a key must wait, and the wait grows.
type failLimiter struct {
	mu   sync.Mutex
	m    map[string]*failState
	now  func() time.Time
	free int           // failures allowed before any wait
	base time.Duration // first wait; doubles with each further failure
	max  time.Duration
	last time.Time // when the table was last swept
}

const tableCap = 50000 // entries a limiter table may hold; above this, arbitrary entries are dropped

type failState struct {
	n     int
	until time.Time
	last  time.Time
}

func newFailLimiter(now func() time.Time) *failLimiter {
	return &failLimiter{m: map[string]*failState{}, now: now, free: 4, base: 2 * time.Second, max: 15 * time.Minute}
}

// blocked reports how long the key must still wait.
func (l *failLimiter) blocked(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.m[key]
	if f == nil {
		return 0, false
	}
	if d := f.until.Sub(l.now()); d > 0 {
		return d, true
	}
	return 0, false
}

func (l *failLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.chargeLocked(key)
}

// take is "check, then charge" in one step: a burst of parallel requests cannot all pass the check
// before any of them is counted. The charge is given back with refund when the attempt turns out fine.
func (l *failLimiter) take(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.m[key]; f != nil {
		if d := f.until.Sub(l.now()); d > 0 {
			return d, false
		}
	}
	l.chargeLocked(key)
	return 0, true
}

func (l *failLimiter) chargeLocked(key string) {
	now := l.now()
	if len(l.m) > 5000 && now.Sub(l.last) > time.Minute { // forget old keys, at most once a minute
		l.last = now
		for k, f := range l.m {
			if now.Sub(f.last) > time.Hour {
				delete(l.m, k)
			}
		}
	}
	for k := range l.m { // hard cap: a flood of new keys cannot grow the table or slow us down
		if len(l.m) < tableCap {
			break
		}
		delete(l.m, k)
	}
	f := l.m[key]
	if f == nil {
		f = &failState{}
		l.m[key] = f
	}
	if now.Sub(f.last) > time.Hour {
		f.n = 0 // an old streak is forgiven
	}
	f.n++
	f.last = now
	if f.n > l.free {
		d := l.base
		for i := l.free + 1; i < f.n && d < l.max; i++ {
			d *= 2
		}
		if d > l.max {
			d = l.max
		}
		f.until = now.Add(d)
	}
}

// refund takes back one failure charged in advance (the attempt turned out fine).
func (l *failLimiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.m[key]
	if f == nil {
		return
	}
	if f.n--; f.n <= 0 {
		delete(l.m, key)
		return
	}
	if f.n <= l.free {
		f.until = time.Time{}
	}
}

func (l *failLimiter) ok(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// bucket is a token bucket.
type bucket struct {
	tokens float64
	last   time.Time
}

func (b *bucket) allow(now time.Time, rate, burst float64) bool {
	if b.last.IsZero() {
		b.tokens = burst
	} else {
		b.tokens += now.Sub(b.last).Seconds() * rate
		if b.tokens > burst {
			b.tokens = burst
		}
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// rateLimiter is a token bucket per key.
type rateLimiter struct {
	mu    sync.Mutex
	m     map[string]*bucket
	now   func() time.Time
	rate  float64
	burst float64
	last  time.Time
}

func newRateLimiter(now func() time.Time, rate, burst float64) *rateLimiter {
	return &rateLimiter{m: map[string]*bucket{}, now: now, rate: rate, burst: burst}
}

func (r *rateLimiter) allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if len(r.m) > 5000 && now.Sub(r.last) > time.Minute {
		r.last = now
		for k, b := range r.m {
			if now.Sub(b.last) > time.Minute {
				delete(r.m, k)
			}
		}
	}
	for k := range r.m {
		if len(r.m) < tableCap {
			break
		}
		delete(r.m, k)
	}
	b := r.m[key]
	if b == nil {
		b = &bucket{}
		r.m[key] = b
	}
	return b.allow(now, r.rate, r.burst)
}
