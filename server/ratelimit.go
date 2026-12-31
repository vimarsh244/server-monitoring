package main

import "sync"

// reportLimiter caps how many reports one machine may store in a rolling hour.
// The allowance is deliberately generous (at least twice the expected report
// count plus a small burst margin) so normal operation and interval changes
// never hit it, while a compromised or buggy agent token cannot fill the disk.
type reportLimiter struct {
	mu     sync.Mutex
	events map[string][]int64
}

func newReportLimiter() *reportLimiter {
	return &reportLimiter{events: make(map[string][]int64)}
}

const reportWindowSeconds int64 = 3600

// allow records a report at now and returns true if the machine is within its
// hourly allowance. When rejected, retryAfter is the number of seconds until
// the oldest report leaves the window.
func (l *reportLimiter) allow(deviceID string, now int64, intervalSeconds int) (allowed bool, retryAfter int64) {
	if intervalSeconds < 1 {
		intervalSeconds = 1
	}
	// Two times the expected reports per hour, plus a burst margin of 10,
	// with a floor of 120/hour and a ceiling of 1600/hour.
	limit := 2*(int(reportWindowSeconds)/intervalSeconds) + 10
	if limit < 120 {
		limit = 120
	}
	if limit > 1600 {
		limit = 1600
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now - reportWindowSeconds
	events := l.events[deviceID]
	kept := events[:0]
	for _, ts := range events {
		if ts > cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		l.events[deviceID] = kept
		retry := kept[0] + reportWindowSeconds - now
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}
	l.events[deviceID] = append(kept, now)
	return true, 0
}
