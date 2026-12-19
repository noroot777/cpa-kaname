package store

import (
	"sync"
	"time"
)

// RateLimiter enforces per-key sliding 60-second RPM caps.
type RateLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	windows map[string][]time.Time
}

func NewRateLimiter(now func() time.Time) *RateLimiter {
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{
		now:     now,
		windows: make(map[string][]time.Time),
	}
}

// Allow checks and records one request against the per-minute limit.
// limit <= 0 disables RPM throttling.
func (r *RateLimiter) Allow(keyID string, limit int) bool {
	if limit <= 0 {
		return true
	}
	now := r.now()
	cutoff := now.Add(-time.Minute)

	r.mu.Lock()
	defer r.mu.Unlock()

	hits := r.windows[keyID]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		r.windows[keyID] = kept
		return false
	}
	kept = append(kept, now)
	r.windows[keyID] = kept
	return true
}

func (r *RateLimiter) Reset(keyID string) {
	r.mu.Lock()
	delete(r.windows, keyID)
	r.mu.Unlock()
}
