package console

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type pdfLimits struct {
	PerAccountInflight, PerMinute, Burst, TotalInflight int
}

// PDFLimits configures the console's PDF admission limits.
type PDFLimits = pdfLimits

// ParsePDFLimits parses CARLOS_PDF_LIMITS for the console entry point.
func ParsePDFLimits(v string) (PDFLimits, error) { return parsePDFLimits(v) }

func parsePDFLimits(v string) (pdfLimits, error) {
	if v == "" {
		return pdfLimits{4, 60, 20, 16}, nil
	}
	parts := strings.Split(v, ",")
	var l pdfLimits
	if len(parts) != 4 {
		return l, fmt.Errorf("CARLOS_PDF_LIMITS must contain four positive integers")
	}
	for i, field := range []*int{&l.PerAccountInflight, &l.PerMinute, &l.Burst, &l.TotalInflight} {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n <= 0 {
			return pdfLimits{}, fmt.Errorf("CARLOS_PDF_LIMITS must contain four positive integers")
		}
		*field = n
	}
	return l, nil
}

type pdfRefusal struct {
	Status     int
	RetryAfter int
	Msg        string
}

type pdfAccountLimit struct {
	inflight int
	tokens   float64
	at       time.Time
}

type pdfLimiter struct {
	mu        sync.Mutex
	limits    pdfLimits
	accounts  map[string]*pdfAccountLimit
	total     int
	nextSweep time.Time
}

func newPDFLimiter(l pdfLimits) *pdfLimiter {
	return &pdfLimiter{limits: l, accounts: make(map[string]*pdfAccountLimit)}
}

func (l *pdfLimiter) tokens(a *pdfAccountLimit, now time.Time) float64 {
	elapsed := max(0, now.Sub(a.at).Seconds())
	return min(float64(l.limits.Burst), a.tokens+elapsed*float64(l.limits.PerMinute)/60)
}

func (l *pdfLimiter) acquire(account string, now time.Time) (release func(), refusal *pdfRefusal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Reclaim idle, replenished buckets on traffic, without a background worker.
	if !now.Before(l.nextSweep) {
		for key, a := range l.accounts {
			if a.inflight == 0 && l.tokens(a, now) >= float64(l.limits.Burst) {
				delete(l.accounts, key)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	if l.total >= l.limits.TotalInflight {
		return nil, &pdfRefusal{http.StatusServiceUnavailable, 2, pdfText("pdf.busy_engine")}
	}
	a := l.accounts[account]
	if a == nil {
		a = &pdfAccountLimit{tokens: float64(l.limits.Burst), at: now}
	}
	if a.inflight >= l.limits.PerAccountInflight {
		return nil, &pdfRefusal{http.StatusTooManyRequests, 2, pdfText("pdf.busy_account", l.limits.PerAccountInflight)}
	}
	tokens := l.tokens(a, now)
	if tokens < 1 {
		retry := max(1, int(math.Ceil((1-tokens)*60/float64(l.limits.PerMinute))))
		return nil, &pdfRefusal{http.StatusTooManyRequests, retry, pdfText("pdf.rate", l.limits.PerMinute)}
	}
	a.tokens = tokens - 1
	if now.After(a.at) {
		a.at = now
	}
	a.inflight++
	l.accounts[account] = a
	l.total++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			a.inflight--
			l.total--
		})
	}, nil
}
