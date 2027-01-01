package auth

import (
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

func (r *RateLimiter) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	cutoff := now.Add(-r.window)
	if r.lastCleanup.IsZero() || now.Sub(r.lastCleanup) >= r.window {
		r.purgeExpiredLocked(cutoff)
		r.lastCleanup = now
	}
	ts := r.entries[key]
	keep := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= r.limit {
		r.entries[key] = keep
		return false
	}
	if _, exists := r.entries[key]; !exists && len(r.entries) >= r.maxEntries {
		r.purgeExpiredLocked(cutoff)
		if len(r.entries) >= r.maxEntries {
			r.evictOldestLocked()
		}
	}
	r.entries[key] = append(keep, now)
	return true
}

func (r *RateLimiter) Reset(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, key)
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
}

func (r *RateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	found := false
	for key, ts := range r.entries {
		if len(ts) == 0 {
			delete(r.entries, key)
			return
		}
		last := ts[len(ts)-1]
		if !found || last.Before(oldest) {
			oldestKey = key
			oldest = last
			found = true
		}
	}
	if found {
		delete(r.entries, oldestKey)
	}
}
