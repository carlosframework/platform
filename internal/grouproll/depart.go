package grouproll

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The planned handovers (region HA spec §25.4-§25.6 and the binding
// rulings of §25.15; script :2271-2681 on held-floor-sha-map): replace
// and remove, the drain a roll runs when the floor holds, the H5 check
// immediately before the action, the edge stop, the terminate and its
// recovery, the watch, and cancel-drain. Every post-intent terminate pass
// is TerminateDecision's; the return after a failed drain is the roll's
// return executor (Classify), the only caller of ExitStandby.

// DrainTries is the script's DRAIN_TRIES: drain sessions per transaction.
// A rerun joins the move step the agent reports for the transaction.
const DrainTries = 3

// summaryWait is the watch's and the depart loop's poll bound (the
// script's min(5, end - now)).
const summaryWait = 5 * time.Second

var incarnationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Depart is the script's start_depart: open a replace or remove
// transaction for member iid (tx, when not empty, is the operator's chosen
// id), run preflight (and, for remove, check_remove), record the validated
// member, and run the departure. The caller holds the group lock. A
// preflight refusal closes the transaction preflight-refused; an interrupt
// leaves it open for abandon, as Roll does.
func (e *Engine) Depart(ctx context.Context, iid, kind, tx string) error {
	if !departKinds[kind] {
		return refuse("unsupported")
	}
	if tx != "" && (!TX.MatchString(tx) || strings.HasPrefix(tx, "probe-") || strings.HasPrefix(tx, "-")) {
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
	j, err := e.s.Create(Header{Kind: kind, Transaction: tx, IID: iid, AttendedBy: e.attended, CallerUserID: user})
	if err != nil {
		return err
	}
	e.open(j)
	defer e.close()
	e.say("journal", j.Path())
	snap, s, err := e.preflight(ctx, iid, "")
	if err == nil && kind == "remove" {
		err = e.checkRemove(snap.View, iid)
	}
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
	if _, err := e.event("validated", map[string]any{"old": s["binary_sha256"], "new": s["binary_sha256"],
		"n": snap.View.Desired, "members": members, "identity": identity, "original_process": process,
		"template": snap.View.Template}); err != nil {
		return err
	}
	return e.depart(ctx)
}

// checkRemove is the script's check_remove: at least two members remain,
// the member's served pools are known, and every one of them is served by
// a survivor whose own served pools are known.
func (e *Engine) checkRemove(g GroupView, iid string) error {
	if g.Desired-1 < 2 {
		return refuse("remove_minimum")
	}
	pools, ok := stringList(e.memberEdges[iid]["served_pools"])
	if !ok {
		return refuse("remove_pools_unknown")
	}
	served := map[string]bool{}
	for member, edges := range e.memberEdges {
		// Unknown served_pools prove nothing, so they serve nothing here.
		if theirs, ok := stringList(edges["served_pools"]); member != iid && ok {
			for _, p := range theirs {
				served[p] = true
			}
		}
	}
	for _, p := range pools {
		if !served[p] {
			return refuse("remove_pools", "pool", p)
		}
	}
	return nil
}

// stringList is v as a list of strings, when it is one.
func stringList(v any) ([]string, bool) {
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(raw))
	for i, x := range raw {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

// depart is the script's Operator.depart: the shared shape (lower
// minimum, park, verify Standby), then the drain and the H5 check, the
// stop and the terminate, then the watch. Each step is decided from the
// journal and a fresh group read, so resume continues where a cut left
// off.
func (e *Engine) depart(ctx context.Context) error {
	if err := e.restoreHeader(); err != nil {
		return err
	}
	iid, kind, n := e.hStr("iid"), e.kind(), e.hInt("n")
	if e.has("done", nil) {
		return e.s.Finish()
	}
	if e.unchanged() {
		return e.returnMember(ctx)
	}
	if !e.has("floor", nil) {
		rule, err := e.Floor(ctx, kind, "")
		if err != nil {
			return err
		}
		if rule != "drain" {
			if _, err := e.event("done", map[string]any{"outcome": "floor-refused"}); err != nil {
				return err
			}
			if err := e.s.Finish(); err != nil {
				return err
			}
			return refuse("floor_refused")
		}
	}
	if e.rule() != "drain" {
		return refuse("record")
	}
	// The H5 check passed before the first edge-stop was sent. A stopped
	// agent cannot answer it again, so after a cut re-prove the stop and
	// read the locks again instead (stopAndTerminate).
	end := e.clock().Add(standbyWait)
	peersChecked := false
	for !e.has("intent", map[string]any{"op": "terminate"}) {
		if !e.clock().Before(end) {
			return e.alert("timeout", false)
		}
		g, err := e.snapshot(ctx)
		if err != nil {
			return err
		}
		if err := e.invariant(g); err != nil {
			return err
		}
		m, listed := g.View.Members[iid]
		if listed && m.Phase == Serving {
			if e.has("drained", nil) {
				return refuse("held")
			}
			if !peersChecked {
				for _, member := range e.hMembers() {
					on, err := e.online(ctx, member)
					if err != nil {
						return err
					}
					if !on {
						return refuse("offline")
					}
					if !peerOK(g, member) {
						return refuse("peer")
					}
					if _, err := e.readiness(ctx, member); err != nil {
						return err
					}
				}
				peersChecked = true
			}
			switch {
			case g.View.Minimum == n && g.View.Desired == n:
				if _, err := e.event("phase", map[string]any{"phase": "lower-minimum"}); err != nil {
					return err
				}
				if err := e.setMinimum(ctx, n-1); err != nil {
					return err
				}
			case g.View.Minimum == n-1 && g.View.Desired == n:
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
				w, err := e.parkMember(ctx, iid)
				if err != nil {
					return err
				}
				if w.Activity != "" {
					if _, err := e.event("enter-activity", map[string]any{"activity": w.Activity}); err != nil {
						return err
					}
				}
				end = e.clock().Add(standbyWait)
			default:
				return e.alert("members", false)
			}
			continue
		}
		if !listed || (m.Phase != Parked && m.Phase != Parking) {
			return e.alert("members", false)
		}
		// EnterStandby is asynchronous: while entry is pending check the
		// capacity only, then wait for the settled Standby state.
		if g.View.Minimum != n-1 || g.View.Desired != n-1 {
			return refuse("held")
		}
		if m.Phase != Parked || !deregisteredFrom(g, iid) {
			e.sleepFor(summaryWait, end)
			continue
		}
		if err := e.standby(g, true); err != nil {
			return err
		}
		for _, member := range e.hMembers() {
			if member != iid && !peerOK(g, member) {
				return refuse("peer")
			}
		}
		if !e.stopSent() {
			err := func() error {
				if !e.has("drained", nil) {
					if err := e.drain(ctx); err != nil {
						return err
					}
				}
				return e.preAction(ctx)
			}()
			if isStop(err, "drain-failed") {
				return e.returnMember(ctx)
			}
			if err != nil {
				return err
			}
		}
		if err := e.stopAndTerminate(ctx); err != nil {
			return err
		}
	}
	return e.departWatch(ctx)
}

// sleepFor sleeps d, never past end.
func (e *Engine) sleepFor(d time.Duration, end time.Time) {
	e.sleepWithin(Decision{Action: "wait", Delay: d}, end)
}

// drainFailed is the script's drain_failed: journal the failure, say each
// reason, and stop drain-failed (the return follows).
func (e *Engine) drainFailed(reasons []string, report any) error {
	rs := make([]any, len(reasons))
	for i, r := range reasons {
		rs[i] = r
	}
	if _, err := e.event("drain-failed", map[string]any{"reasons": rs, "report": report}); err != nil {
		return err
	}
	for _, r := range reasons {
		e.say("ALERT", Text("drain_reason", "reason", r))
	}
	return stopped("drain-failed", "drain_failed")
}

// drainPeers is the drain's acknowledgement population (§25.4 step 1, held
// floor capability ruling, 2026-11-10: one population, read once, by the
// party that decides): the boxes this transaction's floor row counted from
// its listing of control/edges/, the member itself excluded. The member
// asks every one of them, plus any its own fold adds; its fold never
// removes one. A transaction with no drain floor row is a damaged record.
func (e *Engine) drainPeers() ([]string, error) {
	row, ok := e.last("floor", nil)
	if !ok || row["rule"] != "drain" {
		return nil, refuse("record")
	}
	// A row without this build's marker is an older tool's (Astra r3
	// F3.1): its live list skipped quiet boxes. It is never the population;
	// the transaction is closed, not resumed into a drain.
	if row["population"] != floorPopulation {
		return nil, refuse("floor_legacy")
	}
	// live must be a present array of valid, distinct references (F3.2):
	// missing evidence never means "no peers".
	live, ok := row["live"].([]any)
	if !ok {
		return nil, refuse("floor_population")
	}
	self, _ := e.hIdentity()["box_ref"].(string)
	peers := []string{}
	seen := map[string]bool{}
	for _, v := range live {
		s, ok := v.(string)
		if !ok || !boxRef.MatchString(s) || seen[s] {
			return nil, refuse("floor_population")
		}
		seen[s] = true
		if s != self {
			peers = append(peers, s)
		}
	}
	if len(peers) > MaxDrainPeers {
		return nil, refuse("drain_peers_many", "count", strconv.Itoa(len(peers)), "max", strconv.Itoa(MaxDrainPeers))
	}
	return peers, nil
}

// drain is the script's Operator.drain: up to DrainTries drain sessions
// (an uncertain one is run again and joins the move), then the report
// must be this transaction's finished move, fenced, from a known agent
// incarnation. Anything else is a failed drain.
func (e *Engine) drain(ctx context.Context) error {
	iid, tx := e.hStr("iid"), e.hStr("transaction")
	if _, err := e.event("phase", map[string]any{"phase": "drain"}); err != nil {
		return err
	}
	peers, err := e.drainPeers()
	if err != nil {
		return err
	}
	var r BoxResult
	for attempt := 1; ; attempt++ {
		var err error
		r, err = e.box(ctx, iid, "drain", BoxArgs{Transaction: tx, Peers: peers})
		if err == nil {
			break
		}
		var u Uncertain
		switch {
		case errors.As(err, &u):
			if _, jerr := e.event("drain-uncertain", map[string]any{"attempt": attempt, "reason": u.Error()}); jerr != nil {
				return jerr
			}
			if attempt == DrainTries {
				return e.drainFailed([]string{u.Error()}, nil)
			}
		case isRefusal(err):
			return e.drainFailed([]string{reasonOf(err)}, nil)
		default:
			return err
		}
	}
	value, _ := r.Value.(map[string]any)
	report, ok := value["report"].(map[string]any)
	if !ok {
		return e.drainFailed([]string{Text("drain_report")}, nil)
	}
	exit := pyNumber(value["exit"])
	incarnation, _ := report["incarnation"].(string)
	finished := exit != nil && *exit == 0 && report["result"] == "ok"
	if !finished && e.seams.acceptDrainResult {
		finished = true
	}
	if !finished || report["transaction"] != tx || report["step"] != "move" ||
		report["fence"] != tx || !incarnationPattern.MatchString(incarnation) {
		reasons, ok := stringList(report["reasons"])
		if report["transaction"] != tx || !ok || len(reasons) == 0 {
			reasons = []string{Text("drain_report")}
		}
		if len(reasons) > 32 {
			reasons = reasons[:32]
		}
		return e.drainFailed(reasons, report)
	}
	_, err = e.event("drained", map[string]any{"incarnation": incarnation, "report": report})
	return err
}

// dataKeyPrefix is the script's AWS.data_prefix: the configured data bucket
// and the prefix its host directories sit under ("" or "<prefix>/").
func dataKeyPrefix(bucket, prefix string) (string, error) {
	if !Bucket.MatchString(bucket) {
		return "", refuse("data_bucket")
	}
	if prefix == "" {
		return "", nil
	}
	return prefix + "/", nil
}

// objectError is a store listing's failure as the script's invoke raised
// it: an interrupt stays one, an Uncertain stays itself, anything else is
// Uncertain(api). A failed read is never absence.
func objectError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var u Uncertain
	if errors.As(err, &u) {
		return u
	}
	return Uncertain{Key: "api"}
}

// lockHosts is the script's call("lock_hosts"): the host directories
// under the data prefix, from a delimiter listing of the data bucket.
func (e *Engine) lockHosts(ctx context.Context, bucket, prefix string) ([]string, error) {
	var hosts []string
	_, err := e.call(ctx, "lock_hosts", map[string]any{"bucket": bucket, "prefix": prefix}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			p, err := dataKeyPrefix(bucket, prefix)
			if err != nil {
				return nil, err
			}
			if e.Objects == nil {
				return nil, refuse("unsupported")
			}
			dirs, err := e.Objects.Bucket(bucket).ListDirs(ctx, p)
			if err != nil {
				return nil, objectError(ctx, err)
			}
			out := []any{}
			for _, d := range dirs {
				if !strings.HasPrefix(d, p) || !strings.HasSuffix(d, "/") || len(d) < len(p)+1 {
					return nil, refuse("api")
				}
				hosts = append(hosts, d[len(p):len(d)-1])
			}
			sort.Strings(hosts)
			for _, h := range hosts {
				out = append(out, h)
			}
			return out, nil
		})
	return hosts, err
}

// lockRead is the script's call("lock"): one host's lock.json. Absence is
// only ever the listing's answer for the exact key, never a failed GET.
func (e *Engine) lockRead(ctx context.Context, bucket, prefix, host string) (map[string]any, error) {
	var out map[string]any
	_, err := e.call(ctx, "lock", map[string]any{"bucket": bucket, "prefix": prefix, "host": host}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			p, err := dataKeyPrefix(bucket, prefix)
			if err != nil {
				return nil, err
			}
			if !HostName.MatchString(host) {
				return nil, refuse("api")
			}
			if e.Objects == nil {
				return nil, refuse("unsupported")
			}
			store := e.Objects.Bucket(bucket)
			key := p + host + "/lock.json"
			keys, err := store.List(ctx, key)
			if err != nil {
				return nil, objectError(ctx, err)
			}
			found := false
			for _, k := range keys {
				found = found || k == key
			}
			if !found {
				out = map[string]any{"absent": true}
				return out, nil
			}
			body, err := readObject(ctx, store, key)
			if err != nil {
				return nil, err
			}
			v, err := decodeObject(body)
			if err != nil {
				return nil, err
			}
			out = map[string]any{"absent": false, "lock": v}
			return out, nil
		})
	return out, err
}

// pyStrOf is Python's str() of a decoded JSON value, for the messages
// that format one (None, True, numbers and strings as Python prints them;
// a list or object as JSON).
func pyStrOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return string(x)
	}
	s, err := pythonDumps(v)
	if err != nil {
		return "?"
	}
	return s
}

// locksNamingMember is the script's locks_naming_member (§25.6 step 4):
// every lock in the region's data bucket that names the member and is
// neither a release marker nor another box's. The bucket and prefix are
// the tool's own config, never the member's word. Each host the drain
// moved must be found with a lock, or the sweep looked in the wrong place.
func (e *Engine) locksNamingMember(ctx context.Context) ([]string, error) {
	ref, _ := e.hIdentity()["box_ref"].(string)
	iid := e.hStr("iid")
	if e.c.DataBucket == nil || e.c.DataPrefix == nil {
		return nil, refuse("record")
	}
	bucket, prefix := *e.c.DataBucket, *e.c.DataPrefix
	// A cross-check only: a member naming another bucket is misconfigured.
	edges, err := e.edges(ctx, ref)
	if err != nil {
		return nil, err
	}
	if named, ok := edges["data_bucket"].(string); !ok || named != bucket {
		return nil, refuse("data_bucket_mismatch", "bucket", pyStrOf(edges["data_bucket"]))
	}
	drained, _ := e.last("drained", nil)
	report, _ := drained["report"].(map[string]any)
	moved := map[string]bool{}
	if list, ok := report["moved"].([]any); ok {
		for _, m := range list {
			if mm, ok := m.(map[string]any); ok {
				moved[pyStrOf(mm["host"])] = true
			}
		}
	}
	hosts, err := e.lockHosts(ctx, bucket, prefix)
	if err != nil {
		return nil, err
	}
	held, seen := []string{}, map[string]bool{}
	for _, host := range hosts {
		if !HostName.MatchString(host) {
			continue
		}
		v, err := e.lockRead(ctx, bucket, prefix, host)
		if err != nil {
			return nil, err
		}
		if v["absent"] == true {
			continue
		}
		seen[host] = true
		lock, isMap := v["lock"].(map[string]any)
		owner, isStr := lock["owner"].(string)
		if isMap && (lock["carlos_release"] != nil || (isStr && strings.HasPrefix(owner, "released/v1;"))) {
			continue
		}
		switch {
		case !isStr:
			held = append(held, host)
		case strings.HasPrefix(owner, "box/v1;"):
			for _, field := range strings.Split(owner[len("box/v1;"):], ";") {
				if field == "ref="+ref || field == "iid="+iid {
					held = append(held, host)
					break
				}
			}
		case strings.Contains(owner, ref) || strings.Contains(owner, iid):
			held = append(held, host)
		}
	}
	var missed []string
	for host := range moved {
		if !seen[host] {
			missed = append(missed, host)
		}
	}
	sort.Strings(missed)
	if len(missed) > 0 {
		return nil, refuse("lock_sweep_missed", "host", missed[0])
	}
	return held, nil
}

// section is s[name] or {} (the script's `s.get(name) or {}`).
func section(s map[string]any, name string) map[string]any {
	if m, ok := s[name].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// preAction is the script's Operator.pre_action (H5 and R3.1): the locks,
// then the fence, the drain and the incarnation, read once more right
// before the provider action. Any doubt is a failed drain.
func (e *Engine) preAction(ctx context.Context) error {
	iid, tx := e.hStr("iid"), e.hStr("transaction")
	drained, hasDrained := e.last("drained", nil)
	var held []string
	var s map[string]any
	err := func() error {
		var err error
		if held, err = e.locksNamingMember(ctx); err != nil {
			return err
		}
		if s, err = e.status(ctx, iid); err != nil {
			return err
		}
		return e.identity(s, iid)
	}()
	if err != nil {
		if !refusalOrUncertain(err) {
			return err
		}
		return e.drainFailed([]string{reasonOf(err)}, nil)
	}
	if len(held) > 0 {
		if len(held) > 20 {
			held = held[:20]
		}
		return e.drainFailed([]string{Text("lock_held", "hosts", strings.Join(held, ", "))}, nil)
	}
	fence, d := section(s, "fence"), section(s, "drain")
	if fence["state"] != "present" || fence["transaction"] != tx {
		return e.drainFailed([]string{Text("fence_missing")}, nil)
	}
	if d["state"] != "known" || d["transaction"] != tx || d["step"] != "move" ||
		(d["result"] != "ok" && !e.seams.acceptDrainResult) {
		return e.drainFailed([]string{Text("drain_void")}, nil)
	}
	if !hasDrained || !pyEqual(d["incarnation"], drained["incarnation"]) {
		return e.drainFailed([]string{Text("incarnation")}, nil)
	}
	_, err = e.event("pre-action-checked", map[string]any{"fence": fence, "drain": d})
	return err
}

// stopEdge is the script's Operator.stop_edge (R3.1): stop
// carlos-edge.service under the fence and prove it gone (MainPID 0), then
// read the fence once more.
func (e *Engine) stopEdge(ctx context.Context) error {
	iid, tx := e.hStr("iid"), e.hStr("transaction")
	if _, err := e.event("phase", map[string]any{"phase": "edge-stop"}); err != nil {
		return err
	}
	r, err := e.box(ctx, iid, "edge-stop", BoxArgs{})
	if err != nil {
		return err
	}
	systemd, _ := r.Value.(map[string]any)
	pid := pyNumber(systemd["main_pid"])
	if pid == nil || *pid != 0 || (systemd["active_state"] != "inactive" && systemd["active_state"] != "failed") {
		return e.alert("edge_running", false)
	}
	s, err := e.status(ctx, iid)
	if err != nil {
		return err
	}
	if err := e.identity(s, iid); err != nil {
		return err
	}
	fence := section(s, "fence")
	if fence["state"] != "present" || fence["transaction"] != tx {
		return e.alert("fence_missing", false)
	}
	_, err = e.event("edge-stopped", map[string]any{"systemd": systemd, "fence": fence})
	return err
}

// fenceClear is the script's Operator.fence_clear: remove this
// transaction's fence and prove it absent.
func (e *Engine) fenceClear(ctx context.Context) error {
	iid := e.hStr("iid")
	r, err := e.box(ctx, iid, "fence-clear", BoxArgs{Transaction: e.hStr("transaction")})
	if err != nil {
		return err
	}
	s, ok := r.Value.(map[string]any)
	if !ok {
		return refuse("record")
	}
	if err := e.identity(s, iid); err != nil {
		return err
	}
	if section(s, "fence")["state"] != "absent" {
		return refuse("fence_missing")
	}
	_, err = e.event("fence-cleared", map[string]any{"fence": s["fence"]})
	return err
}

// liftFence is the script's Operator.lift_fence: after a finished drain,
// clear the fence once.
func (e *Engine) liftFence(ctx context.Context) error {
	if e.has("drained", nil) && !e.unchanged() && !e.has("fence-cleared", nil) {
		return e.fenceClear(ctx)
	}
	return nil
}

// stopSent: an edge-stop session was ever asked for.
func (e *Engine) stopSent() bool {
	for _, r := range e.j.Rows() {
		args, _ := r["args"].(map[string]any)
		if r["kind"] == "intent" && r["op"] == "session" && args["verb"] == "edge-stop" {
			return true
		}
	}
	return false
}

// stopAndTerminate is the script's Operator.stop_and_terminate: prove the
// edge stopped, read the locks once more now that the member can change
// nothing, then make the provider call. An uncertain terminate is left to
// the watch's TerminateDecision.
func (e *Engine) stopAndTerminate(ctx context.Context) error {
	iid := e.hStr("iid")
	if !e.seams.terminateFirst {
		if err := e.stopEdge(ctx); err != nil {
			return err
		}
	}
	if !e.seams.skipSecondSweep && !e.seams.terminateFirst {
		held, err := e.locksNamingMember(ctx)
		if err != nil {
			return err
		}
		if len(held) > 0 {
			return e.alert("lock_held_after_stop", false)
		}
	}
	if _, err := e.event("phase", map[string]any{"phase": "terminate"}); err != nil {
		return err
	}
	w, err := e.terminate(ctx, iid)
	var u Uncertain
	switch {
	case err == nil:
		if w.Activity != "" {
			if _, err := e.event("terminate-activity", map[string]any{"activity": w.Activity}); err != nil {
				return err
			}
		}
	case !errors.As(err, &u):
		return err
	}
	if e.seams.terminateFirst {
		return e.stopEdge(ctx)
	}
	return nil
}

// terminate is the script's call("terminate", iid=..., decrement=False):
// H4 holds in the adapter (Standby member, desired == minimum).
func (e *Engine) terminate(ctx context.Context, iid string) (WriteResult, error) {
	decrement := e.seams.terminateDecrement != nil
	var w WriteResult
	_, err := e.call(ctx, "terminate", map[string]any{"iid": iid, "decrement": decrement}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			var err error
			if decrement {
				w, err = e.seams.terminateDecrement(ctx, iid)
			} else {
				w, err = e.g.Terminate(ctx, iid)
			}
			if err != nil {
				return nil, err
			}
			return writeMap(w), nil
		})
	return w, err
}

// raiseDesired is the script's call("desired", value=n): only a raise,
// for the replace's final restore (H4, the adapter's own guard).
func (e *Engine) raiseDesired(ctx context.Context, n int) error {
	_, err := e.call(ctx, "desired", map[string]any{"value": n}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		w, err := e.g.RaiseDesired(ctx, n)
		if err != nil {
			return nil, err
		}
		return writeMap(w), nil
	})
	return err
}

// previousTerminateActivities is the script's
// previous_terminate_activities: activity IDs earlier terminate attempts
// own (those their responses named, and those listed when an earlier
// attempt was decided), from the rows before seq.
func (e *Engine) previousTerminateActivities(seq int64) []string {
	ids := map[string]bool{}
	for _, r := range e.j.Rows() {
		if rowSeq(r) >= seq {
			break
		}
		if r["kind"] == "response" && r["op"] == "terminate" {
			if result, ok := r["result"].(map[string]any); ok {
				if id, ok := result["activity"].(string); ok && id != "" {
					ids[id] = true
				}
			}
		}
		if r["kind"] == "terminate-decision" {
			facts, _ := r["facts"].(map[string]any)
			acts, _ := facts["activities"].([]any)
			for _, a := range acts {
				am, _ := a.(map[string]any)
				if id, ok := am["id"].(string); ok && id != "" {
					ids[id] = true
				}
			}
		}
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// departWatch is the script's Operator.depart_watch: every pass asks
// TerminateDecision about the latest terminate intent; once the member is
// gone, the provider check behind H4, the replace's restore of desired
// then minimum, the departure (the member's edges file gone, DR-5), and
// for replace the replacement admitted at the floor.
func (e *Engine) departWatch(ctx context.Context) error {
	iid, kind, n := e.hStr("iid"), e.kind(), e.hInt("n")
	var survivors []string
	for _, m := range e.hMembers() {
		if m != iid {
			survivors = append(survivors, m)
		}
	}
	first, _ := e.last("intent", map[string]any{"op": "terminate"})
	start := rowAtMS(first)
	end := e.clock().Add(standbyWait)
	var departedAt int64
	departed := false
	replacement := ""
	retries := 0
	for {
		if !e.clock().Before(end) {
			return e.alert("watch_timeout", false)
		}
		g, err := e.snapshot(ctx)
		if err != nil {
			return err
		}
		if g.View.Maximum != n || !sameValue(g.View.Template, e.header["template"]) {
			return refuse("members")
		}
		if e.seams.restoreDesiredEarly && kind == "replace" && g.View.Desired < n {
			if err := e.raiseDesired(ctx, n); err != nil {
				return err
			}
			continue
		}
		m, listed := g.View.Members[iid]
		phase := Absent
		var raw any
		if listed {
			phase, raw = m.Phase, m.Raw
		}
		// Every pass, a fresh start or a resume, asks TerminateDecision.
		intent, _ := e.last("intent", map[string]any{"op": "terminate"})
		settled := phase == Absent || phase == Leaving
		var response Row
		for _, r := range e.j.Rows() {
			if r["kind"] == "response" && sameValue(r["intent"], intent["seq"]) {
				response = r
				break
			}
		}
		activityID := ""
		if result, ok := response["result"].(map[string]any); ok {
			activityID, _ = result["activity"].(string)
		}
		facts := TerminateFacts{Phase: phase, Answered: response != nil, ActivityID: activityID,
			PreviousIDs: e.previousTerminateActivities(rowSeq(intent)), IntentAt: rowAtMS(intent),
			IntentSeq: int(rowSeq(intent)), Now: ms(e.clock()), Retries: retries}
		if !settled && phase == Parked {
			as, err := e.activities(ctx, iid)
			if err != nil {
				return err
			}
			for _, a := range as {
				if a.Kind == "terminate" {
					facts.Activities = append(facts.Activities, a)
				}
			}
		}
		d := TerminateDecision(facts)
		if !settled {
			var reason, id any
			if d.Reason != "" {
				reason = d.Reason
			}
			if activityID != "" {
				id = activityID
			}
			previous := make([]any, len(facts.PreviousIDs))
			for i, p := range facts.PreviousIDs {
				previous[i] = p
			}
			journaled := map[string]any{"phase": raw, "member_phase": string(phase), "intent_at": facts.IntentAt,
				"intent_seq": facts.IntentSeq, "now": facts.Now, "retries": retries, "answered": facts.Answered,
				"activity_id": id, "previous_ids": previous, "activities": activityRows(iid, facts.Activities)}
			if _, err := e.event("terminate-decision", map[string]any{"action": d.Action, "reason": reason,
				"facts": journaled}); err != nil {
				return err
			}
		}
		switch d.Action {
		case "fail":
			// An explicit, recoverable stop; the journal stays for resume.
			key := d.Reason
			if key == "" {
				key = "terminate_status"
			}
			return e.alert(key, false)
		case "retry":
			retries++
			if err := e.stopAndTerminate(ctx); err != nil {
				return err
			}
			continue
		case "wait":
			e.sleepWithin(d, end)
			continue
		case "done":
		default:
			return refuse("record")
		}
		others := []string{}
		for _, member := range sortedMembers(g.View) {
			if member != iid {
				others = append(others, member)
			}
		}
		if !e.has("terminate-checked", nil) {
			// The provider check behind H4: terminating the Standby member
			// changed neither desired nor membership.
			if g.View.Desired != n-1 || g.View.Minimum != n-1 || !sameStrings(others, survivors) {
				return e.alert("desired_changed", true)
			}
			members := []any{}
			for _, member := range sortedMembers(g.View) {
				members = append(members, member)
			}
			if _, err := e.event("terminate-checked", map[string]any{"desired": g.View.Desired, "members": members}); err != nil {
				return err
			}
		}
		if kind == "replace" {
			// V11 (fail closed, a deviation from the script's
			// depart_watch): each restore is recorded once a describe
			// shows it reached N. Only a restore with no answer (never
			// sent, or its answer lost) is sent again. A value below N
			// after AWS answered the restore, or after a describe saw
			// it at N, is a change outside this transaction: a failed
			// probe, never raised again.
			restored, err := e.restoreCapacity(ctx, g.View, n)
			if err != nil {
				return err
			}
			if !restored {
				continue
			}
		}
		if !departed {
			keys, err := e.edgesList(ctx)
			if err != nil {
				return err
			}
			ref, _ := e.hIdentity()["box_ref"].(string)
			present := false
			for _, k := range keys {
				if m := EdgesKey.FindStringSubmatch(k); m != nil && m[1] == ref {
					present = true
				}
			}
			if !present {
				departed, departedAt = true, ms(e.clock())
				if _, err := e.event("departure-finished", map[string]any{"seconds": seconds(departedAt - start)}); err != nil {
					return err
				}
			}
		}
		ready := true
		for _, member := range survivors {
			ready = ready && peerOK(g, member)
		}
		if kind == "replace" {
			var fresh []string
			for _, member := range others {
				if !containsString(e.hMembers(), member) {
					fresh = append(fresh, member)
				}
			}
			// V10 (fail closed, a deviation from the script): once a replacement was admitted, the new
			// member must stay exactly that one; any other set fails,
			// and is never admitted again silently.
			if admitted, ok := e.last("replacement-admitted", nil); ok {
				if len(fresh) != 1 || fresh[0] != admitted["iid"] {
					return e.alert("members", true)
				}
			}
			if len(fresh) > 1 || g.View.Desired != n || g.View.Minimum != n {
				return refuse("members")
			}
			ready = ready && len(fresh) == 1 && peerOK(g, fresh[0])
			if ready && replacement == "" {
				err := e.admitReplacement(ctx, fresh[0], start)
				switch {
				case err == nil:
					replacement = fresh[0]
				case isStop(err, "generations-floor"):
					return err
				case refusalOrUncertain(err):
					ready = false
				default:
					return err
				}
			}
			ready = ready && replacement != ""
		} else if g.View.Desired != n-1 || g.View.Minimum != n-1 || !sameStrings(others, survivors) {
			return e.alert("desired_changed", true)
		}
		if ready && departed {
			return e.finishDepart(start, departedAt, replacement)
		}
		e.sleepFor(summaryWait, end)
	}
}

// restoreCapacity is the replace's restore of desired, then minimum, to
// n (V11). It reports whether both are restored; when not, it has sent
// the next restore and the watch reads the group again.
func (e *Engine) restoreCapacity(ctx context.Context, g GroupView, n int) (bool, error) {
	steps := []struct {
		value          int
		row, phase, op string
		send           func() error
	}{
		{g.Desired, "desired-restored", "restore-desired", "desired", func() error { return e.raiseDesired(ctx, n) }},
		{g.Minimum, "minimum-restored", "restore-minimum", "minimum", func() error { return e.setMinimum(ctx, n) }},
	}
	for _, st := range steps {
		if e.has(st.row, nil) {
			if st.value < n {
				return false, e.alert("desired_changed", true)
			}
			continue
		}
		if st.value < n {
			if e.restoreAnswered(st.op, n) {
				return false, e.alert("desired_changed", true)
			}
			if _, err := e.event("phase", map[string]any{"phase": st.phase}); err != nil {
				return false, err
			}
			return false, st.send()
		}
		if _, err := e.event(st.row, map[string]any{"value": st.value}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// restoreAnswered reports whether a restore of op to n sent after the
// terminate check has a response row: AWS answered it, so the value
// reached n whatever a later describe shows.
func (e *Engine) restoreAnswered(op string, n int) bool {
	if e.j == nil {
		return false
	}
	after := false
	var intents []any
	for _, r := range e.j.Rows() {
		switch {
		case r["kind"] == "terminate-checked":
			after = true
		case !after:
		case r["kind"] == "intent" && r["op"] == op && sameValue(r["args"], map[string]any{"value": n}):
			intents = append(intents, r["seq"])
		case r["kind"] == "response" && r["op"] == op:
			for _, seq := range intents {
				if sameValue(r["intent"], seq) {
					return true
				}
			}
		}
	}
	return false
}

// admitReplacement: the replacement is online, ready, and at the floor
// too (§25.9: it publishes ha_take 1), and, while generations_floor is
// set, publishes replica-generations-1 (generationsAdmitted).
func (e *Engine) admitReplacement(ctx context.Context, iid string, start int64) error {
	on, err := e.online(ctx, iid)
	if err != nil {
		return err
	}
	if !on {
		return refuse("offline")
	}
	r, err := e.readiness(ctx, iid)
	if err != nil {
		return err
	}
	if take, ok := r.Edges["ha_take"].(int64); !ok || take != 1 {
		return refuse("admission")
	}
	if err := e.generationsAdmitted(r); err != nil {
		return err
	}
	_, err = e.event("replacement-admitted", map[string]any{"iid": iid, "seconds": seconds(ms(e.clock()) - start)})
	return err
}

// seconds is a millisecond span in the script's float seconds.
func seconds(ms int64) float64 { return float64(ms) / 1000 }

func containsString(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}

// finishDepart is the script's Operator.finish_depart: the fence went
// with the member's disk, so no fence-clear; the summary; done.
func (e *Engine) finishDepart(start, departedAt int64, replacement string) error {
	kind, n := e.kind(), e.hInt("n")
	// R3.1: the fence lived on the member's disk, which went with it.
	if _, err := e.event("fence-moot", map[string]any{"reason": Text("fence_moot")}); err != nil {
		return err
	}
	e.say("fence", Text("fence_moot"))
	var r any
	if replacement != "" {
		r = replacement
	}
	if err := e.drainSummary(map[string]any{"replacement": r, "departure_seconds": seconds(departedAt - start)}); err != nil {
		return err
	}
	outcome := "removed"
	if kind == "replace" {
		outcome = "replaced"
	}
	if _, err := e.event("done", map[string]any{"outcome": outcome}); err != nil {
		return err
	}
	if err := e.s.Finish(); err != nil {
		return err
	}
	if kind == "replace" {
		e.say("done", Text("replaced"))
	} else {
		e.say("done", Text("removed", "n", strconv.Itoa(n-1)))
	}
	return nil
}

// sized is Python's len() of a report field, `len(x or [])`.
func sized(v any) (int, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case bool:
		if !x {
			return 0, nil
		}
	case []any:
		return len(x), nil
	case map[string]any:
		return len(x), nil
	case string:
		return len([]rune(x)), nil
	}
	if n := pyNumber(v); n != nil && *n == 0 {
		return 0, nil
	}
	// len() of a number raised TypeError, which main printed as record.
	return 0, refuse("record")
}

// drainSummary is the script's Operator.drain_summary: the drain's
// outcome for the operator, journaled as report and printed as one JSON
// line (Python's json.dumps with sort_keys).
func (e *Engine) drainSummary(extra map[string]any) error {
	drained, _ := e.last("drained", nil)
	report := section(drained, "report")
	holds := section(report, "holds")
	moved, err := sized(report["moved"])
	if err != nil {
		return err
	}
	released, err := sized(report["released"])
	if err != nil {
		return err
	}
	summary := map[string]any{"transaction": e.hStr("transaction"), "transaction_kind": e.kind(),
		"member": e.hStr("iid"), "hosts_moved": moved, "hosts_released": released,
		"longest_hold_ms": holds["longest_ms"], "todays_answer": holds["todays_answer"],
		"connections_closed_at_bound": report["connections_closed_at_bound"]}
	for k, v := range extra {
		summary[k] = v
	}
	if _, err := e.event("report", summary); err != nil {
		return err
	}
	line, err := pythonDumps(summary)
	if err != nil {
		return refuse("record")
	}
	_, _ = e.out.Write([]byte(line + "\n"))
	return nil
}

// CancelDrain is the script's cancel_drain: drain --cancel on the member
// for transaction tx, a transaction closed after a failed drain or one
// whose return stopped because the agent may still move hosts. The box
// verb removes the fence and fails unless the agent or systemd confirmed
// the stop; status proves it. The caller holds the group lock.
func (e *Engine) CancelDrain(ctx context.Context, iid, tx string) error {
	if !e.s.Held() || !TX.MatchString(tx) || strings.HasPrefix(tx, "-") {
		return refuse("record")
	}
	j, err := e.s.Load(tx, false)
	if err != nil {
		return err
	}
	e.open(j)
	defer e.close()
	done, closed := e.last("done", nil)
	// A closed failed drain, or one whose return stopped because the
	// agent still moved hosts (refuseWhileMoving).
	stoppedMoving := !closed && e.has("return-refused-moving", nil)
	kind := e.kind()
	if (kind != "roll" && !departKinds[kind]) || e.hStr("iid") != iid ||
		!(stoppedMoving || closed && done["outcome"] == "drain-failed") || !e.has("drain-failed", nil) {
		return refuse("cancel_refused")
	}
	if valid, ok := e.last("validated", nil); ok {
		for k, v := range valid {
			switch k {
			case "seq", "previous", "hash", "kind", "at_ms":
				continue
			}
			e.header[k] = v
		}
	}
	r, err := e.box(ctx, iid, "drain-cancel", BoxArgs{Transaction: tx})
	if err != nil {
		return err
	}
	v, ok := r.Value.(map[string]any)
	if !ok {
		return refuse("record")
	}
	if exit := pyNumber(v["exit"]); exit != nil && *exit == 1 {
		if _, err := e.event("drain-cancel-failed", map[string]any{"detail": v["detail"]}); err != nil {
			return err
		}
		return refuse("cancel_failed", "detail", pyStrOf(v["detail"]))
	}
	if err := e.identity(v, iid); err != nil {
		return err
	}
	fence, drain := section(v, "fence"), section(v, "drain")
	if fence["state"] != "absent" || drain["transaction"] == tx {
		if _, err := e.event("drain-cancel-failed", map[string]any{"fence": fence, "drain": drain}); err != nil {
			return err
		}
		f, ferr := pythonDumps(fence)
		d, derr := pythonDumps(drain)
		if ferr != nil || derr != nil {
			return refuse("record")
		}
		// The script's json.dumps(dict(fence=..., drain=...)): fence first.
		return refuse("cancel_failed", "detail", `{"fence": `+f+`, "drain": `+d+`}`)
	}
	if _, err := e.event("drain-cancelled", map[string]any{"fence": fence, "drain": drain,
		"attended_by": e.attended}); err != nil {
		return err
	}
	e.say("cancel-drain", Text("cancelled"))
	return nil
}
