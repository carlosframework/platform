package schedule

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	DeliveryTimeout  = 30 * time.Minute
	TickEvery        = 15 * time.Second
	MaxAttempts      = 5
	MaxParallelHosts = 4
	dueBatch         = 64
	backoffBase      = time.Minute
	backoffCap       = 15 * time.Minute
)

// ErrTimeout is what a Deliverer returns when the handler ran past the
// delivery timeout. The policy treats it as delivered (spec §6.3): the job
// may have finished, or still be running — a retry would double it.
var ErrTimeout = errors.New("schedule: delivery timed out")

// Deliverer sends one tick and reports the handler's status, or a
// transport-level error (wake failed, connect refused, ErrTimeout).
type Deliverer interface {
	Deliver(ctx context.Context, rt registry.Route, req *http.Request) (int, error)
}

// Runner fires due timers: at-least-once, serialized per host, bounded
// parallelism across hosts (spec §6.3). Every seam is a field so a tick is
// testable with no goroutines, sockets or clocks.
type Runner struct {
	Reg     *registry.Registry
	Deliver Deliverer
	Now     func() time.Time
	Timeout time.Duration
	Token   func(host string) (string, error)
	Event   func(rt registry.Route, level, msg string)
	Report  func(rt registry.Route, st Status)
	Box     string
	Build   string
}

// Start runs Tick every TickEvery until ctx ends.
func (r *Runner) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(TickEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.Tick(ctx)
			}
		}
	}()
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DeliveryTimeout
}

// Tick is one pass: everything due, grouped by host, hosts in parallel up to
// MaxParallelHosts, timers within a host one after another.
func (r *Runner) Tick(ctx context.Context) {
	due, err := r.Reg.DueTimers(r.now().Unix(), dueBatch)
	if err != nil {
		log.Printf("schedule: due query: %v", err)
		return
	}
	if len(due) == 0 {
		return
	}
	byHost := map[string][]registry.Timer{}
	var order []string
	for _, t := range due {
		if _, seen := byHost[t.Host]; !seen {
			order = append(order, t.Host)
		}
		byHost[t.Host] = append(byHost[t.Host], t)
	}
	sem := make(chan struct{}, MaxParallelHosts)
	var wg sync.WaitGroup
	for _, host := range order {
		rt, err := r.Reg.Get(host)
		if err != nil || rt == nil {
			// Converge prunes these; until it does, they are not ours to fire.
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(rt registry.Route, timers []registry.Timer) {
			defer wg.Done()
			defer func() { <-sem }()
			for _, t := range timers {
				r.fire(ctx, rt, t)
			}
			if r.Report != nil {
				if st, err := StatusFor(r.Reg, rt, r.Box, r.now()); err == nil {
					r.Report(rt, st)
				}
			}
		}(*rt, byHost[host])
	}
	wg.Wait()
}

func (r *Runner) fire(ctx context.Context, rt registry.Route, t registry.Timer) {
	sp, err := ParseSpec(t.Spec)
	if err != nil {
		log.Printf("schedule: %s/%s: bad spec %q: %v — dropping the row", rt.Host, t.Name, t.Spec, err)
		r.Reg.DeleteTimer(rt.Host, t.Name)
		return
	}
	start := r.now()
	token, err := r.Token(rt.Host)
	if err != nil {
		r.record(rt, t, sp, start, Outcome{Status: "no instance token: " + err.Error(), Retry: true}, 0)
		return
	}
	dctx, cancel := context.WithTimeout(ctx, r.timeout())
	req := BuildRequest(rt, t, token, r.Build).WithContext(dctx)
	status, derr := r.Deliver.Deliver(dctx, rt, req)
	cancel()
	if errors.Is(derr, context.DeadlineExceeded) {
		derr = ErrTimeout
	}
	r.record(rt, t, sp, start, classify(status, derr, r.timeout()), r.now().Sub(start))
}

// record applies the policy table to one outcome and writes the row, the
// member-facing event, and nothing else.
func (r *Runner) record(rt registry.Route, t registry.Timer, sp Spec, at time.Time, o Outcome, took time.Duration) {
	attempts := 0
	status := o.Status
	natural := sp.Next(at) // zero for a finished once
	next := natural.Unix()
	if natural.IsZero() {
		next = 0
	}
	level := "info"
	if o.Retry {
		attempts = t.Attempts + 1
		if attempts >= MaxAttempts {
			status = fmt.Sprintf("failed after %d attempts: %s", MaxAttempts, o.Status)
			attempts = 0
			level = "warn"
		} else {
			backoff := backoffBase << (attempts - 1)
			if backoff > backoffCap {
				backoff = backoffCap
			}
			retryAt := at.Add(backoff)
			if !natural.IsZero() && retryAt.After(natural) {
				retryAt = natural
			}
			next = retryAt.Unix()
			level = "warn"
		}
	} else if !isSuccess(o.Status) {
		level = "warn"
	}
	if err := r.Reg.MarkTimerFired(rt.Host, t.Name, at.Unix(), status, took.Milliseconds(), attempts, next); err != nil {
		log.Printf("schedule: %s/%s: record fire: %v", rt.Host, t.Name, err)
	}
	if r.Event != nil {
		msg := fmt.Sprintf("schedule %s fired POST %s → %s in %s", t.Name, t.Path, status, took.Truncate(time.Millisecond))
		if attempts > 0 {
			msg += fmt.Sprintf(" (attempt %d of %d; retrying at %s)", attempts, MaxAttempts, time.Unix(next, 0).UTC().Format(time.RFC3339))
		}
		r.Event(rt, level, msg)
	}
}

func isSuccess(status string) bool { return len(status) == 3 && status[0] == '2' }

// Outcome is one line of the policy table (spec §6.3).
type Outcome struct {
	Status string
	Retry  bool
}

func classify(status int, err error, timeout time.Duration) Outcome {
	switch {
	case errors.Is(err, ErrTimeout):
		return Outcome{Status: "timeout after " + timeout.String()}
	case err != nil:
		return Outcome{Status: "503: " + err.Error(), Retry: true}
	case status >= 200 && status < 300:
		return Outcome{Status: strconv.Itoa(status)}
	case status >= 500, status == 408, status == 429:
		return Outcome{Status: strconv.Itoa(status), Retry: true}
	default:
		return Outcome{Status: strconv.Itoa(status) + " (app refused)"}
	}
}

// Classify is the exported policy for the host package's tests.
func Classify(status int, err error) Outcome { return classify(status, err, DeliveryTimeout) }

// BuildRequest is the tick (spec §6.3's header table). Content-Length 0 and
// no body: a tick carries no data, by design.
func BuildRequest(rt registry.Route, t registry.Timer, token, build string) *http.Request {
	req, err := http.NewRequest(http.MethodPost, "http://"+rt.Host+t.Path, http.NoBody)
	if err != nil {
		// Path was validated at declaration; a failure here is a bug, not
		// a runtime condition. Fall back to the root so the app still hears.
		req, _ = http.NewRequest(http.MethodPost, "http://"+rt.Host+"/", http.NoBody)
	}
	req.Host = rt.Host
	req.ContentLength = 0
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Carlos-Schedule", t.Name)
	req.Header.Set("X-Carlos-Schedule-Kind", t.Kind)
	req.Header.Set("X-Carlos-Schedule-At", strconv.FormatInt(t.NextAt, 10))
	req.Header.Set("User-Agent", "carlos-schedule/"+build)
	return req
}

// TokenFromEnvFile is the production Token: CARLOS_ADMIN_TOKEN from
// <dataDir>/<host>.env, the file the activator owns (spec §6.4).
func TokenFromEnvFile(dataDir string) func(host string) (string, error) {
	return func(host string) (string, error) {
		env, err := readEnvFile(filepath.Join(dataDir, host+".env"))
		if err != nil {
			return "", err
		}
		if env["CARLOS_ADMIN_TOKEN"] == "" {
			return "", errors.New("no CARLOS_ADMIN_TOKEN")
		}
		return env["CARLOS_ADMIN_TOKEN"], nil
	}
}
