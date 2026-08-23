package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
	"github.com/carlosframework/platform/internal/version"
)

// Scheduled work, host side (spec §6.2, §6.3, §4.3).
//
// Two halves, one set of dependencies:
//
//   - the CONVERGER turns apps/<acct>/<app>/schedules.json into timer rows in
//     this box's registry. It runs on every serial move (so a `carlos schedule
//     set` lands in seconds, like every other console-mediated write), hourly
//     underneath that (the floor a missed bump falls back to), and once at
//     agent start (a box that booted after the bump must not wait an hour to
//     learn its schedules).
//   - the RUNNER fires the rows that are due, every 15s, and reports what
//     happened back to the bucket so `carlos schedule status` can answer
//     without a box command.
//
// Both are built ONCE, in the agent's startup, and shared: the converger's
// etag memory is what keeps an idle box at one GET per app per pass and makes
// a run signal exactly-once, so a second instance in another loop would
// re-seed that memory and either replay a run or swallow one.
type scheduleDeps struct {
	conv   *schedule.Converger
	runner *schedule.Runner
}

// newScheduleDeps assembles the converger and the runner around this agent's
// registry, deploy store and activator.
//
// svc may be nil (no hibernation armed on this box): delivery then proxies
// straight to the instance's socket, which is exactly right — an instance that
// is not activator-managed is either already running or not this leg's problem.
// sink may be nil (no log store): the runner simply emits no member events.
// Callers must pass a genuinely nil interface for sink, not a nil *applog.Sink
// — see the trap agent.go documents where logSink is threaded.
func newScheduleDeps(reg *registry.Registry, store release.Store, svc *activator.Service, sink activator.EventSink, dd string) *scheduleDeps {
	box, err := os.Hostname()
	if err != nil || box == "" {
		box = "unknown"
	}
	// The reporter is shared by both halves on purpose: a converge that adds a
	// row and a tick that fires it write the SAME status object, so whichever
	// ran last is what a member reads. Its own timeout, not the caller's — a
	// slow bucket must not hold a converge pass or a tick goroutine open.
	report := func(rt registry.Route, st schedule.Status) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := schedule.WriteStatus(ctx, store, release.RouteAccount(rt), rt.App, st); err != nil {
			log.Printf("schedule: report %s: %v", rt.Host, err)
		}
	}
	var event func(rt registry.Route, level, msg string)
	if sink != nil {
		event = func(rt registry.Route, level, msg string) {
			sink.Event(release.RouteAccount(rt), rt.App, rt.Host, level, msg)
		}
	}
	return &scheduleDeps{
		conv: schedule.NewConverger(reg, store, box, report),
		runner: &schedule.Runner{
			Reg:     reg,
			Deliver: activatorDeliverer{svc: svc},
			Token:   schedule.TokenFromEnvFile(dd), // the activator's own <host>.env
			Event:   event,
			Report:  report,
			Box:     box,
			Build:   version.Build,
		},
	}
}

// scheduleLegFor is fastDeps.scheduleLeg for sd — a genuinely nil func when
// scheduled work is not armed, so the tick skips the leg rather than calling a
// closure over a nil converger.
func scheduleLegFor(sd *scheduleDeps) func(ctx context.Context) {
	if sd == nil {
		return nil
	}
	return func(ctx context.Context) {
		if err := sd.conv.Pass(ctx); err != nil {
			log.Printf("agent: schedule converge: %v", err)
		}
	}
}

// activatorDeliverer delivers one tick the way a member request reaches an
// instance from inside this process — through the activator, then the
// instance's unix socket — and never through the public edge (spec §6.3).
// Two properties come from that and only that:
//
//   - a hibernating instance WAKES for its tick, exactly as it would for a
//     visitor, and stays awake for the tick's duration because the activator's
//     in-flight count holds it open. No separate keep-awake to get wrong.
//   - the tick never leaves the box: no DNS, no TLS, no edge auth, nothing an
//     outsider could aim at the same path.
type activatorDeliverer struct{ svc *activator.Service }

func (d activatorDeliverer) Deliver(ctx context.Context, rt registry.Route, req *http.Request) (int, error) {
	if rt.Socket == "" {
		// An addr-backed (or tunnel-backed) route has no socket to dial from
		// here. Converge only ever writes rows for exec-backed instances, so
		// this is a row that outlived its route's shape — an error, not a dial
		// to an empty path (which would be a connect-refused every 15s).
		return 0, errors.New("no socket for route " + rt.Host)
	}
	proxy := edge.UnixProxy(rt.Socket)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServeHTTP reports false for a route it does not manage (not an
		// instance, or not hibernate-flagged); that route is proxied straight,
		// the same call shape the edge itself uses.
		if d.svc == nil || !d.svc.ServeHTTP(w, r, rt, proxy) {
			proxy.ServeHTTP(w, r)
		}
	})
	return deliverVia(ctx, h, rt, req)
}

// deliverVia is the pure core: run the handler against a recorder and turn
// what it wrote into the runner's (status, error) pair.
//
// The mapping is the whole point. The activator answers its own refusals with
// a 503 whose body names the instance ("instance is waking", "instance failed
// to wake", "instance is waking elsewhere"), which is indistinguishable at the
// status line from an app that answered 503 itself. Both retry — but the
// member-facing status must say WHICH, so a wake refusal comes back as an
// error (classified "503: instance is waking…") and an app's own 503 comes
// back as the status 503. Anything else is returned as the app said it.
func deliverVia(ctx context.Context, h http.Handler, rt registry.Route, req *http.Request) (int, error) {
	rec := &statusRecorder{}
	h.ServeHTTP(rec, req)
	// Checked AFTER the handler returns, and before the status: a tick that
	// ran past its deadline gets a 502 written under it by the proxy on the
	// way out, and reporting that 502 would retry a job that may well have
	// completed. The runner maps DeadlineExceeded to ErrTimeout, the one
	// outcome that does not retry.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	line := rec.firstLine()
	if rec.status == http.StatusServiceUnavailable && strings.HasPrefix(line, "instance") {
		return 0, errors.New(line)
	}
	if rec.status == 0 {
		// The handler returned without writing anything and the context is
		// fine — nothing an instance can legitimately do (even a failed dial
		// is a 502). Reporting status 0 would classify as "app refused" and
		// never retry; this says what actually happened and retries.
		return 0, errors.New("no response from " + rt.Host)
	}
	return rec.status, nil
}

// firstLineMax bounds what the recorder keeps of a body. A tick's response
// body is never delivered anywhere — only the first line of a wake refusal is
// ever read — so a chatty app cannot make this leg hold its output in memory.
const firstLineMax = 256

// statusRecorder is the ResponseWriter the activator and the proxy write
// through: it keeps the status and the first line of the body and discards
// everything else. Not httptest.ResponseRecorder — that one buffers the whole
// body, and this runs in the agent on every tick.
type statusRecorder struct {
	header  http.Header
	status  int
	line    []byte
	lineEnd bool // newline seen or cap reached — later writes are discarded
}

func (r *statusRecorder) Header() http.Header {
	if r.header == nil {
		r.header = http.Header{}
	}
	return r.header
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK) // implicit 200, as on a real writer
	if !r.lineEnd {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			r.line = append(r.line, b[:i]...)
			r.lineEnd = true
		} else {
			r.line = append(r.line, b...)
		}
		if len(r.line) >= firstLineMax {
			r.line = r.line[:firstLineMax]
			r.lineEnd = true
		}
	}
	return len(b), nil
}

// firstLine is the body's first line, trimmed — what the wake-refusal test
// above matches on.
func (r *statusRecorder) firstLine() string { return strings.TrimSpace(string(r.line)) }
