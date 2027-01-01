package auth

import (
	"crypto/sha256"
	"sync"
	"time"
)

const defaultRateLimiterMaxEntries = 4096

type RateLimiter struct {
	mu          sync.Mutex
	limit       int
	window      time.Duration
	maxEntries  int
	entries     map[string][]time.Time
	overflow    []time.Time
	lastCleanup time.Time
	now         func() time.Time
}

func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		limit:      limit,
		window:     window,
		maxEntries: defaultRateLimiterMaxEntries,
		entries:    make(map[string][]time.Time),
		now:        time.Now,
	}
}

func rateLimitKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return string(sum[:])
}

func (r *RateLimiter) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	cutoff := now.Add(-r.window)
	if r.lastCleanup.IsZero() || now.Sub(r.lastCleanup) >= r.window {
		r.purgeExpiredLocked(cutoff)
		r.lastCleanup = now
	}
	digest := rateLimitKeyDigest(key)
	ts := r.entries[digest]
	keep := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= r.limit {
		r.entries[digest] = keep
		return false
	}
	if _, exists := r.entries[digest]; !exists && len(r.entries) >= r.maxEntries {
		r.purgeExpiredLocked(cutoff)
		if len(r.entries) >= r.maxEntries && !r.evictOldestLocked(cutoff) {
			return r.allowOverflowLocked(now, cutoff)
		}
	}
	r.entries[digest] = append(keep, now)
	return true
}

func (r *RateLimiter) Reset(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, rateLimitKeyDigest(key))
}

func (r *RateLimiter) purgeExpiredLocked(cutoff time.Time) {
	for key, ts := range r.entries {
		keep := ts[:0]
		for _, t := range ts {
			if t.After(cutoff) {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(r.entries, key)
		} else {
			r.entries[key] = keep
		}
	}
	r.overflow = filterActive(r.overflow, cutoff)
}

func (r *RateLimiter) allowOverflowLocked(now, cutoff time.Time) bool {
	keep := filterActive(r.overflow, cutoff)
	if len(keep) >= r.limit {
		r.overflow = keep
		return false
	}
	r.overflow = append(keep, now)
	return true
}

func filterActive(ts []time.Time, cutoff time.Time) []time.Time {
	keep := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	return keep
}

func (r *RateLimiter) evictOldestLocked(cutoff time.Time) bool {
	var oldestKey string
	var oldest time.Time
	found := false
	for key, ts := range r.entries {
		keep := ts[:0]
		for _, t := range ts {
			if t.After(cutoff) {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(r.entries, key)
			continue
		}
		if len(keep) >= r.limit {
			// Never evict a key that is currently enforcing its limit.
			continue
		}
		last := keep[len(keep)-1]
		if !found || last.Before(oldest) {
			oldestKey = key
			oldest = last
			found = true
		}
	}
	if !found {
		return false
	}
	delete(r.entries, oldestKey)
	return true
}
