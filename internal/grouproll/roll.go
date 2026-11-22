package grouproll

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The roll transaction (script Operator, region-group-roll.py :1349-1860):
// roll, resume, rollback, return, abandon and close-lost. Classify decides
// every resume and return step; the loops here only execute its decisions.
// The return loop is the only caller of ExitStandby (Unpark).

// standbyWait is the script's WAIT: how long a resume or return waits for
// the provider before it stops resumable.
const standbyWait = 900 * time.Second

// hookDeadline is how long the provider holds a return hook before its
// ABANDON default (the 900-second launch hook), in ms.
const hookDeadline = 900 * 1000

// departKinds are the planned-handover journal kinds the roll verbs also
// own (script DEPART_KINDS).
var departKinds = map[string]bool{"replace": true, "remove": true}

// stop is one of the script's Refusal subclasses: a refusal that also
// says how the transaction stopped. The operator sees the refusal's text.
type stop struct {
	kind string // failed-probe, divergence-held, drain-failed, drain-moving, lock-refused, generations-floor
	r    Refusal
}

func (s stop) Error() string { return s.r.Error() }
func (s stop) Unwrap() error { return s.r }

func stopped(kind string, key string, args ...string) error {
	return stop{kind: kind, r: refuse(key, args...).(Refusal)}
}

// isStop reports whether err is the stop of that kind.
func isStop(err error, kind string) bool {
	var s stop
	return errors.As(err, &s) && s.kind == kind
}

// seams are the executor hooks the required mutations use (tests only;
// the zero value is production). Each names the script line its mutant
// changes.
type seams struct {
	noDecrement    bool                                 // enter with decrement=False
	beforeEnter    func(ctx context.Context, e *Engine) // a box call before EnterStandby
	afterExit      func(ctx context.Context, e *Engine) // a provider call after ExitStandby
	beforeAlert    func(ctx context.Context, e *Engine) // a provider call before a resumable stop
	onDiverged     func(ctx context.Context, e *Engine) // a provider call on a return hook
	skipDivergence bool                                 // the divergence flag is not written

	// The planned handovers' mutants (depart.go).
	terminateDecrement  func(ctx context.Context, iid string) (WriteResult, error) // terminate with decrement
	terminateFirst      bool                                                       // terminate before the edge stop
	skipSecondSweep     bool                                                       // no lock sweep after the stop
	unparkUnknownDrain  bool                                                       // unknown drain status passes the return
	restoreDesiredEarly bool                                                       // desired restored before the terminate check
	acceptDrainResult   bool                                                       // a drain whose result is not ok passes
	skipDR4Locks        bool                                                       // a DR-4 roll never sweeps the locks (V13)

	// The probe's mutants (probe.go).
	skipFreshness  bool // ExitStandby on an observation of any age
	anyJournalKind bool // every verb accepts every journal kind
}

// observed are the loop observations classify reads beside the journal
// and the group (script decision_facts **observation).
type observed struct {
	pendingChecked, peersChecked  bool
	readiness                     string
	operationError, describeError bool
}

// Roll is the script's Operator.roll: open a transaction for member iid to
// artifact sha (tx, when not empty, is the operator's chosen id), run
// preflight, record the validated member, and resume. The caller holds
// the group lock. A preflight refusal closes the transaction
// preflight-refused; an interrupt (ctx cancelled) leaves it open, as the
// script's KeyboardInterrupt did, for abandon.
func (e *Engine) Roll(ctx context.Context, iid, sha, tx string) error {
	if tx != "" && (!TX.MatchString(tx) || strings.HasPrefix(tx, "probe-") || strings.HasPrefix(tx, "-")) {
		// The drain and fence-clear verbs refuse a leading "-".
		return refuse("record")
	}
	if !e.s.Held() {
		return refuse("active")
	}
	if active, err := e.s.ActiveID(); err != nil {
		return err
	} else if active != "" {
		return refuse("active")
	}
	if tx != "" {
		// A finished transaction's id is taken: refused before any call.
		if _, err := os.Lstat(e.s.journalPath(tx)); !errors.Is(err, os.ErrNotExist) {
			return refuse("record")
		}
	} else {
		tx = randomHex()
	}
	if e.Caller == nil {
		return refuse("unsupported")
	}
	user, _, err := e.Caller.CallerIdentity(ctx)
	if err != nil {
		return err
	}
	// Journal even preflight sessions; a failed preflight has no group
	// writes, but its session count and evidence must still survive.
	j, err := e.s.Create(Header{Transaction: tx, IID: iid, New: sha, AttendedBy: e.attended, CallerUserID: user})
	if err != nil {
		return err
	}
	e.open(j)
	defer e.close()
	e.say("journal", j.Path())
	snap, s, err := e.preflight(ctx, iid, sha)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if _, jerr := e.event("done", map[string]any{"outcome": "preflight-refused"}); jerr != nil {
			return jerr
		}
		if ferr := e.s.Finish(); ferr != nil {
			return ferr
		}
		return err
	}
	identity := map[string]any{}
	for _, k := range []string{"iid", "boot_id", "account", "region", "group", "config_digest", "box_ref"} {
		v, ok := s[k]
		if !ok {
			return refuse("record")
		}
		identity[k] = v
	}
	edge, _ := s["edge"].(map[string]any)
	process, ok := edge["identity"]
	if !ok {
		return refuse("record")
	}
	members := []any{}
	for _, m := range sortedMembers(snap.View) {
		members = append(members, m)
	}
	if _, err := e.event("validated", map[string]any{"old": s["binary_sha256"], "n": snap.View.Desired,
		"members": members, "identity": identity, "original_process": process,
		"template": snap.View.Template}); err != nil {
		return err
	}
	return e.resume(ctx)
}

// Resume is the script's resume verb: continue transaction tx from its
// journal and the provider's current state.
func (e *Engine) Resume(ctx context.Context, tx string) error {
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	if err := e.generationsOnResume(ctx); err != nil {
		return err
	}
	return e.resume(ctx)
}

// Rollback is the script's rollback verb: restore the member's old
// artifact within transaction tx, while it is in Standby.
func (e *Engine) Rollback(ctx context.Context, iid, tx string) error {
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	return e.rollback(ctx, iid)
}

// Return is the script's return verb: return transaction tx's member to
// service.
func (e *Engine) Return(ctx context.Context, tx string) error {
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	return e.returnMember(ctx)
}

// Abandon is the script's abandon verb: close transaction tx when its
// journal holds no group write and no box action intent.
func (e *Engine) Abandon(ctx context.Context, tx string) error {
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	return e.abandon()
}

// CloseLost is the script's close-lost verb: close transaction tx with
// outcome failed-member-lost when a fresh group read lacks its member and
// EC2 shows the instance terminated or gone.
func (e *Engine) CloseLost(ctx context.Context, tx string) error {
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	return e.closeLost(ctx)
}

// load opens transaction tx's journal for a verb (script main's
// state.load). The caller holds the group lock.
func (e *Engine) load(tx string) error {
	j, err := e.s.Load(tx, false)
	if err != nil {
		return err
	}
	e.open(j)
	return nil
}

func (e *Engine) open(j *Journal) {
	e.j = j
	e.header = cloneRow(j.Rows()[0])
}

func (e *Engine) close() {
	if e.j != nil {
		e.j.Close()
	}
}

func cloneRow(r Row) Row {
	out := make(Row, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

// Journal and header reads.

func (e *Engine) last(kind string, match map[string]any) (Row, bool) {
	if e.j == nil {
		return nil, false
	}
	return e.j.Last(kind, match)
}

func (e *Engine) has(kind string, match map[string]any) bool {
	_, ok := e.last(kind, match)
	return ok
}

func (e *Engine) hStr(k string) string {
	s, _ := e.header[k].(string)
	return s
}

func (e *Engine) hInt(k string) int {
	if n := pyNumber(e.header[k]); n != nil {
		return int(*n)
	}
	return 0
}

// hMembers is the validated member list.
func (e *Engine) hMembers() []string {
	raw, _ := e.header["members"].([]any)
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		s, _ := m.(string)
		out = append(out, s)
	}
	return out
}

func (e *Engine) hIdentity() map[string]any {
	m, _ := e.header["identity"].(map[string]any)
	return m
}

func rowSeq(r Row) int64 {
	if n := pyNumber(r["seq"]); n != nil {
		return *n
	}
	return -1
}

func rowAtMS(r Row) int64 {
	if n := pyNumber(r["at_ms"]); n != nil {
		return *n
	}
	return 0
}

// kind is the journal's transaction kind: "roll" unless the begin row
// names another.
func (e *Engine) kind() string {
	if e.j == nil {
		return "roll"
	}
	h, _ := e.j.Rows()[0]["header"].(map[string]any)
	if k, ok := h["kind"].(string); ok {
		return k
	}
	return "roll"
}

// checkJournalKind: the roll verbs own roll journals and the planned
// handovers' (script check_journal_kind).
func (e *Engine) checkJournalKind() error {
	if e.seams.anyJournalKind {
		return nil
	}
	if e.j == nil {
		return refuse("journal_kind")
	}
	if e.probe {
		// The probe owns only its own kind (the script's Probe.journal_kind).
		if e.kind() != "probe" {
			return refuse("journal_kind")
		}
		return nil
	}
	if k := e.kind(); k != "roll" && !departKinds[k] {
		return refuse("journal_kind")
	}
	return nil
}

// activeHere requires the lock and that this journal is the open
// transaction.
func (e *Engine) activeHere() error {
	if e.j == nil || !e.s.Held() {
		return refuse("record")
	}
	active, err := e.s.ActiveID()
	if err != nil {
		return err
	}
	if active != strings.TrimSuffix(filepath.Base(e.j.Path()), journalSuffix) {
		return refuse("record")
	}
	return nil
}

// restoreHeader is the script's restore_header: the begin row with the
// validated details over it.
func (e *Engine) restoreHeader() error {
	if err := e.checkJournalKind(); err != nil {
		return err
	}
	if err := e.activeHere(); err != nil {
		return err
	}
	e.header = cloneRow(e.j.Rows()[0])
	valid, ok := e.last("validated", nil)
	if !ok {
		return refuse("record")
	}
	for k, v := range valid {
		switch k {
		case "seq", "previous", "hash", "kind", "at_ms":
			continue
		}
		e.header[k] = v
	}
	return nil
}

// action is the box action this transaction runs: rollback once one was
// requested, else apply.
func (e *Engine) action() string {
	if e.has("rollback-requested", nil) {
		return "rollback"
	}
	return "apply"
}

// beforeProcess is the edge process the action must replace.
func (e *Engine) beforeProcess() any {
	if r, ok := e.last("rollback-requested", nil); ok {
		return r["process"]
	}
	return e.header["original_process"]
}

// unchanged is a failed drain, or a DR-4 roll's lock refusal before the
// action (dr4.go): the member returns as it was, with no action run.
func (e *Engine) unchanged() bool { return e.has("drain-failed", nil) || e.has("lock-refused", nil) }

// rule is the floor's rule for this transaction; dr4 until one is read.
func (e *Engine) rule() string {
	if r, ok := e.last("floor", nil); ok {
		if s, ok := r["rule"].(string); ok {
			return s
		}
	}
	return "dr4"
}

func (e *Engine) decide(f Facts) Decision {
	if e.classify != nil {
		return e.classify(f)
	}
	return Classify(f)
}

// sleepWithin sleeps the decision's delay, never past end.
func (e *Engine) sleepWithin(d Decision, end time.Time) {
	left := end.Sub(e.clock())
	delay := d.Delay
	if left < delay {
		delay = left
	}
	if delay < 0 {
		delay = 0
	}
	e.sleep(delay)
}

// Provider calls the roll makes, each journaled by call.

func (e *Engine) setMinimum(ctx context.Context, n int) error {
	_, err := e.call(ctx, "minimum", map[string]any{"value": n}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		w, err := e.g.SetMinimum(ctx, n)
		if err != nil {
			return nil, err
		}
		return writeMap(w), nil
	})
	return err
}

func (e *Engine) unpark(ctx context.Context, iid string, fresh time.Time) (WriteResult, error) {
	var w WriteResult
	_, err := e.call(ctx, "exit", map[string]any{"iid": iid}, fresh, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		w, err = e.g.Unpark(ctx, iid)
		if err != nil {
			return nil, err
		}
		return writeMap(w), nil
	})
	return w, err
}

func (e *Engine) parkMember(ctx context.Context, iid string) (WriteResult, error) {
	if e.seams.noDecrement {
		var w WriteResult
		_, err := e.call(ctx, "enter", map[string]any{"iid": iid, "decrement": false}, time.Time{},
			func(ctx context.Context, _ func(string)) (any, error) { return nil, refuse("unsupported") })
		return w, err
	}
	return e.park(ctx, iid)
}

func (e *Engine) activities(ctx context.Context, iid string) ([]Activity, error) {
	var out []Activity
	_, err := e.call(ctx, "activities", map[string]any{"iid": iid}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		out, err = e.g.Activities(ctx, iid)
		if err != nil {
			return nil, err
		}
		return activityRows(iid, out), nil
	})
	return out, err
}

// activityRows are activities as the journal records them (time in ms).
func activityRows(iid string, as []Activity) []any {
	rows := make([]any, len(as))
	for i, a := range as {
		var status any
		if a.Status != "" {
			status = a.Status
		}
		rows[i] = map[string]any{"id": a.ID, "iid": iid, "kind": a.Kind, "status": status, "time": a.Time}
	}
	return rows
}

func (e *Engine) instance(ctx context.Context, iid string) (InstanceState, error) {
	var out InstanceState
	_, err := e.call(ctx, "ec2_instance", map[string]any{"iid": iid}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		out, err = e.g.Instance(ctx, iid)
		if err != nil {
			return nil, err
		}
		return instanceMap(out), nil
	})
	return out, err
}

func instanceMap(i InstanceState) map[string]any {
	var describe any
	if i.Describe != nil {
		describe = i.Describe
	}
	return map[string]any{"iid": i.IID, "state": i.State, "describe": describe}
}

// The group checks.

// invariant: the validated members, maximum and template are unchanged.
func (e *Engine) invariant(g snapshotView) error {
	if !sameStrings(sortedMembers(g.View), e.hMembers()) || g.View.Maximum != e.hInt("n") ||
		!sameValue(g.View.Template, e.header["template"]) {
		return refuse("members")
	}
	return nil
}

// standby: the member is parked with minimum = desired = N-1, and, when
// deregistered is set, out of every target group.
func (e *Engine) standby(g snapshotView, deregistered bool) error {
	if err := e.invariant(g); err != nil {
		return err
	}
	iid, n := e.hStr("iid"), e.hInt("n")
	if g.View.Members[iid].Phase != Parked || g.View.Minimum != n-1 || g.View.Desired != n-1 {
		return refuse("held")
	}
	if deregistered && !deregisteredFrom(g, iid) {
		return refuse("held")
	}
	return nil
}

func deregisteredFrom(g snapshotView, iid string) bool {
	for _, t := range g.Targets {
		if state, ok := t[iid]; ok && state != "unused" {
			return false
		}
	}
	return true
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// alert is the script's alert: journal the stop, say it, and return the
// refusal. A failed probe also writes the divergence flag, which blocks
// further rolls.
func (e *Engine) alert(key string, failed bool) error {
	intent, hasIntent := e.last("exit-intent", nil)
	kind := "alert"
	var deadline any
	if failed {
		kind = "failed-probe"
		if hasIntent {
			deadline = rowAtMS(intent) + hookDeadline
		}
	}
	if _, err := e.event(kind, map[string]any{"reason": Text(key), "iid": e.hStr("iid"), "hook": e.c.Hook,
		"transaction": e.hStr("transaction"), "deadline": deadline}); err != nil {
		return err
	}
	if failed {
		e.say("FAIL", Text(key))
		if err := e.s.Write(e.s.DivergencePath(), map[string]any{"transaction": e.hStr("transaction"),
			"reason": Text(key)}); err != nil {
			return err
		}
		return stopped("failed-probe", key)
	}
	e.say("ALERT", Text(key))
	if key == "divergence" {
		return stopped("divergence-held", key)
	}
	return refuse(key)
}

// stopDecision is the script's stop_decision: a failed decision is a
// failed probe; a resumable one alerts and returns the operation's own
// error when there was one, else the decision's reason.
func (e *Engine) stopDecision(ctx context.Context, d Decision, opErr error) error {
	if d.Action == "failed" {
		return e.alert(d.Reason, true)
	}
	if opErr != nil {
		if _, err := e.event("alert", map[string]any{"reason": Text(d.Reason)}); err != nil {
			return err
		}
		e.say("ALERT", Text(d.Reason))
		return opErr
	}
	if e.seams.beforeAlert != nil {
		e.seams.beforeAlert(ctx, e)
	}
	return e.alert(d.Reason, false)
}

// decisionFacts is the script's decision_facts: what the journal, the
// divergence flag and the last group read say, for classify. Every field
// is set explicitly; DivergenceRecorded and FloorChecked default to true
// in the script, never to Go's false.
func (e *Engine) decisionFacts(context string, group *snapshotView, timedOut bool, o observed) (Facts, error) {
	iid, n := e.hStr("iid"), e.hInt("n")
	_, exitIntent := e.last("exit-intent", nil)
	exitState := "none"
	if call, ok := e.last("intent", map[string]any{"op": "exit"}); ok {
		exitState = "dispatched"
		resp, hasResp := e.last("response", map[string]any{"op": "exit"})
		errRow, hasErr := e.last("error", map[string]any{"op": "exit"})
		switch {
		case hasResp && sameValue(resp["intent"], call["seq"]):
			exitState = "acknowledged"
		case hasErr && sameValue(errRow["intent"], call["seq"]):
			if pyTruthy(errRow["dispatched"]) {
				exitState = "ambiguous"
			} else {
				exitState = "none"
			}
		}
	}
	hookRow := e.has("return-hook", nil)
	// Group responses are durable before target reads and decisions. Keep
	// the hook evidence even if target reads fail or journaling is cut.
	hookObserved := hookRow
	if !hookObserved && e.j != nil {
		for _, r := range e.j.Rows() {
			if r["kind"] != "response" || r["op"] != "group" {
				continue
			}
			g, _ := r["result"].(map[string]any)
			phases, _ := g["phases"].(map[string]any)
			if g["arn"] == e.c.GroupARN && g["name"] == e.c.Group && phases[iid] == string(ReturnHeld) {
				hookObserved = true
				break
			}
		}
	}
	blocked, err := e.blocked()
	if err != nil {
		return Facts{}, err
	}
	_, floorRead := e.last("floor", nil)
	f := Facts{
		Context:            context,
		Done:               e.has("done", nil),
		ExitIntent:         exitIntent,
		ExitState:          exitState,
		Hook:               hookObserved,
		DivergenceRecorded: hookRow && blocked,
		HoldStarted:        e.has("divergence-hold", nil),
		Prepared:           e.has("prepared", nil),
		MinimumIntent:      e.has("intent", map[string]any{"op": "minimum"}),
		ActionVerified:     e.has("box-action-verified", map[string]any{"action": e.action()}),
		AlreadyRestored:    e.has("rollback-requested", map[string]any{"already_restored": true}),
		FloorChecked:       e.kind() != "roll" || floorRead,
		DrainFailed:        e.unchanged(),
		Observed:           group != nil,
		N:                  n,
		TimedOut:           timedOut,
		PendingChecked:     o.pendingChecked,
		PeersChecked:       o.peersChecked,
		Readiness:          o.readiness,
		OperationError:     o.operationError,
		DescribeError:      o.describeError,
	}
	if group != nil {
		g := group.View
		f.Phase = Absent
		if m, ok := g.Members[iid]; ok {
			f.Phase = m.Phase
		}
		minimum, desired, maximum := g.Minimum, g.Desired, g.Maximum
		f.Minimum, f.Desired, f.Maximum = &minimum, &desired, &maximum
		f.MembersMatch = sameStrings(sortedMembers(g), e.hMembers())
		f.TemplateMatch = sameValue(g.Template, e.header["template"])
		f.Deregistered = deregisteredFrom(*group, iid)
		f.TargetsHealthy = true
		for _, m := range e.hMembers() {
			if !peerOK(*group, m) {
				f.TargetsHealthy = false
				break
			}
		}
	}
	if e.probe {
		e.probeFacts(&f)
	}
	return f, nil
}

// resume is the script's Operator.resume: execute classify's decisions
// until the transaction finishes, returns the member or stops.
func (e *Engine) resume(ctx context.Context) error {
	if err := e.restoreHeader(); err != nil {
		return err
	}
	if departKinds[e.kind()] {
		return e.depart(ctx)
	}
	iid, n := e.hStr("iid"), e.hInt("n")
	end := e.clock().Add(standbyWait)
	var group *snapshotView
	var opErr error
	o := observed{}
	for {
		facts, err := e.decisionFacts("resume", group, !e.clock().Before(end), o)
		if err != nil {
			return err
		}
		d := e.decide(facts)
		switch d.Action {
		case "failed", "resumable":
			return e.stopDecision(ctx, d, opErr)
		case "finish":
			return e.s.Finish()
		case "return":
			return e.returnMember(ctx)
		case "lower-minimum", "enter":
			// V13: under DR-4 only a lock-free member rolls. Swept
			// immediately before the first group write, and again by a
			// resumed process before any write that leads to Standby:
			// an intent row is journaled before dispatch, so it proves
			// nothing about the member's locks.
			if e.dr4Applies() && !e.dr4Clear {
				if err := e.dr4BeforeStandby(ctx, *group); err != nil {
					return err
				}
			}
		}
		err = func() error {
			switch d.Action {
			case "observe-action":
				if err := e.observePendingAction(ctx); err != nil {
					return err
				}
				o.pendingChecked = true
			case "prepare":
				return e.prepare(ctx)
			case "describe":
				g, err := e.snapshot(ctx)
				if err != nil {
					return err
				}
				group = &g
			case "check-peers":
				for _, m := range e.hMembers() {
					on, err := e.online(ctx, m)
					if err != nil {
						return err
					}
					if !on {
						return refuse("offline")
					}
					if !peerOK(*group, m) {
						return refuse("peer")
					}
					if _, err := e.readiness(ctx, m); err != nil {
						return err
					}
				}
				o.peersChecked = true
			case "floor":
				version := ""
				if p, ok := e.last("prepared", nil); ok {
					r, _ := p["result"].(map[string]any)
					version, _ = r["version"].(string)
				}
				if _, err := e.Floor(ctx, "roll", version); err != nil {
					return err
				}
				group = nil
			case "lower-minimum":
				if _, err := e.event("phase", map[string]any{"phase": "lower-minimum"}); err != nil {
					return err
				}
				if err := e.setMinimum(ctx, n-1); err != nil {
					return err
				}
				group = nil
			case "enter":
				if _, err := e.event("phase", map[string]any{"phase": "enter-standby"}); err != nil {
					return err
				}
				if !e.has("enter-activity-baseline", nil) {
					as, err := e.activities(ctx, iid)
					if err != nil {
						return err
					}
					if _, err := e.event("enter-activity-baseline", map[string]any{"activities": activityRows(iid, as)}); err != nil {
						return err
					}
				}
				if e.seams.beforeEnter != nil {
					e.seams.beforeEnter(ctx, e)
				}
				w, err := e.parkMember(ctx, iid)
				if err != nil {
					return err
				}
				if w.Activity != "" {
					if _, err := e.event("enter-activity", map[string]any{"activity": w.Activity}); err != nil {
						return err
					}
				}
				group = nil
				end = e.clock().Add(standbyWait)
			case "mutate":
				if e.rule() == "drain" && e.action() == "apply" && !e.has("drained", nil) {
					if err := e.drain(ctx); err != nil {
						return err
					}
				}
				if err := e.mutation(ctx); err != nil {
					return err
				}
				if _, err := e.event("phase", map[string]any{"phase": "local-verification", "action": e.action()}); err != nil {
					return err
				}
				group = nil
				// Bound the readiness wait, not time spent running apply.
				end = e.clock().Add(standbyWait)
			case "observe-ready":
				if _, err := e.readinessFor(ctx, iid, true); err != nil {
					if !refusalOrUncertain(err) {
						return err
					}
					o.readiness = "dropped"
				} else {
					o.readiness = "ok"
				}
			case "wait":
				e.sleepWithin(d, end)
				group = nil
				o.readiness = ""
			default:
				return fmt.Errorf("grouproll: classify chose %q, which resume does not execute", d.Action)
			}
			return nil
		}()
		switch {
		case err == nil:
		case isStop(err, "drain-failed"), isStop(err, "lock-refused"):
			// Recorded as drain-failed or lock-refused; classify now
			// chooses the return of the unchanged member.
			group = nil
		case refusalOrUncertain(err):
			opErr = err
			o.operationError = true
		default:
			return err
		}
	}
}

// observePendingAction: a cut session may have consumed its permit before
// losing the reply. Status is the first provider call on resume, before
// any group read.
func (e *Engine) observePendingAction(ctx context.Context) error {
	action := e.action()
	var lastIntent Row
	for _, r := range e.j.Rows() {
		args, _ := r["args"].(map[string]any)
		if r["kind"] == "intent" && r["op"] == "session" && args["verb"] == action {
			lastIntent = r
		}
	}
	verified, ok := e.last("box-action-verified", map[string]any{"action": action})
	if lastIntent == nil || (ok && rowSeq(verified) >= rowSeq(lastIntent)) {
		return nil
	}
	iid := e.hStr("iid")
	s, err := e.status(ctx, iid)
	if err != nil {
		return err
	}
	if err := e.identity(s, iid); err != nil {
		return err
	}
	if e.permitIs(s, action, true) {
		return e.verifyAction(s)
	}
	return nil
}

// permitIs: the status's permit is this transaction's, for action, and
// consumed is true (when consumed is set) or false.
func (e *Engine) permitIs(s map[string]any, action string, consumed bool) bool {
	p, _ := s["permit"].(map[string]any)
	return p["transaction"] == e.hStr("transaction") && p["action"] == action && p["consumed"] == consumed
}

// prepare is the script's Operator.prepare: stage and verify the artifact
// on the member, once per transaction.
func (e *Engine) prepare(ctx context.Context) error {
	if e.has("prepared", nil) {
		return nil
	}
	if _, err := e.event("phase", map[string]any{"phase": "prepare"}); err != nil {
		return err
	}
	r, err := e.box(ctx, e.hStr("iid"), "prepare", BoxArgs{SHA256: e.hStr("new")})
	if err != nil {
		return err
	}
	p, ok := r.Value.(map[string]any)
	if !ok {
		return refuse("record")
	}
	if previous, set := p["previous_result"]; set && previous != nil {
		switch previous {
		case "applied":
			return refuse("already_applied")
		case "rolled-back":
			return refuse("already_rolled_back")
		case "rollback-failed":
			return refuse("rollback_failed")
		}
		return refuse("prepare")
	}
	v := pyNumber(p["v"])
	if v == nil || *v != 1 || p["artifact_sha256"] != e.hStr("new") || p["old_binary_sha256"] != e.hStr("old") ||
		p["cache_state"] != "verified" || p["request_written"] != true || p["config_check"] != "valid" {
		return refuse("prepare")
	}
	// R20 is stricter than BelowFloor: this tool has no digest allow-list
	// to authorize a pointer whose version cannot be compared to the floor.
	version, _ := p["version"].(string)
	if !releaseVersion.MatchString(version) {
		return refuse("release_version")
	}
	// The enforced generations floor refuses here, before min_release (a
	// release below both is a generations refusal) and before any group
	// write; the floor step checks the release the signed pointers map
	// the artifact to again.
	if g := e.c.GenerationsFloor; g != nil && belowFloor(version, *g) {
		return e.generationsRefusal([]any{Text("floor_generations_version", "release", version)}, []any{})
	}
	if belowFloor(version, e.c.MinRelease) {
		return refuse("release_floor")
	}
	_, err = e.event("prepared", map[string]any{"result": p})
	return err
}

// verifyAction: the status after the box action shows the action's
// artifact running as a new edge process; anything else alerts.
func (e *Engine) verifyAction(s map[string]any) error {
	iid := e.hStr("iid")
	if err := e.identity(s, iid); err != nil {
		return err
	}
	expected := e.hStr("new")
	if e.action() == "rollback" {
		expected = e.hStr("old")
	}
	edge, _ := s["edge"].(map[string]any)
	if s["binary_sha256"] != expected || !pyTruthy(edge["identity"]) || pyEqual(edge["identity"], e.beforeProcess()) {
		return e.alert("process", false)
	}
	intent, _ := e.last("intent", map[string]any{"op": "session"})
	_, err := e.event("box-action-verified", map[string]any{"action": e.action(), "process": edge["identity"],
		"binary_sha256": s["binary_sha256"], "status_intent": intent["seq"]})
	return err
}

// mutation is the script's Operator.mutation: with the member parked and
// deregistered and every peer ready, grant the permit for this action and
// run it, then verify it from status.
func (e *Engine) mutation(ctx context.Context) error {
	iid, tx, action := e.hStr("iid"), e.hStr("transaction"), e.action()
	g, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	if err := e.standby(g, true); err != nil {
		return err
	}
	for _, m := range e.hMembers() {
		if m == iid {
			continue
		}
		if !peerOK(g, m) {
			return refuse("peer")
		}
		if _, err := e.readiness(ctx, m); err != nil {
			return err
		}
	}
	s, err := e.status(ctx, iid)
	if err != nil {
		return err
	}
	if err := e.identity(s, iid); err != nil {
		return err
	}
	if e.permitIs(s, action, true) {
		return e.verifyAction(s)
	}
	p, _ := s["permit"].(map[string]any)
	if action == "rollback" && p["state"] != "absent" && p["action"] == "apply" {
		if p["transaction"] != tx {
			return refuse("permit")
		}
		if _, err := e.box(ctx, iid, "revoke", BoxArgs{}); err != nil {
			return err
		}
		if s, err = e.revokeReadBack(ctx, iid); err != nil {
			return err
		}
		p, _ = s["permit"].(map[string]any)
	}
	permit, hasPermit := e.last("permit-body", map[string]any{"action": action})
	if p["state"] == "absent" {
		identity := e.hIdentity()
		body := map[string]any{"v": 1, "transaction": tx, "phase": "mutation", "action": action,
			"old_sha256": e.header["old"], "new_sha256": e.header["new"],
			"expires": e.clock().Unix() + 3600, "allow_rollback": action == "apply"}
		for _, k := range []string{"account", "region", "group", "iid", "boot_id", "config_digest"} {
			body[k] = identity[k]
		}
		if permit, err = e.event("permit-body", map[string]any{"action": action, "body": body}); err != nil {
			return err
		}
		hasPermit = true
		r, err := e.box(ctx, iid, "permit", BoxArgs{Permit: body})
		if err != nil {
			return err
		}
		if s, _ = r.Value.(map[string]any); s == nil {
			return refuse("record")
		}
		if err := e.identity(s, iid); err != nil {
			return err
		}
		p, _ = s["permit"].(map[string]any)
	}
	body, _ := permit["body"].(map[string]any)
	if !hasPermit || p["state"] != "present" || p["accepted"] != true || p["consumed"] != false ||
		p["action"] != action || p["transaction"] != tx || !pyEqual(p["expires"], body["expires"]) {
		return refuse("permit")
	}
	g, err = e.snapshot(ctx)
	if err != nil {
		return err
	}
	if err := e.standby(g, true); err != nil {
		return err
	}
	if action == "apply" && e.rule() == "drain" {
		// H5, immediately before the action: locks, fence and incarnation.
		if err := e.preAction(ctx); err != nil {
			return err
		}
	}
	if action == "apply" && e.dr4Applies() {
		// V13, immediately before the action: no lock names the member.
		if err := e.dr4PreAction(ctx); err != nil {
			return err
		}
	}
	if _, err := e.event("phase", map[string]any{"phase": "mutation", "action": action}); err != nil {
		return err
	}
	if _, err := e.box(ctx, iid, action, BoxArgs{}); err != nil {
		if !refusalOrUncertain(err) {
			return err
		}
		// After timeout cleanup, make no other provider call before status.
		s, serr := e.status(ctx, iid)
		if serr != nil {
			return serr
		}
		if verr := e.verifyAction(s); verr != nil {
			return verr
		}
		return err
	}
	s, err = e.status(ctx, iid)
	if err != nil {
		return err
	}
	return e.verifyAction(s)
}

// maintained is readiness's maintenance check for the member returning in
// this transaction (script readiness(maintenance=True)).
func (e *Engine) maintained(s map[string]any) error {
	if e.unchanged() {
		// A failed drain returns the member with no action run: the same
		// binary on the same boot. The process may be a restarted agent,
		// which is why the drain failed; the fence keeps it from starting
		// anything until cancel-drain.
		if s["binary_sha256"] != e.hStr("old") {
			return refuse("process")
		}
		return nil
	}
	action := e.action()
	restored := e.has("rollback-requested", map[string]any{"already_restored": true})
	expected := e.hStr("new")
	if action == "rollback" {
		expected = e.hStr("old")
	}
	edge, _ := s["edge"].(map[string]any)
	if s["binary_sha256"] != expected || (!restored && pyEqual(edge["identity"], e.beforeProcess())) {
		return refuse("process")
	}
	want := action
	if restored {
		want = "apply"
	}
	if !e.permitIs(s, want, true) {
		return refuse("permit")
	}
	return nil
}

// rollback is the script's Operator.rollback: wait for a status read
// (the root status verb refuses while apply holds its lock; a cut session
// is not proof that apply stopped), then record the rollback decision and
// resume.
func (e *Engine) rollback(ctx context.Context, iid string) error {
	if err := e.restoreHeader(); err != nil {
		return err
	}
	if e.kind() != "roll" || iid != e.hStr("iid") || e.has("exit-intent", nil) || e.unchanged() {
		return refuse("rollback_refused")
	}
	end := e.clock().Add(standbyWait)
	checked, failed := false, false
	var s map[string]any
	for {
		d := e.decide(Facts{Context: "rollback", StatusChecked: checked, StatusError: failed,
			TimedOut: !e.clock().Before(end), DivergenceRecorded: true, FloorChecked: true})
		if d.Action == "resumable" {
			return e.stopDecision(ctx, d, nil)
		}
		if d.Action == "inspect-rollback" {
			break
		}
		switch d.Action {
		case "wait":
			e.sleepWithin(d, end)
			failed = false
		case "observe-status":
			var err error
			if s, err = e.status(ctx, iid); err != nil {
				if !refusalOrUncertain(err) {
					return err
				}
				failed = true
			} else {
				checked = true
			}
		default:
			return fmt.Errorf("grouproll: classify chose %q, which rollback does not execute", d.Action)
		}
	}
	if err := e.identity(s, iid); err != nil {
		return err
	}
	g, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	if err := e.standby(g, true); err != nil {
		return err
	}
	if !e.has("rollback-requested", nil) {
		if s["binary_sha256"] != e.hStr("old") && s["binary_sha256"] != e.hStr("new") {
			return refuse("rollback_digest")
		}
		if !e.permitIs(s, "apply", true) {
			return refuse("rollback_refused")
		}
		edge, _ := s["edge"].(map[string]any)
		if _, err := e.event("rollback-requested", map[string]any{"process": edge["identity"],
			"already_restored": s["binary_sha256"] == e.hStr("old"), "binary_sha256": s["binary_sha256"]}); err != nil {
			return err
		}
	}
	return e.resume(ctx)
}

// returnMember is the script's Operator.return_member: execute classify's
// return decisions. It is the only caller of ExitStandby.
func (e *Engine) returnMember(ctx context.Context) error {
	if err := e.restoreHeader(); err != nil {
		return err
	}
	iid, n, tx := e.hStr("iid"), e.hInt("n"), e.hStr("transaction")
	// replace and remove return a member only after a failed drain.
	if departKinds[e.kind()] && !e.unchanged() {
		return refuse("journal_kind")
	}
	if _, err := e.event("phase", map[string]any{"phase": "return"}); err != nil {
		return err
	}
	end := e.clock().Add(standbyWait)
	var group *snapshotView
	var ready *readiness
	var opErr error
	o := observed{}
	for {
		facts, err := e.decisionFacts("return", group, !e.clock().Before(end), o)
		if err != nil {
			return err
		}
		d := e.decide(facts)
		switch d.Action {
		case "failed", "resumable":
			return e.stopDecision(ctx, d, opErr)
		case "diverged":
			if e.seams.onDiverged != nil {
				e.seams.onDiverged(ctx, e)
			}
			intent, hasIntent := e.last("exit-intent", nil)
			if !e.seams.skipDivergence {
				if err := e.s.Write(e.s.DivergencePath(), map[string]any{"transaction": tx,
					"phase": "Pending:Wait"}); err != nil {
					return err
				}
			}
			if !e.has("return-hook", nil) {
				var deadline any
				if hasIntent {
					deadline = rowAtMS(intent) + hookDeadline
				}
				if _, err := e.event("return-hook", map[string]any{"iid": iid, "hook": e.c.Hook,
					"transaction": tx, "deadline": deadline}); err != nil {
					return err
				}
			}
			return e.alert("return_hook", false)
		case "held":
			if _, err := e.event("divergence-held", map[string]any{"iid": iid}); err != nil {
				return err
			}
			return e.alert("divergence", false)
		}
		err = func() error {
			switch d.Action {
			case "describe":
				g, err := e.snapshot(ctx)
				if err != nil {
					return err
				}
				group = &g
			case "observe-ready":
				r, err := e.returnReadiness(ctx, iid, group)
				if err != nil {
					if isStop(err, "drain-moving") || isStop(err, "generations-floor") || !refusalOrUncertain(err) {
						return err
					}
					o.readiness = "dropped"
					return nil
				}
				ready = r
				o.readiness = "ok"
			case "exit":
				if ready == nil {
					return refuse("record")
				}
				// The r2 cut: every ExitStandby of a failed drain's
				// member is preceded by the drain check on the status it
				// acts on. An earlier exit-intent proves nothing: it is
				// written before dispatch, which can be cut or refused.
				if err := e.checkDrainBeforeExit(ready.Status); err != nil {
					return err
				}
				edge, _ := ready.Status["edge"].(map[string]any)
				if _, err := e.event("exit-intent", map[string]any{"transaction": tx, "iid": iid,
					"boot_id": e.hIdentity()["boot_id"], "process": edge["identity"],
					"observed": ms(ready.Observed), "generation": ready.Generation}); err != nil {
					return err
				}
				w, err := e.unpark(ctx, iid, ready.Observed)
				var u Uncertain
				switch {
				case err == nil:
					if w.Activity != "" {
						if _, err := e.event("exit-activity", map[string]any{"activity": w.Activity}); err != nil {
							return err
						}
					}
				case errors.As(err, &u):
				default:
					return err
				}
				if e.seams.afterExit != nil {
					e.seams.afterExit(ctx, e)
				}
				group, o = nil, observed{}
			case "hold":
				if _, err := e.event("divergence-hold", map[string]any{"iid": iid}); err != nil {
					return err
				}
				var u Uncertain
				if _, err := e.parkMember(ctx, iid); err != nil && !errors.As(err, &u) {
					return err
				}
				group, o = nil, observed{}
			case "wait":
				e.sleepWithin(d, end)
				group, o = nil, observed{}
			case "restore-minimum":
				// Roll after a drain: ExitStandby, then lift the fence, then minimum.
				if err := e.liftFence(ctx); err != nil {
					return err
				}
				intent, _ := e.last("exit-intent", nil)
				if _, err := e.event("returned", map[string]any{"process": intent["process"]}); err != nil {
					return err
				}
				if _, err := e.event("phase", map[string]any{"phase": "restore-minimum"}); err != nil {
					return err
				}
				if err := e.setMinimum(ctx, n); err != nil {
					return err
				}
				group, o = nil, observed{}
			case "finish-return":
				// Its refusals stop the loop as any operation's do (the
				// script's finish_return runs inside the loop's try).
				finish := e.finishReturn
				if e.probe {
					finish = func(_ context.Context, r *readiness) error { return e.probeFinish(r) }
				}
				if err := finish(ctx, ready); err != nil {
					// After the done row (a failed drain's drain_failed
					// refusal) the transaction is closed: the refusal is
					// the outcome, not an operation error to alert on.
					if e.has("done", nil) {
						return errFinished{err: err}
					}
					return err
				}
				return errFinished{}
			default:
				return fmt.Errorf("grouproll: classify chose %q, which return does not execute", d.Action)
			}
			return nil
		}()
		var done errFinished
		switch {
		case err == nil:
		case errors.As(err, &done):
			return done.err
		case isStop(err, "drain-moving"), isStop(err, "generations-floor"):
			return err
		case refusalOrUncertain(err):
			opErr = err
			if d.Action == "describe" {
				o.describeError = true
			} else {
				o.operationError = true
			}
		default:
			return err
		}
	}
}

// errFinished ends the return loop after a finished return; err is the
// closed transaction's own refusal (drain_failed), returned as it is.
type errFinished struct{ err error }

func (errFinished) Error() string { return "finished" }

// returnReadiness is the return's observe-ready: the member's readiness
// with the maintenance checks, the process the exit intent named once the
// member left Standby, the expected artifact, and the drain check.
func (e *Engine) returnReadiness(ctx context.Context, iid string, group *snapshotView) (*readiness, error) {
	r, err := e.readinessFor(ctx, iid, !e.has("returned", nil))
	if err != nil {
		return nil, err
	}
	if err := e.generationsAdmitted(r); err != nil {
		return nil, err
	}
	if intent, ok := e.last("exit-intent", nil); ok && (group == nil || group.View.Members[iid].Phase != Parked) {
		edge, _ := r.Status["edge"].(map[string]any)
		if !pyEqual(edge["identity"], intent["process"]) {
			return nil, refuse("admission")
		}
	}
	expected := e.hStr("new")
	if e.action() == "rollback" || e.unchanged() {
		expected = e.hStr("old")
	}
	if r.Status["binary_sha256"] != expected {
		return nil, refuse("process")
	}
	if err := e.refuseWhileMoving(r.Status); err != nil {
		return nil, err
	}
	return &r, nil
}

// refuseWhileMoving: never ExitStandby a failed drain's member unless its
// agent shows that no move step of this drain runs. Unknown or malformed
// drain status proves nothing, so it refuses too; the operator cancels the
// drain, then returns the member.
//
// The readiness check skips a member that has an exit-intent (the
// script's rule, so a member that has left Standby is not held back);
// checkDrainBeforeExit is the check without that exemption.
func (e *Engine) refuseWhileMoving(status map[string]any) error {
	if e.has("exit-intent", nil) {
		return nil
	}
	return e.checkDrainBeforeExit(status)
}

// checkDrainBeforeExit is refuseWhileMoving with no exemption for an
// earlier exit-intent: the gate in front of every ExitStandby (spec r2
// cut; the script skipped it once any exit-intent existed).
func (e *Engine) checkDrainBeforeExit(status map[string]any) error {
	// A DR-4 lock refusal ran no drain, so no move can be running.
	if !e.has("drain-failed", nil) {
		return nil
	}
	d, ok := status["drain"].(map[string]any)
	if !ok {
		d = map[string]any{}
	}
	tx := e.hStr("transaction")
	running := d["transaction"] == tx && d["step"] == "move" && d["result"] == "running"
	if (d["state"] == "known" || e.seams.unparkUnknownDrain) && !running {
		return nil
	}
	if _, err := e.event("return-refused-moving", map[string]any{"drain": d}); err != nil {
		return err
	}
	args := []string{"config", e.ConfigPath, "iid", e.hStr("iid"), "transaction", tx}
	e.say("ALERT", Text("drain_moving", args...))
	return stopped("drain-moving", "drain_moving", args...)
}

// finishReturn is the script's finish_return: lift the fence, revoke a
// remaining permit, record the outcome and close the transaction. A
// failed drain closes drain-failed and refuses with the cancel-drain
// instruction; a DR-4 lock refusal closes lock-refused and refuses with
// what the second sweep found (V13).
func (e *Engine) finishReturn(ctx context.Context, ready *readiness) error {
	if ready == nil {
		return refuse("record")
	}
	iid, tx := e.hStr("iid"), e.hStr("transaction")
	if err := e.liftFence(ctx); err != nil {
		return err
	}
	if p, _ := ready.Status["permit"].(map[string]any); p["state"] != "absent" {
		if p["transaction"] != tx {
			return refuse("permit")
		}
		if _, err := e.event("phase", map[string]any{"phase": "revocation"}); err != nil {
			return err
		}
		if _, err := e.box(ctx, iid, "revoke", BoxArgs{}); err != nil {
			return err
		}
		s, err := e.revokeReadBack(ctx, iid)
		if err != nil {
			return err
		}
		if permitState(s) != "absent" {
			return refuse("permit")
		}
	}
	failedDrain := e.has("drain-failed", nil)
	lockRefused := e.has("lock-refused", nil)
	if e.has("drained", nil) && !failedDrain {
		if err := e.drainSummary(nil); err != nil {
			return err
		}
	}
	outcome := "returned"
	switch {
	case failedDrain:
		outcome = "drain-failed"
	case lockRefused:
		outcome = "lock-refused"
	case e.has("failed-probe", nil):
		outcome = "failed-probe-recovered"
	}
	blocked, err := e.blocked()
	if err != nil {
		return err
	}
	if _, err := e.event("done", map[string]any{"outcome": outcome, "provider_divergence": blocked}); err != nil {
		return err
	}
	if err := e.s.Finish(); err != nil {
		return err
	}
	if failedDrain {
		e.say("ALERT", Text("drain_cancel", "config", e.ConfigPath, "iid", iid, "transaction", tx))
		return refuse("drain_failed")
	}
	if lockRefused {
		e.say("floor", Text("floor_refused"))
		return e.lockRefusal()
	}
	e.say("done", Text("done"))
	return nil
}

// revokeReadBack is the status read that proves a revoke (V21, #1255). A
// read that is Uncertain (a session cut at its bound, a plugin that did
// not run) is asked once more: status writes nothing on the box, the
// first session's error stays journaled (with its terminate, when it was
// cut at its bound with a known session), and the revoke already
// answered. Any other failure, and a second Uncertain, stops the
// verb with the transaction open, as before; resume reads it again.
func (e *Engine) revokeReadBack(ctx context.Context, iid string) (map[string]any, error) {
	s, err := e.status(ctx, iid)
	var u Uncertain
	if err == nil || !errors.As(err, &u) || ctx.Err() != nil {
		return s, err
	}
	return e.status(ctx, iid)
}

// abandon is the script's Operator.abandon. Prepare sessions may stage an
// artifact but change neither the group nor a running binary; any other
// write intent, even an unsent one, blocks closure.
func (e *Engine) abandon() error {
	if err := e.checkJournalKind(); err != nil {
		return err
	}
	if err := e.activeHere(); err != nil {
		return err
	}
	groupWrites := map[string]bool{"minimum": true, "enter": true, "exit": true, "complete": true,
		"desired": true, "terminate": true}
	boxActions := map[string]bool{"permit": true, "revoke": true, "apply": true, "rollback": true,
		"drain": true, "edge-stop": true, "fence-clear": true}
	for _, r := range e.j.Rows() {
		if r["kind"] != "intent" {
			continue
		}
		op, _ := r["op"].(string)
		args, _ := r["args"].(map[string]any)
		verb, _ := args["verb"].(string)
		if groupWrites[op] || (op == "session" && boxActions[verb]) {
			return refuse("abandon_refused")
		}
	}
	if e.has("exit-intent", nil) {
		return refuse("abandon_refused")
	}
	if !e.has("done", nil) {
		if _, err := e.event("abandoned", map[string]any{"attended_by": e.attended}); err != nil {
			return err
		}
		if _, err := e.event("done", map[string]any{"outcome": "abandoned"}); err != nil {
			return err
		}
	}
	if err := e.s.Finish(); err != nil {
		return err
	}
	e.say("abandon", Text("abandoned"))
	return nil
}

// closeLost is the script's Operator.close_lost: the group's own member
// list (never a reconciled one) must lack the member, and EC2 must show it
// terminated or gone. A read error never counts as absence.
func (e *Engine) closeLost(ctx context.Context) error {
	if err := e.checkJournalKind(); err != nil {
		return err
	}
	if err := e.activeHere(); err != nil {
		return err
	}
	if e.has("done", nil) {
		return refuse("record")
	}
	e.header = cloneRow(e.j.Rows()[0])
	iid := e.hStr("iid")
	if !IID.MatchString(iid) {
		return refuse("record")
	}
	g, err := e.describe(ctx)
	if err != nil {
		return err
	}
	if g.Name != e.c.Group || g.ARN != e.c.GroupARN {
		return refuse("scope")
	}
	if _, present := g.Members[iid]; present {
		return refuse("close_lost_refused")
	}
	evidence, err := e.instance(ctx, iid)
	if err != nil {
		return err
	}
	if evidence.IID != iid || (evidence.State != "terminated" && evidence.State != "not-found") {
		return refuse("close_lost_refused")
	}
	// #1192 (V20): the member's edges record is retired by the boxes'
	// termination recovery, never by this verb. Say whether it is still
	// published, so the operator knows that recovery still owes it.
	ref, published, err := e.lostEdgesPublished(ctx)
	if err != nil {
		return err
	}
	closed := map[string]any{"iid": iid, "group": groupMap(g), "describe": instanceMap(evidence), "attended_by": e.attended}
	if ref != "" {
		closed["edges_published"] = published
	}
	if _, err := e.event("lost-member-closed", closed); err != nil {
		return err
	}
	if _, err := e.event("done", map[string]any{"outcome": "failed-member-lost"}); err != nil {
		return err
	}
	if err := e.s.Finish(); err != nil {
		return err
	}
	e.say("close-lost", Text("lost_closed"))
	if published {
		e.say("close-lost", Text("lost_edges_published", "key", "control/edges/"+ref+".json"))
	}
	if _, err := os.Lstat(e.s.DivergencePath()); err == nil {
		e.say("close-lost", Text("divergence_retained", "path", e.s.DivergencePath()))
	}
	return nil
}

// lostEdgesPublished is close-lost's one read of control/edges/ (#1192,
// V20): ref is the member's box reference from the validated row ("" when
// the transaction never validated one, and then nothing is read), and
// published whether its edges record is still listed.
func (e *Engine) lostEdgesPublished(ctx context.Context) (string, bool, error) {
	valid, ok := e.last("validated", nil)
	if !ok {
		return "", false, nil
	}
	identity, _ := valid["identity"].(map[string]any)
	ref, _ := identity["box_ref"].(string)
	if !EdgesKey.MatchString("control/edges/" + ref + ".json") {
		return "", false, nil
	}
	keys, err := e.edgesList(ctx)
	if err != nil {
		return "", false, err
	}
	for _, k := range keys {
		if m := EdgesKey.FindStringSubmatch(k); m != nil && m[1] == ref {
			return ref, true, nil
		}
	}
	return ref, false, nil
}
