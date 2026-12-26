// Package limit bounds how often something may happen, for each of many keys.
package limit

import (
	"sync"
	"time"
)

// Limiter holds one token bucket per key. It lives in memory, which is exact
// because there is a single replica (SPEC §14).
type Limiter[K comparable] struct {
	mu      sync.Mutex
	perHour float64
	buckets map[K]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func PerHour[K comparable](n int) *Limiter[K] {
	return &Limiter[K]{perHour: float64(n), buckets: map[K]*bucket{}}
}

// Allow takes a token from key's bucket, or reports that it is empty.
func (l *Limiter[K]) Allow(key K, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, b := range l.buckets {
		// A full bucket is indistinguishable from a new one.
		if k != key && l.level(b, now) >= l.perHour {
			delete(l.buckets, k)
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.perHour}
		l.buckets[key] = b
	}
	b.tokens, b.last = l.level(b, now), now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Ready reports whether Allow would succeed, and takes nothing.
func (l *Limiter[K]) Ready(key K, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	return !ok || l.level(b, now) >= 1
}

func (l *Limiter[K]) level(b *bucket, now time.Time) float64 {
	if b.last.IsZero() || !now.After(b.last) {
		return b.tokens
	}
	return min(l.perHour, b.tokens+now.Sub(b.last).Hours()*l.perHour)
}
