package console

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// pdfLimits are the PDF door's admission limits (#1816). In-flight
// requests are counted per app, and AccountInflight caps the sum over an
// account's apps (0: no account cap). The rate is per account.
type pdfLimits struct {
	AppInflight, PerMinute, Burst, TotalInflight, AccountInflight int
}

// PDFLimits configures the console's PDF admission limits.
type PDFLimits = pdfLimits

// ParsePDFLimits parses CARLOS_PDF_LIMITS for the console entry point.
func ParsePDFLimits(v string) (PDFLimits, error) { return parsePDFLimits(v) }

func pdfLimitsDefault() pdfLimits { return pdfLimits{4, 60, 20, 16, 8} }

func errPDFLimits() error { return errors.New(pdfText("pdf.limits_invalid")) }

// parsePDFLimits reads app_inflight,per_minute,burst,total_inflight with
// an optional fifth account_inflight. Four numbers keep the meaning they
// had before #1816: the first then capped the account, so it caps both
// each app and the account.
func parsePDFLimits(v string) (pdfLimits, error) {
	if v == "" {
		return pdfLimitsDefault(), nil
	}
	parts := strings.Split(v, ",")
	if len(parts) != 4 && len(parts) != 5 {
		return pdfLimits{}, errPDFLimits()
	}
	var l pdfLimits
	for i, field := range []*int{&l.AppInflight, &l.PerMinute, &l.Burst, &l.TotalInflight, &l.AccountInflight}[:len(parts)] {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 || (n == 0 && i < 4) {
			return pdfLimits{}, errPDFLimits()
		}
		*field = n
	}
	if len(parts) == 4 {
		l.AccountInflight = l.AppInflight
	}
	return l, nil
}

func (l pdfLimits) valid() bool {
	return l.AppInflight > 0 && l.PerMinute > 0 && l.Burst > 0 && l.TotalInflight > 0 && l.AccountInflight >= 0
}

type pdfRefusal struct {
	Status     int
	RetryAfter int
	Msg        string
	Reason     pdfReason
}

type pdfAccountLimit struct {
	inflight int
	apps     map[string]int // in flight per app; an entry goes at zero
	tokens   float64
	at       time.Time
}

type pdfLimiter struct {
	mu        sync.Mutex
	limits    pdfLimits
	accounts  map[string]*pdfAccountLimit
	total     int
	nextSweep time.Time
	// health is the door health check's shared engine probe (#1870,
	// apipdfhealth.go). It admits nothing and has its own lock; it lives
	// here, with the door's other runtime state, rather than on Server.
	health pdfEngineCheck
}

func newPDFLimiter(l pdfLimits) *pdfLimiter {
	return &pdfLimiter{limits: l, accounts: make(map[string]*pdfAccountLimit)}
}

func (l *pdfLimiter) tokens(a *pdfAccountLimit, now time.Time) float64 {
	elapsed := max(0, now.Sub(a.at).Seconds())
	return min(float64(l.limits.Burst), a.tokens+elapsed*float64(l.limits.PerMinute)/60)
}

// inflight is the number of requests open to the engine right now.
func (l *pdfLimiter) inflight() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total
}

// acquire admits one request from app in account, or says why not, in
// this order: the deployment total, the app, the account, the rate. A
// refusal spends neither a slot nor a rate token.
func (l *pdfLimiter) acquire(account, app string, now time.Time) (release func(), refusal *pdfRefusal) {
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
		return nil, &pdfRefusal{http.StatusServiceUnavailable, 2, pdfText("pdf.busy_engine"), pdfReasonTotalInflight}
	}
	a := l.accounts[account]
	if a == nil {
		a = &pdfAccountLimit{apps: make(map[string]int), tokens: float64(l.limits.Burst), at: now}
	}
	if a.apps[app] >= l.limits.AppInflight {
		return nil, &pdfRefusal{http.StatusTooManyRequests, 2, pdfText("pdf.busy_app", l.limits.AppInflight), pdfReasonAppInflight}
	}
	if l.limits.AccountInflight > 0 && a.inflight >= l.limits.AccountInflight {
		return nil, &pdfRefusal{http.StatusTooManyRequests, 2, pdfText("pdf.busy_account", l.limits.AccountInflight), pdfReasonAccountInflight}
	}
	tokens := l.tokens(a, now)
	if tokens < 1 {
		retry := max(1, int(math.Ceil((1-tokens)*60/float64(l.limits.PerMinute))))
		return nil, &pdfRefusal{http.StatusTooManyRequests, retry, pdfText("pdf.rate", l.limits.PerMinute), pdfReasonRate}
	}
	a.tokens = tokens - 1
	if now.After(a.at) {
		a.at = now
	}
	a.inflight++
	a.apps[app]++
	l.accounts[account] = a
	l.total++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			a.inflight--
			if a.apps[app]--; a.apps[app] <= 0 {
				delete(a.apps, app)
			}
			l.total--
		})
	}, nil
}
