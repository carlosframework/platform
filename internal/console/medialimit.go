package console

import (
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// mediaRefusal is a door refusal with its JSON code and, for the fair-use
// ones, the Retry-After seconds.
type mediaRefusal struct {
	Status     int
	Code       string
	Msg        string
	RetryAfter int
}

// mediaLimiter is the per-account submission rate of media conversion
// (spec §7.2): a token bucket of Limits.Burst tokens refilled at
// Limits.PerMinute a minute, the PDF limiter's shape without its in-flight
// count. Only a submission that would insert a row takes a token, so an app
// that polls with POST never meets it.
type mediaLimiter struct {
	mu        sync.Mutex
	perMinute int
	burst     int
	accounts  map[string]*mediaBucket
	nextSweep time.Time
}

type mediaBucket struct {
	tokens float64
	at     time.Time
}

func newMediaLimiter(l media.Limits) *mediaLimiter {
	return &mediaLimiter{perMinute: l.PerMinute, burst: l.Burst, accounts: map[string]*mediaBucket{}}
}

func (l *mediaLimiter) tokens(b *mediaBucket, now time.Time) float64 {
	elapsed := max(0, now.Sub(b.at).Seconds())
	return min(float64(l.burst), b.tokens+elapsed*float64(l.perMinute)/60)
}

// acquire takes one token of account's bucket, or answers 429
// rate_limited with the seconds until the next token.
func (l *mediaLimiter) acquire(account string, now time.Time) *mediaRefusal {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Reclaim full buckets on traffic, without a background worker.
	if !now.Before(l.nextSweep) {
		for key, b := range l.accounts {
			if l.tokens(b, now) >= float64(l.burst) {
				delete(l.accounts, key)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	b := l.accounts[account]
	if b == nil {
		b = &mediaBucket{tokens: float64(l.burst), at: now}
	}
	tokens := l.tokens(b, now)
	if tokens < 1 {
		retry := max(1, int(math.Ceil((1-tokens)*60/float64(l.perMinute))))
		return &mediaRefusal{Status: http.StatusTooManyRequests, Code: "rate_limited", Msg: mediaText("media.rate", l.perMinute), RetryAfter: retry}
	}
	b.tokens = tokens - 1
	if now.After(b.at) {
		b.at = now
	}
	l.accounts[account] = b
	return nil
}
