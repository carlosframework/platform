package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
//
// The two halves have different preconditions. The converger needs the deploy
// store (schedules live in the bucket). The runner does not: once-timers are
// registered by instances on their own control socket (spec §7.2) straight
// into this box's registry, so a box with an armed activator and no store
// still has rows to fire — conv is nil there, and nothing is reported.
type scheduleDeps struct {
	conv   *schedule.Converger // nil when the box has no deploy store
	runner *schedule.Runner
}

// newScheduleDeps assembles the converger and the runner around this agent's
// registry, deploy store and activator.
//
// store may be nil (no deploy store on this box): no converger is built and
// the runner reports nothing, but it still fires the once rows instances
// register. svc may be nil (no hibernation armed on this box): delivery then
// proxies straight to the instance's socket, which is exactly right — an
// instance that is not activator-managed is either already running or not
// this leg's problem. sink may be nil (no log store): the runner simply emits
// no member events. Callers must pass a genuinely nil interface for sink, not
// a nil *applog.Sink — see the trap agent.go documents where logSink is
// threaded.
func newScheduleDeps(reg *registry.Registry, store release.Store, svc *activator.Service, sink activator.EventSink, dd string) *scheduleDeps {
	box, err := os.Hostname()
	if err != nil || box == "" {
		box = "unknown"
	}
	var event func(rt registry.Route, level, msg string)
	if sink != nil {
		event = func(rt registry.Route, level, msg string) {
			sink.Event(release.RouteAccount(rt), rt.App, rt.Host, level, msg)
		}
	}
	sd := &scheduleDeps{
		runner: &schedule.Runner{
			Reg:     reg,
			Deliver: activatorDeliverer{svc: svc},
			Token:   scheduleToken(dd),
			Event:   event,
			Box:     box,
			Build:   version.Build,
		},
	}
	if store == nil {
		return sd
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
	sd.conv = schedule.NewConverger(reg, store, box, report)
	sd.runner.Report = report
	return sd
}

// scheduleToken is the runner's Token: ensure-then-read on the activator's
// own <dataDir>/<host>.env (spec §6.4).
//
// Ensure, not just read, because the token is otherwise minted only when the
// activator spawns the instance — and the tick is what would spawn it. An
// instance asleep since before this build rolled has no token; a read-only
// Token would record "no instance token" five times and give up, and the
// wake that mints it would never come. EnsureAdminToken is the same call
// Start and Seed make, serialized with them, so a tick and a visitor racing
// on a fresh host mint ONE token.
//
// The error is redacted: it reaches the row's last_status and from there the
// bucket status object and `carlos schedule ls`, and a member must not learn
// the box's filesystem layout from it.
func scheduleToken(dd string) func(host string) (string, error) {
	read := schedule.TokenFromEnvFile(dd)
	return func(host string) (string, error) {
		if err := activator.EnsureAdminToken(filepath.Join(dd, host+".env")); err != nil {
			return "", errors.New(activator.RedactPaths(err.Error()))
		}
		tok, err := read(host)
		if err != nil {
			return "", errors.New(activator.RedactPaths(err.Error()))
		}
		return tok, nil
	}
}

// converge runs one converger pass, or nothing on a box with no deploy
// store. The agent's three call sites go through this so none of them can
// reach into a nil conv.
func (sd *scheduleDeps) converge(ctx context.Context) error {
	if sd == nil || sd.conv == nil {
		return nil
	}
	return sd.conv.Pass(ctx)
}

// scheduleLegFor is fastDeps.scheduleLeg for sd — a genuinely nil func when
// there is nothing to converge (no scheduled work armed, or no deploy store
// to read declarations from), so the tick skips the leg rather than calling
// a closure over a nil converger.
func scheduleLegFor(sd *scheduleDeps) func(ctx context.Context) {
	if sd == nil || sd.conv == nil {
		return nil
	}
	return func(ctx context.Context) {
		if err := sd.converge(ctx); err != nil {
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
	status, err := deliverVia(ctx, h, rt, req)
	if err != nil && ctx.Err() == nil {
		// Redacted for the same reason as the token error: this string is
		// the row's last_status. The context's own error is left alone —
		// the runner matches it with errors.Is to tell a timeout apart.
		err = errors.New(activator.RedactPaths(err.Error()))
	}
	return status, err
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
