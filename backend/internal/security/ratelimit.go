package security

import (
	"sync"
	"time"
)

// AuthRateLimiter implements a bounded-memory sliding-window/token-bucket limiter
// to protect login endpoints against credential stuffing and brute-force attacks.
type AuthRateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*tokenBucket
	maxTokens   float64
	refillPerNs float64
	maxEntries  int
	lastSweep   time.Time
}

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

// NewAuthRateLimiter creates a limiter allowing burst requests and refilling at ratePerMinute.
func NewAuthRateLimiter(burst int, ratePerMinute float64) *AuthRateLimiter {
	if burst < 1 {
		burst = 10
	}
	if ratePerMinute <= 0 {
		ratePerMinute = 10
	}
	return &AuthRateLimiter{
		buckets:     make(map[string]*tokenBucket, 256),
		maxTokens:   float64(burst),
		refillPerNs: ratePerMinute / float64(time.Minute),
		maxEntries:  8192,
		lastSweep:   time.Now(),
	}
}

// Allow consumes one token for the given key (e.g. client IP or username) and returns false if exhausted.
func (l *AuthRateLimiter) Allow(key string) bool {
	if l == nil || key == "" {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastSweep) > 5*time.Minute || len(l.buckets) > l.maxEntries {
		cutoff := now.Add(-15 * time.Minute)
		for k, b := range l.buckets {
			if b.lastSeen.Before(cutoff) {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}

	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &tokenBucket{tokens: l.maxTokens - 1, lastSeen: now}
		return true
	}
	elapsed := float64(now.Sub(b.lastSeen))
	if elapsed > 0 {
		b.tokens += elapsed * l.refillPerNs
		if b.tokens > l.maxTokens {
			b.tokens = l.maxTokens
		}
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

// DummyPasswordHash is used to equalize PBKDF2 timing when a login username does not exist,
// eliminating the ~100ms username enumeration timing oracle.
const (
	DummyPasswordSalt = "00112233445566778899aabbccddeeff"
	DummyPasswordHash = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
)
