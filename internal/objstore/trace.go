package objstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Trace times one private-storage create, step by step (#1653 Step 0,
// docs/superpowers/specs/2026-12-02-async-private-store-design.md §2). It
// rides the request's context (WithTrace) and records durations and counts
// at the walk's own step boundaries; it wraps neither the provisioner nor
// the store, since callers type-assert both and a wrapper would change
// their answers. It holds names of steps and counts, never a bucket, ARN,
// key id or error text, so its line is safe to log.
//
// Every method is safe on a nil *Trace and does nothing there, so the walk
// calls them unconditionally: a grant with no trace on its context behaves
// exactly as before. Safe for concurrent use.
type Trace struct {
	start time.Time

	mu sync.Mutex
	// label names what the trace is for, set by Arm; "" until then.
	label string
	// span, set by Arm, is called as each step starts and its result when
	// the step ends. The console hangs the request's perf spans on it, so
	// an over-budget warning names the same steps.
	span  func(name string) func()
	steps []traceStep
	open  []int // indexes into steps of the steps started and not ended, innermost last
	fail  string
	done  bool

	scan scanStats
}

type traceStep struct {
	name  string
	d     time.Duration
	n     int // times started
	pages int // list pages its listings made
	gets  int // reads it made (Reads), attempts and retries alike
	puts  int // writes it made (Writes), attempts and retries alike
}

// NewTrace starts a trace at start.
func NewTrace(start time.Time) *Trace { return &Trace{start: start} }

type traceKey struct{}

// WithTrace returns ctx carrying t.
func WithTrace(ctx context.Context, t *Trace) context.Context {
	return context.WithValue(ctx, traceKey{}, t)
}

// TraceFrom is the trace ctx carries, nil when none.
func TraceFrom(ctx context.Context) *Trace {
	t, _ := ctx.Value(traceKey{}).(*Trace)
	return t
}

// Arm names what the trace is for (the console's acct/app/env, never a
// bucket) and sets the func each step's start calls (nil for none). A
// trace nobody armed is not logged.
func (t *Trace) Arm(label string, span func(name string) func()) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.label, t.span = label, span
	t.mu.Unlock()
}

// Label is what Arm named, "" when the trace was never armed.
func (t *Trace) Label() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.label
}

// Step starts timing name and returns the func that ends it. A step of a
// name already seen adds to it. End it once; a second call does nothing.
func (t *Trace) Step(name string) func() {
	if t == nil {
		return func() {}
	}
	t.mu.Lock()
	spanStart := t.span
	t.mu.Unlock()
	var span func()
	if spanStart != nil {
		span = spanStart(name)
	}
	began := time.Now()
	t.mu.Lock()
	i := t.index(name)
	t.steps[i].n++
	t.open = append(t.open, i)
	t.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			took := time.Since(began)
			t.mu.Lock()
			t.steps[i].d += took
			for j := len(t.open) - 1; j >= 0; j-- {
				if t.open[j] == i {
					t.open = append(t.open[:j], t.open[j+1:]...)
					break
				}
			}
			t.mu.Unlock()
			if span != nil {
				span()
			}
		})
	}
}

// index is the slot for name, made on first use. t.mu is held.
func (t *Trace) index(name string) int {
	for i, s := range t.steps {
		if s.name == name {
			return i
		}
	}
	t.steps = append(t.steps, traceStep{name: name})
	return len(t.steps) - 1
}

// Pages adds n list pages to the innermost step still open, and drops
// them when none is.
func (t *Trace) Pages(n int) {
	t.count(n, func(s *traceStep) *int { return &s.pages })
}

// Reads adds n store reads (GETs) to the innermost step still open, as
// Pages adds pages: a caller counts each request it makes, a retry too.
func (t *Trace) Reads(n int) {
	t.count(n, func(s *traceStep) *int { return &s.gets })
}

// Writes adds n store writes (PUTs) to the innermost step still open.
func (t *Trace) Writes(n int) {
	t.count(n, func(s *traceStep) *int { return &s.puts })
}

func (t *Trace) count(n int, field func(*traceStep) *int) {
	if t == nil || n == 0 {
		return
	}
	t.mu.Lock()
	if k := len(t.open); k > 0 {
		*field(&t.steps[t.open[k-1]]) += n
	}
	t.mu.Unlock()
}

// Fail records that the create failed at step with err, by the error's
// class only (ErrorClass), never its text. The first failure stays; a nil
// err records nothing.
func (t *Trace) Fail(step string, err error) {
	if t == nil || err == nil {
		return
	}
	t.mu.Lock()
	if t.fail == "" {
		t.fail = step + ":" + ErrorClass(err)
	}
	t.mu.Unlock()
}

// Done records that the create reached its end.
func (t *Trace) Done() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.done = true
	t.mu.Unlock()
}

// Outcome is "ok" when the create reached its end, the first failure as
// step:class when one was recorded, else "stopped": a refusal answered
// before the end, or a seeded create handed to its own door.
func (t *Trace) Outcome() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.fail != "":
		return t.fail
	case t.done:
		return "ok"
	}
	return "stopped"
}

// Line is the trace as one log line's fields, total first: each step as
// name=duration in the order it first started, a step started more than
// once with its count, one that counted its requests with them (pages,
// gets, puts), and the scan with its own counts.
func (t *Trace) Line(now time.Time) string {
	if t == nil {
		return ""
	}
	out := t.Outcome()
	t.mu.Lock()
	steps := append([]traceStep(nil), t.steps...)
	t.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "total=%s outcome=%s", ms(now.Sub(t.start)), out)
	for _, s := range steps {
		fmt.Fprintf(&b, " %s=%s", s.name, ms(s.d))
		var notes []string
		if s.n > 1 {
			notes = append(notes, fmt.Sprintf("%d calls", s.n))
		}
		if s.pages > 0 {
			notes = append(notes, fmt.Sprintf("pages %d", s.pages))
		}
		if s.gets > 0 {
			notes = append(notes, fmt.Sprintf("gets %d", s.gets))
		}
		if s.puts > 0 {
			notes = append(notes, fmt.Sprintf("puts %d", s.puts))
		}
		if s.name == "scan" {
			notes = append(notes, t.scan.counts().String())
		}
		if len(notes) > 0 {
			b.WriteString("(" + strings.Join(notes, ", ") + ")")
		}
	}
	return b.String()
}

// ScanCounts is what the name scan did (storeNamingBucket), read from a
// trace. Pages are by level: the apps/ listing, the accounts' app
// listings, the apps' store listings. A store that does not report its
// pages (release.CountedDirLister, release.CountedLister) counts a
// listing as one page.
type ScanCounts struct {
	Pages [3]int
	// Gets, Found and Absent are the scan's own record reads.
	Gets, Found, Absent int
	// StrictGets, StrictFound and StrictAbsent are the reads a
	// claim-enabled store's listing validates every listed record with
	// (StrictStoreEnvironments), before the scan's own.
	StrictGets, StrictFound, StrictAbsent int
	// BadKeys is listed keys that are not a store record's: a validation
	// failure on a strict store.
	BadKeys int
	// Accounts, Apps and Stores are A, P and S: the valid accounts and
	// apps listed, and the environment stores their listings named.
	Accounts, Apps, Stores int
	// Result is "none", "match" or "error", "" when no scan ran.
	Result string
}

// String is the counts as the timing line writes them.
func (c ScanCounts) String() string {
	return fmt.Sprintf("pages %d/%d/%d, gets %d/%d/%d, strict gets %d/%d/%d, bad keys %d, accounts %d, apps %d, stores %d, %s",
		c.Pages[0], c.Pages[1], c.Pages[2], c.Gets, c.Found, c.Absent,
		c.StrictGets, c.StrictFound, c.StrictAbsent, c.BadKeys, c.Accounts, c.Apps, c.Stores, c.Result)
}

// Scan is the scan's counts so far.
func (t *Trace) Scan() ScanCounts {
	if t == nil {
		return ScanCounts{}
	}
	return t.scan.counts()
}

// scanStats is ScanCounts as the scan's goroutines write it.
type scanStats struct {
	pages                                 [3]atomic.Int64
	gets, found, absent                   atomic.Int64
	strictGets, strictFound, strictAbsent atomic.Int64
	badKeys                               atomic.Int64
	accounts, apps, stores                atomic.Int64
	result                                atomic.Value // string
}

func (s *scanStats) counts() ScanCounts {
	c := ScanCounts{
		Gets: int(s.gets.Load()), Found: int(s.found.Load()), Absent: int(s.absent.Load()),
		StrictGets: int(s.strictGets.Load()), StrictFound: int(s.strictFound.Load()), StrictAbsent: int(s.strictAbsent.Load()),
		BadKeys:  int(s.badKeys.Load()),
		Accounts: int(s.accounts.Load()), Apps: int(s.apps.Load()), Stores: int(s.stores.Load()),
	}
	for i := range c.Pages {
		c.Pages[i] = int(s.pages[i].Load())
	}
	c.Result, _ = s.result.Load().(string)
	return c
}

// scanStatsFor is the scan's counters on ctx's trace, or a fresh set
// nobody reads when there is no trace.
func scanStatsFor(ctx context.Context) *scanStats {
	if t := TraceFrom(ctx); t != nil {
		return &t.scan
	}
	return &scanStats{}
}

// ErrorClass names what kind of error err is, for a log line that must not
// carry its text (which can hold ARNs, bucket names and request ids).
func ErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrStoreNameTaken):
		return "name-taken"
	case errors.Is(err, ErrStoreInventory):
		return "inventory"
	case errors.Is(err, ErrNotDeclared):
		return "not-declared"
	case errors.Is(err, release.ErrCASConflict):
		return "conflict"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, os.ErrNotExist):
		return "not-found"
	}
	return "error"
}

// ms is d to the millisecond, as the timing line writes it.
func ms(d time.Duration) string { return d.Round(time.Millisecond).String() }
