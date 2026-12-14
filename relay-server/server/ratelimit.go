package server

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	banBase = 15 * time.Second
	banMax  = 5 * time.Minute
)

type ipEntry struct {
	limiter     *rate.Limiter
	conns       int
	failures    int
	banLevel    int
	bannedUntil time.Time
	lastSeen    time.Time
}

// IPLimiter combines a per-IP token bucket, a failure backoff (the real defence
// against 6-digit room enumeration), and a per-IP concurrent connection cap.
type IPLimiter struct {
	mu       sync.Mutex
	entries  map[string]*ipEntry
	rps      rate.Limit
	burst    int
	maxConns int
	banAfter int
}

func NewIPLimiter(rps float64, burst, maxConns, banAfter int) *IPLimiter {
	return &IPLimiter{
		entries:  make(map[string]*ipEntry),
		rps:      rate.Limit(rps),
		burst:    burst,
		maxConns: maxConns,
		banAfter: banAfter,
	}
}

func (l *IPLimiter) entryLocked(ip string, now time.Time) *ipEntry {
	e, ok := l.entries[ip]
	if !ok {
		e = &ipEntry{limiter: rate.NewLimiter(l.rps, l.burst)}
		l.entries[ip] = e
	}
	e.lastSeen = now
	return e
}

// Allow reports whether the request may proceed and, if not, why.
func (l *IPLimiter) Allow(ip string, now time.Time) (bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entryLocked(ip, now)
	if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
		return false, "banned"
	}
	if !e.limiter.AllowN(now, 1) {
		return false, "rate"
	}
	return true, ""
}

// RecordFailure increments the failure counter and applies exponential
// backoff once the configured threshold is reached.
func (l *IPLimiter) RecordFailure(ip string, now time.Time) (banned bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entryLocked(ip, now)
	e.failures++
	if e.failures < l.banAfter {
		return false
	}
	e.failures = 0
	e.banLevel++
	d := banBase
	for i := 1; i < e.banLevel; i++ {
		d *= 2
		if d >= banMax {
			d = banMax
			break
		}
	}
	e.bannedUntil = now.Add(d)
	return true
}

// ResetFailures is called after a fully successful join.
func (l *IPLimiter) ResetFailures(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[ip]; ok {
		e.failures = 0
		e.banLevel = 0
		e.bannedUntil = time.Time{}
	}
}

// AcquireConn enforces the per-IP concurrent connection cap.
func (l *IPLimiter) AcquireConn(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entryLocked(ip, now)
	if e.conns >= l.maxConns {
		return false
	}
	e.conns++
	return true
}

func (l *IPLimiter) ReleaseConn(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[ip]; ok && e.conns > 0 {
		e.conns--
	}
}

// Cleanup forgets idle entries that no longer carry state worth keeping.
func (l *IPLimiter) Cleanup(now time.Time, maxIdle time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for ip, e := range l.entries {
		idle := now.Sub(e.lastSeen) > maxIdle
		if idle && e.conns == 0 && e.failures == 0 && (e.bannedUntil.IsZero() || now.After(e.bannedUntil)) {
			delete(l.entries, ip)
		}
	}
}

func (l *IPLimiter) ConnCount(ip string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[ip]; ok {
		return e.conns
	}
	return 0
}
