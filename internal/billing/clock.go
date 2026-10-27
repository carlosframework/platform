package billing

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ProviderTimeMaxAge is how long one provider observation stays usable,
// measured on the local monotonic clock.
const ProviderTimeMaxAge = 60 * time.Second

// ErrNoProviderTime is a ClockRecorder with no observation at most
// ProviderTimeMaxAge old: every billing decision that needs provider time
// refuses, or makes one ClockProbe first.
var ErrNoProviderTime = errors.New("billing: no provider time")

// processStart anchors the default monotonic source: time.Since on it
// reads the process's monotonic clock, which a wall-clock change never
// moves.
var processStart = time.Now()

// ClockRecorder is provider time for one console request (Invariant 9). The
// adapter reports the Date header of every provider response it gets
// through a context carrying the recorder (ObserveDate); Now is the last
// such Date plus the monotonic time elapsed since it arrived.
//
// The console's wall clock never enters: a wrong or corrected console clock,
// or a restart, cannot move provider time. The monotonic reading never
// leaves the process, so a recorder starts empty in every request.
//
// The zero value is ready to use, with the process's monotonic clock.
type ClockRecorder struct {
	// Monotonic reads a monotonic clock as a duration since any fixed
	// point. nil is the process's own; tests inject theirs (the billingtest
	// Fake's Monotonic). It must not take a lock the adapter may hold.
	Monotonic func() time.Duration

	mu   sync.Mutex
	date time.Time     // the last observed Date
	at   time.Duration // the monotonic reading when it arrived
	seen bool
}

func (r *ClockRecorder) mono() time.Duration {
	if r.Monotonic != nil {
		return r.Monotonic()
	}
	return time.Since(processStart)
}

// observe records date as received now. A zero date (a response with no
// Date header) is not an observation and keeps the previous one.
func (r *ClockRecorder) observe(date time.Time) {
	if date.IsZero() {
		return
	}
	at := r.mono()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.date, r.at, r.seen = date, at, true
}

// Now is provider time: the last observed Date plus the monotonic time
// since it arrived, while that is at most ProviderTimeMaxAge. Otherwise
// ErrNoProviderTime.
func (r *ClockRecorder) Now() (time.Time, error) {
	now := r.mono()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.seen {
		return time.Time{}, ErrNoProviderTime
	}
	elapsed := max(now-r.at, 0)
	if elapsed > ProviderTimeMaxAge {
		return time.Time{}, ErrNoProviderTime
	}
	return r.date.Add(elapsed), nil
}

type clockKey struct{}

// WithClock returns ctx carrying r: provider responses to requests made with
// the returned context are observed into r.
func WithClock(ctx context.Context, r *ClockRecorder) context.Context {
	return context.WithValue(ctx, clockKey{}, r)
}

// ClockFrom is the recorder ctx carries, nil when it carries none. A caller
// that needs provider time and finds none installs a recorder before its
// first provider request; one that finds one shares it (a pass round's
// observations serve every decision in the round while they are fresh).
func ClockFrom(ctx context.Context) *ClockRecorder {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(clockKey{}).(*ClockRecorder)
	return r
}

// ObserveDate reports one provider response's Date header to the recorder
// ctx carries. It is a no-op when ctx carries none, and for a zero date (a
// response with no Date header). Adapters call it on every response they
// receive, errors included.
func ObserveDate(ctx context.Context, date time.Time) {
	if ctx == nil {
		return
	}
	if r, ok := ctx.Value(clockKey{}).(*ClockRecorder); ok && r != nil {
		r.observe(date)
	}
}
