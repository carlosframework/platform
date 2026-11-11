package grouproll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Engine is the script's Operator (region-group-roll.py :1147): it runs
// one verb against one group, journaling every provider and box call.
// Task 5 ports call, box, snapshot, identity, readiness, preflight and
// plan; the writing verbs build on these.
type Engine struct {
	c        Config
	g        Group
	b        Box
	s        *State
	j        *Journal
	clock    func() time.Time
	sleep    func(time.Duration)
	out      io.Writer
	attended string

	// Caller answers who the provider calls run as; the engine journals
	// its user id in every begin row. NewEngine takes it from the Group
	// when the Group is one (the AWS adapter is).
	Caller Caller
	// Objects opens the object store holding a bucket (edges files,
	// locks, release pointers). NewEngine takes it from the Group when the
	// Group is one (the AWS adapter is).
	Objects Objects

	header         Row
	lastResponseAt time.Time
	// journalErr is the journal failure that ended this engine's writes:
	// set when a session-opened row fails, after which call sends nothing.
	journalErr  error
	memberEdges map[string]map[string]any

	// ConfigPath is the --config path, named in the cancel-drain
	// instructions an operator is given.
	ConfigPath string

	// afterEvent, when set, runs after every journaled row (tests).
	afterEvent func(kind string, row Row)
	// beforeEvent, when set, runs before every journaled row (tests: the
	// simulation's deaths at journal boundaries).
	beforeEvent func(kind string, data map[string]any)
	// classify, when set, replaces Classify (tests: the simulation's
	// audited decider and its mutants).
	classify func(Facts) Decision
	// seams are the required mutations' executor hooks (tests); the zero
	// value is production.
	seams seams

	// probe is the Standby observation probe's mode (probe.go, the
	// script's Probe subclass): status sessions only, the group read
	// reconciled with the member's own membership row, the probe's
	// identity checks, and only probe journals.
	probe bool

	// dr4Clear: this process's DR-4 sweep before Standby found the member
	// lock free (dr4.go). In memory only, so every resume sweeps again.
	dr4Clear bool
}

// Caller is the provider's "who am I": the user id the provider's own
// access policy names (sts:GetCallerIdentity on AWS).
type Caller interface {
	CallerIdentity(ctx context.Context) (userID, arn string, err error)
}

// Objects opens the read side of an object store bucket.
type Objects interface {
	Bucket(name string) release.Store
}

// NewEngine is the script's Operator(config, adapter, state, ...). out
// receives the phase lines; attendedBy is the person attending, already
// resolved by the caller (the script's --attended-by, SUDO_USER or login
// name).
func NewEngine(c Config, g Group, b Box, s *State, clock func() time.Time, sleep func(time.Duration), out io.Writer, attendedBy string) *Engine {
	e := &Engine{c: c, g: g, b: b, s: s, clock: clock, sleep: sleep, out: out, attended: attendedBy}
	if caller, ok := g.(Caller); ok {
		e.Caller = caller
	}
	if objects, ok := g.(Objects); ok {
		e.Objects = objects
	}
	return e
}

// Bounds the engine applies (plan Global Constraints).
const (
	readinessAge       = 60 * time.Second // 0 <= now - first response <= 60 s
	publicationMargin  = 2 * time.Second  // generation >= edge start + 2 s
	exitFreshness      = 5 * time.Second  // 0 <= age <= 5 s at ExitStandby
	objectCallBound    = 15 * time.Second // the script's invoke(timeout=15)
	objectBodyCap      = 4 << 20          // the script's 4 MiB output cap
	launchHookTimeout  = 900
	launchHookDefault  = "ABANDON"
	launchHookLaunches = "autoscaling:EC2_INSTANCE_LAUNCHING"
)

var (
	templateVersion = regexp.MustCompile(`^[1-9][0-9]*$`)
	boxRefPattern   = regexp.MustCompile(`^g-[a-z0-9-]+$`)
)

// ms is a format 2 journal time: integer milliseconds since the epoch.
func ms(t time.Time) int64 { return t.UnixMilli() }

// say prints one phase line; a closed output is ignored, as the script
// ignores BrokenPipeError.
func (e *Engine) say(phase, detail string) {
	io.WriteString(e.out, Text("line", "phase", phase, "detail", detail)+"\n")
}

// event journals one row stamped at_ms (the script's at), when a journal
// is open.
func (e *Engine) event(kind string, data map[string]any) (Row, error) {
	if e.j == nil {
		return nil, nil
	}
	if kind == "phase" {
		iid, _ := e.header["iid"].(string)
		phase, _ := data["phase"].(string)
		e.say(phase, iid)
	}
	if e.beforeEvent != nil {
		e.beforeEvent(kind, data)
	}
	fields := make(map[string]any, len(data)+1)
	for k, v := range data {
		fields[k] = v
	}
	fields["at_ms"] = ms(e.clock())
	row, err := e.j.Add(kind, fields)
	if err == nil && e.afterEvent != nil {
		e.afterEvent(kind, row)
	}
	return row, err
}

// errorName is the script's type(exc).__name__ for the error row.
func errorName(err error) string {
	var r Refusal
	var u Uncertain
	switch {
	case errors.As(err, &r):
		return "Refusal"
	case errors.As(err, &u):
		return "Uncertain"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "Canceled"
	}
	return "Error"
}

// probeOps is the allow-list of ops a probe may send: its three group
// writes, the reads, and the box session ops (their writes are gated by
// the session verb). Every other op, desired and terminate among them, is
// refused in probe mode.
var probeOps = map[string]bool{
	"minimum": true, "enter": true, "exit": true,
	"session": true, "terminate_session": true,
	"group": true, "targets": true, "hooks": true, "online": true, "instance": true,
	"edges": true, "edges_list": true, "edges_key": true, "activities": true, "ec2_instance": true,
}

// call is the script's Operator.call: an intent row before the request
// and a response or error row after it, with the dispatch evidence. args
// are journaled as given. fresh, when not zero, is the observation the
// request acts on: it must be 0-5 s old when the request is sent, counting
// the intent's fsync. For a box call, onSession journals each session id.
func (e *Engine) call(ctx context.Context, op string, args map[string]any, fresh time.Time,
	request func(ctx context.Context, onSession func(string)) (any, error)) (any, error) {
	// The probe's group writes are minimum, enter and exit only; any other
	// op the probe has not been given (an unknown write included) is
	// refused before its intent, as its box sessions are.
	if e.probe && !probeOps[op] {
		return nil, refuse("probe_read_only")
	}
	// After a journal failure no request is sent: nothing it did could be
	// recorded.
	if e.journalErr != nil {
		return nil, e.journalErr
	}
	// H4: only this transaction's member may enter Standby, with decrement.
	if op == "enter" {
		iid, _ := e.header["iid"].(string)
		if e.header == nil || args["iid"] != iid || args["decrement"] != true {
			return nil, refuse("h4")
		}
	}
	var session any
	if op == "session" {
		n := 1
		if e.j != nil {
			for _, r := range e.j.Rows() {
				if r["op"] == "session" && r["kind"] == "intent" {
					n++
				}
			}
		}
		session = n
	}
	intent, err := e.event("intent", map[string]any{"op": op, "args": args, "session": session})
	if err != nil {
		return nil, err
	}
	var intentSeq any
	if intent != nil {
		intentSeq = intent["seq"]
	}
	lastSession := ""
	// The observer journals each id as its session opens. When that row
	// fails, the journal is unusable (its failures are sticky), so the
	// request is cut at once, every session it opened is cancelled before
	// any other work, and the call returns the journal's failure.
	reqCtx, cut := context.WithCancel(ctx)
	defer cut()
	var observerErr error
	var opened []string
	onSession := func(id string) {
		lastSession = id
		opened = append(opened, id)
		if observerErr != nil {
			return
		}
		if _, err := e.event("session-opened", map[string]any{"session_id": id, "intent": intentSeq}); err != nil {
			observerErr = err
			cut()
		}
	}
	sessionID := func() any {
		if op != "session" || lastSession == "" {
			return nil
		}
		return lastSession
	}
	evidence := map[string]any{}
	dispatched, expired := false, false
	result, err := func() (any, error) {
		if !fresh.IsZero() {
			age := e.clock().Sub(fresh)
			evidence["exit_observation_age"] = age.Milliseconds()
			if (age < 0 || age > exitFreshness) && !e.seams.skipFreshness {
				expired = true
				return nil, refuse("admission")
			}
		}
		dispatched = true
		return request(reqCtx, onSession)
	}()
	if observerErr != nil {
		e.journalErr = observerErr
		e.cancelUnjournaled(ctx, opened)
		return nil, observerErr
	}
	if err != nil {
		details := map[string]any{}
		var u Uncertain
		if errors.As(err, &u) {
			details = u.Details()
		}
		name := errorName(err)
		if expired {
			name = "ObservationExpired"
		}
		row := map[string]any{"intent": intentSeq, "op": op, "error": name, "reason": reasonOf(err),
			"details": details, "dispatched": dispatched, "session_id": sessionID()}
		for k, v := range evidence {
			row[k] = v
		}
		if _, jerr := e.event("error", row); jerr != nil {
			return nil, jerr
		}
		if op == "session" && errors.As(err, &u) && u.Timeout && lastSession != "" {
			id := lastSession
			if _, cerr := e.call(ctx, "terminate_session", map[string]any{"session_id": id}, time.Time{},
				func(ctx context.Context, _ func(string)) (any, error) {
					return map[string]any{}, e.b.CancelSession(ctx, id)
				}); cerr != nil {
				e.say("ALERT", Text("session_cleanup"))
			}
		}
		return nil, err
	}
	received := e.clock()
	row := map[string]any{"intent": intentSeq, "op": op, "result": result, "received_at": ms(received),
		"session_id": sessionID()}
	for k, v := range evidence {
		row[k] = v
	}
	if _, err := e.event("response", row); err != nil {
		return nil, err
	}
	e.lastResponseAt = received
	return result, nil
}

// cancelUnjournaled ends the sessions a request opened after its journal
// failed. No row can record them, so the calls go straight to the box
// adapter, on a context the operator's Ctrl-C does not cut.
func (e *Engine) cancelUnjournaled(ctx context.Context, ids []string) {
	for _, id := range ids {
		c, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err := e.b.CancelSession(c, id)
		done()
		if err != nil {
			e.say("ALERT", Text("session_cleanup"))
		}
	}
}

// reasonOf is the script's str(exc) for the error row.
func reasonOf(err error) string {
	var r Refusal
	var u Uncertain
	switch {
	case errors.As(err, &r):
		return r.Error()
	case errors.As(err, &u):
		return u.Error()
	}
	return err.Error()
}

// box is the script's Operator.box: one framed verb on one member. The
// response row holds the verb's value, as the script journals it.
func (e *Engine) box(ctx context.Context, iid, verb string, a BoxArgs) (BoxResult, error) {
	if e.probe && verb != "status" {
		// The script's Probe.box and Probe.call: refused before the intent.
		return BoxResult{}, refuse("probe_read_only")
	}
	args := map[string]any{"iid": iid, "verb": verb}
	if a.SHA256 != "" {
		args["sha256"] = a.SHA256
	}
	if a.Transaction != "" {
		args["transaction"] = a.Transaction
	}
	if a.Permit != nil {
		args["permit"] = a.Permit
	}
	if a.Peers != nil {
		peers := make([]any, len(a.Peers))
		for i, p := range a.Peers {
			peers[i] = p
		}
		args["peers"] = peers
	}
	var res BoxResult
	_, err := e.call(ctx, "session", args, time.Time{}, func(ctx context.Context, onSession func(string)) (any, error) {
		r, err := e.b.Run(ctx, iid, verb, a, onSession)
		res = r
		return r.Value, err
	})
	return res, err
}

// status is box(iid) with the script's status dict: a status body that
// is not an object is a damaged answer (the script's .get raised).
func (e *Engine) status(ctx context.Context, iid string) (map[string]any, error) {
	r, err := e.box(ctx, iid, "status", BoxArgs{})
	if err != nil {
		return nil, err
	}
	s, ok := r.Value.(map[string]any)
	if !ok {
		return nil, refuse("record")
	}
	return s, nil
}

// snapshotView is the script's snapshot dict: the group, plus each target
// group's health in config order.
type snapshotView struct {
	View    GroupView
	Targets []map[string]string
}

// groupMap is the script's "group" dict as journaled: the raw provider
// states beside their phases.
func groupMap(g GroupView) map[string]any {
	members, phases, healthy := map[string]any{}, map[string]any{}, map[string]any{}
	for iid, m := range g.Members {
		members[iid], phases[iid], healthy[iid] = m.Raw, string(m.Phase), m.Healthy
	}
	tgs := make([]any, len(g.TargetGroups))
	for i, a := range g.TargetGroups {
		tgs[i] = a
	}
	var template any
	if g.Template != nil {
		template = g.Template
	}
	return map[string]any{"name": g.Name, "arn": g.ARN, "deployment": g.Deployment, "region": g.Region,
		"minimum": g.Minimum, "desired": g.Desired, "maximum": g.Maximum,
		"members": members, "phases": phases, "healthy": healthy, "target_groups": tgs, "template": template}
}

func targetsMap(t map[string]string) map[string]any {
	out := make(map[string]any, len(t))
	for k, v := range t {
		out[k] = v
	}
	return out
}

// describe is the script's call("group").
func (e *Engine) describe(ctx context.Context) (GroupView, error) {
	var g GroupView
	_, err := e.call(ctx, "group", map[string]any{}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		g, err = e.g.Describe(ctx)
		if err != nil {
			return nil, err
		}
		return groupMap(g), nil
	})
	return g, err
}

// snapshot is the script's Operator.snapshot: the described group must be
// the configured one, with a numbered launch template version.
func (e *Engine) snapshot(ctx context.Context) (snapshotView, error) {
	g, err := e.describe(ctx)
	if err != nil {
		return snapshotView{}, err
	}
	if e.probe {
		if g, err = e.reconcile(ctx, g); err != nil {
			return snapshotView{}, err
		}
	}
	if g.Name != e.c.Group || g.ARN != e.c.GroupARN || g.Deployment != e.c.Deployment ||
		g.Region != e.c.Region || !sameSet(g.TargetGroups, e.c.TargetGroups) {
		return snapshotView{}, refuse("scope")
	}
	if v, ok := g.Template["Version"].(string); g.Template == nil || !ok || !templateVersion.MatchString(v) {
		return snapshotView{}, refuse("scope")
	}
	snap := snapshotView{View: g}
	targets := make([]any, 0, len(e.c.TargetGroups))
	for _, arn := range e.c.TargetGroups {
		var t map[string]string
		_, err := e.call(ctx, "targets", map[string]any{"arn": arn}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
			var err error
			t, err = e.g.Targets(ctx, arn)
			if err != nil {
				return nil, err
			}
			return targetsMap(t), nil
		})
		if err != nil {
			return snapshotView{}, err
		}
		snap.Targets = append(snap.Targets, t)
		targets = append(targets, targetsMap(t))
	}
	row := groupMap(g)
	row["targets"] = targets
	if _, err := e.event("snapshot", map[string]any{"group": row}); err != nil {
		return snapshotView{}, err
	}
	return snap, nil
}

func sameSet(a, b []string) bool {
	set := func(xs []string) map[string]bool {
		m := map[string]bool{}
		for _, x := range xs {
			m[x] = true
		}
		return m
	}
	sa, sb := set(a), set(b)
	if len(sa) != len(sb) {
		return false
	}
	for x := range sa {
		if !sb[x] {
			return false
		}
	}
	return true
}

// hook is the script's call("hooks").
func (e *Engine) hook(ctx context.Context) (Hook, error) {
	var h Hook
	_, err := e.call(ctx, "hooks", map[string]any{}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		h, err = e.g.Hook(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": h.Name, "timeout": h.Timeout, "default": h.Default, "transition": h.Transition}, nil
	})
	return h, err
}

// hookOK is the immutable launch hook the script requires.
func (e *Engine) hookOK(h Hook) bool {
	return h == Hook{Name: e.c.Hook, Timeout: launchHookTimeout, Default: launchHookDefault, Transition: launchHookLaunches}
}

// online is the script's call("online", iid=...).
func (e *Engine) online(ctx context.Context, iid string) (bool, error) {
	var on bool
	_, err := e.call(ctx, "online", map[string]any{"iid": iid}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		on, err = e.g.Online(ctx, iid)
		return on, err
	})
	return on, err
}

// park is the script's call("enter", iid=..., decrement=True), guarded
// by H4 in call.
func (e *Engine) park(ctx context.Context, iid string) (WriteResult, error) {
	var w WriteResult
	_, err := e.call(ctx, "enter", map[string]any{"iid": iid, "decrement": true}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		w, err = e.g.Park(ctx, iid)
		return writeMap(w), err
	})
	return w, err
}

// writeMap is a provider write's answer as the script journals it.
func writeMap(w WriteResult) map[string]any {
	if w.Activity != "" {
		return map[string]any{"activity": w.Activity}
	}
	if w.Uncertain {
		return map[string]any{"outcome": "uncertain-success", "response": w.Response}
	}
	return map[string]any{}
}

// edges is the script's call("edges", box_ref=...): the member's edges
// file in the config bucket, read through the object store.
func (e *Engine) edges(ctx context.Context, boxRef string) (map[string]any, error) {
	if !boxRefPattern.MatchString(boxRef) {
		// The script refused inside the request, after the intent row; the
		// key is never built from a reference it cannot take.
		return nil, refuse("identity")
	}
	var out map[string]any
	_, err := e.call(ctx, "edges", map[string]any{"box_ref": boxRef}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		if e.Objects == nil {
			return nil, refuse("unsupported")
		}
		body, err := readObject(ctx, e.Objects.Bucket(e.c.Bucket), "control/edges/"+boxRef+".json")
		if err != nil {
			return nil, err
		}
		v, err := decodeObject(body)
		if err != nil {
			return nil, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			// readiness's e.get() raised on a non-object: record.
			return nil, refuse("record")
		}
		out = m
		return m, nil
	})
	return out, err
}

// readObject is the script's get-object through invoke: a 15-second bound,
// every failure Uncertain(api) (a missing object too: the script never
// read a failed GET as absence), and a body over 4 MiB refused.
func readObject(parent context.Context, store release.Store, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, objectCallBound)
	defer cancel()
	body, _, err := store.Get(ctx, key)
	if err != nil {
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		var u Uncertain
		if errors.As(err, &u) {
			return nil, u
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, Uncertain{Key: "api", Timeout: true}
		}
		return nil, Uncertain{Key: "api"}
	}
	if len(body) > objectBodyCap {
		return nil, refuse("api")
	}
	return body, nil
}

// decodeObject is the script's `decode(body) if body.strip() else {}`.
func decodeObject(body []byte) (any, error) {
	if len(bytes.TrimLeft(body, " \t\n\r\v\f")) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeStrict(body)
	if err != nil {
		return nil, refuse("record")
	}
	return v, nil
}

// identity is the script's Operator.identity: the status must name this
// member and the configured account, region and group, a boot, and
// well-formed digests; within a transaction, the member's recorded
// identity too.
func (e *Engine) identity(s map[string]any, iid string) error {
	st, _ := DecodeBoxStatus(s)
	ok := st.V != nil && *st.V == 1 && strEq(st.IID, iid) && strEq(st.Account, e.c.Account) &&
		strEq(st.Region, e.c.Region) && strEq(st.Group, e.c.Group) &&
		st.BootID != nil && *st.BootID != "" &&
		st.ConfigDigest != nil && SHA.MatchString(*st.ConfigDigest) &&
		st.BinarySHA256 != nil && SHA.MatchString(*st.BinarySHA256)
	if !ok {
		return refuse("identity")
	}
	if want, has := e.header["identity"].(map[string]any); has && len(want) > 0 && iid == e.header["iid"] {
		for k, v := range want {
			if !pyEqual(s[k], v) {
				return refuse("identity")
			}
		}
	}
	if e.probe {
		return e.probeIdentity(s, iid)
	}
	return nil
}

func strEq(p *string, want string) bool { return p != nil && *p == want }

// pyEqual is Python's == over decoded JSON values: True == 1 and 1.0 == 1.
func pyEqual(a, b any) bool {
	if ia, ib := pyNumber(a), pyNumber(b); ia != nil || ib != nil {
		return ia != nil && ib != nil && *ia == *ib
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !pyEqual(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !pyEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return sameValue(a, b)
}

// pyNumber is an integer, bool or integral number as Python compares
// it, nil for anything else.
func pyNumber(v any) *int64 {
	switch x := v.(type) {
	case int:
		n := int64(x)
		return &n
	case bool, int64, json.Number:
		return pyInt(v)
	}
	return nil
}

// pyTruthy is Python truthiness of a decoded JSON value.
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	}
	if n := pyNumber(v); n != nil {
		return *n != 0
	}
	return true
}

// instant is the script's instant(): an ISO 8601 time ending in Z, else
// the admission refusal.
func instant(v any) (time.Time, error) {
	s, ok := v.(string)
	if !ok || len(s) == 0 || s[len(s)-1] != 'Z' {
		return time.Time{}, refuse("admission")
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, refuse("admission")
	}
	return t, nil
}

// readiness is one member's admission proof (the script's
// Operator.readiness without the maintenance checks, which the return
// adds): two status reads around its edges file, the same edge process
// and artifact in both, healthy and known, the edges file admitting it as
// a serving box at least two seconds after the edge started, and the
// first status answer at most 60 s old.
type readiness struct {
	Observed   time.Time
	Status     map[string]any
	Generation any
	Edges      map[string]any
}

func (e *Engine) readiness(ctx context.Context, iid string) (readiness, error) {
	return e.readinessFor(ctx, iid, false)
}

// readinessFor is readiness with the script's maintenance checks when
// maintenance is set: the member returning from this transaction runs the
// artifact its action left (the old one after a failed drain), as a new
// process, under this transaction's consumed permit.
func (e *Engine) readinessFor(ctx context.Context, iid string, maintenance bool) (readiness, error) {
	if e.probe {
		// The probe runs no action: never the maintenance checks.
		maintenance = false
	}
	s, err := e.status(ctx, iid)
	if err != nil {
		return readiness{}, err
	}
	// Session startup before the first response is not observation age.
	observed := e.lastResponseAt
	if err := e.identity(s, iid); err != nil {
		return readiness{}, err
	}
	ref, ok := s["box_ref"]
	if !ok {
		return readiness{}, refuse("record")
	}
	refStr, ok := ref.(string)
	if !ok {
		return readiness{}, refuse("record")
	}
	edges, err := e.edges(ctx, refStr)
	if err != nil {
		return readiness{}, err
	}
	after, err := e.status(ctx, iid)
	if err != nil {
		return readiness{}, err
	}
	if err := e.identity(after, iid); err != nil {
		return readiness{}, err
	}
	if ok, err := e.admitted(s, after, edges, observed); err != nil {
		return readiness{}, err
	} else if !ok {
		return readiness{}, refuse("admission")
	}
	if maintenance {
		if err := e.maintained(s); err != nil {
			return readiness{}, err
		}
	}
	if _, err := e.event("readiness", map[string]any{"iid": iid, "observed": ms(observed), "status": s,
		"generation": edges["generation"]}); err != nil {
		return readiness{}, err
	}
	return readiness{Observed: observed, Status: s, Generation: edges["generation"], Edges: edges}, nil
}

// admitted is readiness's admission condition, evaluated in the script's
// order (a malformed time is the admission refusal, as instant() raises).
func (e *Engine) admitted(s, after, edges map[string]any, observed time.Time) (bool, error) {
	se, _ := s["edge"].(map[string]any)
	if !pyTruthy(se["identity"]) || !pyEqual(s["edge"], after["edge"]) ||
		!pyEqual(s["binary_sha256"], after["binary_sha256"]) {
		return false, nil
	}
	for _, x := range []map[string]any{s, after} {
		h, _ := x["health"].(map[string]any)
		edge, _ := x["edge"].(map[string]any)
		code := pyNumber(h["code"])
		if h["state"] != "healthy" || code == nil || *code != 200 || edge["state"] != "known" {
			return false, nil
		}
	}
	v := pyNumber(edges["v"])
	if v == nil || *v != 1 || !pyEqual(edges["box"], s["box_ref"]) || edges["admitted"] != true ||
		edges["box_role"] != "serve" {
		return false, nil
	}
	generation, err := instant(edges["generation"])
	if err != nil {
		return false, err
	}
	started, err := instant(se["started_at"])
	if err != nil {
		return false, err
	}
	if generation.Before(started.Add(publicationMargin)) {
		return false, nil
	}
	age := e.clock().Sub(observed)
	return age >= 0 && age <= readinessAge, nil
}

// blocked is the script's state.blocked.exists(), failing closed: any
// answer but "not there" is a damaged record.
func (e *Engine) blocked() (bool, error) {
	_, err := os.Lstat(e.s.DivergencePath())
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, refuse("record")
}

// observationOK is the approved no-hook observation for this group and
// template.
func (e *Engine) observationOK(obs any, template map[string]any) bool {
	return pyEqual(obs, map[string]any{"v": 1, "group_arn": e.c.GroupARN, "hook": e.c.Hook,
		"template": normalTemplate(template), "documented_no_hook": true})
}

// observationAccepted is preflight's and plan's observation rule (spec
// §7.1, V19): the record names the pinned template exactly, or it carries
// across a re-pin that changed only user data. Carrying needs every other
// field of the record to match, the same template id and name with another
// version number, and the two versions' launch template data, read now and
// journaled, identical once their user data is removed. Nothing is
// written; the acceptance is re-derived on every run.
func (e *Engine) observationAccepted(ctx context.Context, obs any, tpl map[string]any) (bool, error) {
	if e.observationOK(obs, tpl) {
		return true, nil
	}
	rec, ok := obs.(map[string]any)
	if !ok || tpl == nil {
		return false, nil
	}
	old, ok := rec["template"].(map[string]any)
	if !ok || len(old) != 3 || len(tpl) != 3 {
		return false, nil
	}
	for _, k := range []string{"LaunchTemplateId", "LaunchTemplateName"} {
		a, aok := old[k].(string)
		b, bok := tpl[k].(string)
		if !aok || !bok || a == "" || a != b {
			return false, nil
		}
	}
	ov, _ := old["Version"].(string)
	nv, _ := tpl["Version"].(string)
	if !templateVersion.MatchString(ov) || !templateVersion.MatchString(nv) || ov == nv {
		return false, nil
	}
	swapped := make(map[string]any, len(rec))
	for k, v := range rec {
		swapped[k] = v
	}
	swapped["template"] = tpl
	if !e.observationOK(swapped, tpl) {
		return false, nil
	}
	was, err := e.templateData(ctx, old)
	if err != nil {
		return false, err
	}
	now, err := e.templateData(ctx, tpl)
	if err != nil {
		return false, err
	}
	return was != nil && now != nil && pyEqual(was, now), nil
}

// templateData is one journaled read of a template version's data without
// its user data (op template_data, a read like template_release).
func (e *Engine) templateData(ctx context.Context, tpl map[string]any) (map[string]any, error) {
	var data map[string]any
	_, err := e.call(ctx, "template_data", map[string]any{"template": tpl}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			d, err := e.g.TemplateData(ctx, tpl)
			if err != nil {
				return nil, err
			}
			data = d
			return d, nil
		})
	return data, err
}

func normalTemplate(t map[string]any) any {
	if t == nil {
		return nil
	}
	n, err := normalize(t)
	if err != nil {
		return nil
	}
	return n
}

// shapeOK is the script's shape rule: min = desired = max = N >= 2, N
// members, and the member among them.
func shapeOK(g GroupView, iid string) bool {
	n := g.Desired
	_, member := g.Members[iid]
	return n >= 2 && g.Minimum == n && g.Maximum == n && len(g.Members) == n && member
}

// peerOK is the script's peer rule: serving (InService), healthy in the group and
// healthy in every target group.
func peerOK(snap snapshotView, iid string) bool {
	m, ok := snap.View.Members[iid]
	if !ok || m.Phase != Serving || !m.Healthy {
		return false
	}
	for _, t := range snap.Targets {
		if t[iid] != "healthy" {
			return false
		}
	}
	return true
}

func sortedMembers(g GroupView) []string {
	out := make([]string, 0, len(g.Members))
	for iid := range g.Members {
		out = append(out, iid)
	}
	sort.Strings(out)
	return out
}

// preflight is the script's Operator.preflight: everything a writing verb
// needs before its first write. digest "" is the script's None.
func (e *Engine) preflight(ctx context.Context, iid, digest string) (snapshotView, map[string]any, error) {
	if !IID.MatchString(iid) || (digest != "" && !SHA.MatchString(digest)) {
		return snapshotView{}, nil, refuse("config_invalid")
	}
	if blocked, err := e.blocked(); err != nil {
		return snapshotView{}, nil, err
	} else if blocked {
		return snapshotView{}, nil, refuse("blocked")
	}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return snapshotView{}, nil, err
	}
	if !shapeOK(snap.View, iid) {
		return snapshotView{}, nil, refuse("shape")
	}
	h, err := e.hook(ctx)
	if err != nil {
		return snapshotView{}, nil, err
	}
	if !e.hookOK(h) {
		return snapshotView{}, nil, refuse("hook")
	}
	obs, err := e.s.Read(e.s.ObservationPath())
	if err != nil {
		return snapshotView{}, nil, refuse("observation")
	}
	accepted, err := e.observationAccepted(ctx, obs, snap.View.Template)
	if err != nil {
		return snapshotView{}, nil, err
	}
	if !accepted {
		return snapshotView{}, nil, refuse("observation")
	}
	e.memberEdges = map[string]map[string]any{}
	for _, m := range sortedMembers(snap.View) {
		on, err := e.online(ctx, m)
		if err != nil {
			return snapshotView{}, nil, err
		}
		if !on {
			return snapshotView{}, nil, refuse("offline")
		}
		if !peerOK(snap, m) {
			return snapshotView{}, nil, refuse("peer")
		}
		ready, err := e.readiness(ctx, m)
		if err != nil {
			return snapshotView{}, nil, err
		}
		e.memberEdges[m] = ready.Edges
	}
	s, err := e.status(ctx, iid)
	if err != nil {
		return snapshotView{}, nil, err
	}
	if err := e.identity(s, iid); err != nil {
		return snapshotView{}, nil, err
	}
	if permitState(s) != "absent" {
		return snapshotView{}, nil, refuse("permit")
	}
	if digest != "" && s["binary_sha256"] == digest {
		return snapshotView{}, nil, refuse("process")
	}
	return snap, s, nil
}

// permitState is s["permit"].get("state"); "" when absent.
func permitState(s map[string]any) any {
	p, _ := s["permit"].(map[string]any)
	return p["state"]
}
