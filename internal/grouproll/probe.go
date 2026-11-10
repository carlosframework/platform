package grouproll

import (
	"context"
	"errors"
	"io"
	"time"
)

// The Standby observation probe (scripts/region-group-probe.py, spec §3
// and V7): park an unchanged member through Standby and return it, under
// the group lock, to record that the group has no return hook. It is the
// roll engine in probe mode (Engine.probe), as the script's Probe is a
// subclass of its Operator:
//
//   - box sessions are status only; any other verb is refused
//     probe_read_only before it is journaled (box);
//   - every group read the probe makes is reconciled with the member's own
//     membership row (reconcile), and the member's scaling activities are
//     read beside it;
//   - the member must keep its permit absent and, once validated, its
//     original binary and edge process (probeIdentity);
//   - readiness never runs the maintenance checks (readinessFor);
//   - there is no artifact to prepare and no action to run or verify
//     (probeFacts);
//   - the probe verbs accept only probe journals, and the roll verbs
//     refuse them (checkJournalKind).
//
// A pass prints the no-hook observation record. The probe never writes
// provider-observation.json: the controller places it by hand.

// probeCompletions are the lifecycle completion intents a passing probe's
// journal must not hold.
var probeCompletions = map[string]bool{"complete": true, "complete_lifecycle_action": true, "abandon": true}

// Probe is the script's Probe.probe: open a probe transaction for member
// iid and run it. The caller holds the group lock. A preflight refusal
// closes the transaction preflight-refused.
func (e *Engine) Probe(ctx context.Context, iid string) error {
	e.probe = true
	if !e.s.Held() {
		return refuse("busy")
	}
	if active, err := e.s.ActiveID(); err != nil {
		return err
	} else if active != "" {
		return refuse("active")
	}
	if e.Caller == nil {
		return refuse("unsupported")
	}
	user, _, err := e.Caller.CallerIdentity(ctx)
	if err != nil {
		return err
	}
	j, err := e.s.Create(Header{Kind: "probe", Transaction: "probe-" + randomHex(), IID: iid,
		AttendedBy: e.attended, CallerUserID: user})
	if err != nil {
		return err
	}
	e.open(j)
	defer e.close()
	e.say("journal", j.Path())
	return e.probeResume(ctx)
}

// ProbeResume is the probe's resume verb: continue probe transaction tx.
func (e *Engine) ProbeResume(ctx context.Context, tx string) error {
	e.probe = true
	if err := e.load(tx); err != nil {
		return err
	}
	defer e.close()
	return e.probeResume(ctx)
}

// ProbeAbandon is the probe's abandon verb: the roll's abandon, on probe
// journals only.
func (e *Engine) ProbeAbandon(ctx context.Context, tx string) error {
	e.probe = true
	return e.Abandon(ctx, tx)
}

// ProbeCloseLost is the probe's close-lost verb: the roll's close-lost, on
// probe journals only. Closure reads the group's own member list, never
// the probe's reconciled one.
func (e *Engine) ProbeCloseLost(ctx context.Context, tx string) error {
	e.probe = true
	return e.CloseLost(ctx, tx)
}

// probeResume is the script's Probe.resume: preflight a transaction that
// was never validated (a refusal closes it preflight-refused; an
// interrupt leaves it open), close a done one, else resume the engine.
func (e *Engine) probeResume(ctx context.Context) error {
	if err := e.checkJournalKind(); err != nil {
		return err
	}
	if err := e.activeHere(); err != nil {
		return err
	}
	if !e.has("validated", nil) && !e.has("done", nil) {
		e.header = cloneRow(e.j.Rows()[0])
		if err := e.probePreflight(ctx, e.hStr("iid")); err != nil {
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
	}
	if e.has("done", nil) {
		return e.s.Finish()
	}
	return e.resume(ctx)
}

// probePreflight is the script's Probe.preflight: the group's shape and
// launch hook, every member online, serving and ready, then the validated
// row naming the member's binary as both old and new.
func (e *Engine) probePreflight(ctx context.Context, iid string) error {
	if !IID.MatchString(iid) {
		return refuse("config_invalid")
	}
	if blocked, err := e.blocked(); err != nil {
		return err
	} else if blocked {
		return refuse("blocked")
	}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	if !shapeOK(snap.View, iid) {
		return refuse("shape")
	}
	h, err := e.hook(ctx)
	if err != nil {
		return err
	}
	if !e.hookOK(h) {
		return refuse("hook")
	}
	var status map[string]any
	for _, m := range sortedMembers(snap.View) {
		on, err := e.online(ctx, m)
		if err != nil {
			return err
		}
		if !on {
			return refuse("offline")
		}
		if !peerOK(snap, m) {
			return refuse("peer")
		}
		ready, err := e.readiness(ctx, m)
		if err != nil {
			return err
		}
		if m == iid {
			status = ready.Status
		}
	}
	identity := map[string]any{}
	for _, k := range []string{"iid", "boot_id", "account", "region", "group", "config_digest", "box_ref"} {
		v, ok := status[k]
		if !ok {
			return refuse("record")
		}
		identity[k] = v
	}
	edge, _ := status["edge"].(map[string]any)
	process, ok := edge["identity"]
	if !ok {
		return refuse("record")
	}
	members := []any{}
	for _, m := range sortedMembers(snap.View) {
		members = append(members, m)
	}
	details := map[string]any{"old": status["binary_sha256"], "new": status["binary_sha256"],
		"n": snap.View.Desired, "members": members, "template": snap.View.Template,
		"original_process": process, "identity": identity}
	row, err := e.event("validated", details)
	if err != nil {
		return err
	}
	// The header as the journal holds it, so later reads compare decoded
	// values with decoded values.
	for k, v := range row {
		switch k {
		case "seq", "previous", "hash", "kind", "at_ms":
			continue
		}
		e.header[k] = v
	}
	return nil
}

// reconcile is the script's Probe.call("group"): the member's own
// membership row must name this group and the group's launch template;
// its lifecycle state and health replace the group's, a missing row
// removes the member, and the member's scaling activities are read. The
// group's own answer is journaled unchanged by describe.
func (e *Engine) reconcile(ctx context.Context, g GroupView) (GroupView, error) {
	iid := e.hStr("iid")
	var row MemberRow
	var found bool
	if _, err := e.call(ctx, "instance", map[string]any{"iid": iid}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		var err error
		row, found, err = e.g.Membership(ctx, iid)
		if err != nil {
			return nil, err
		}
		return memberRows(row, found), nil
	}); err != nil {
		return GroupView{}, err
	}
	members := make(map[string]Member, len(g.Members))
	for k, v := range g.Members {
		members[k] = v
	}
	if found {
		if row.IID != iid || row.Group != e.c.Group {
			return GroupView{}, refuse("scope")
		}
		if (row.Template == nil) != (g.Template == nil) || !pyEqual(row.Template, g.Template) {
			return GroupView{}, refuse("members")
		}
		// Preserve the group membership; use the member's own lifecycle.
		if _, ok := members[iid]; ok {
			members[iid] = Member{Phase: row.Phase, Raw: row.Raw, Healthy: row.Healthy}
		}
	} else {
		delete(members, iid)
	}
	g.Members = members
	if _, err := e.activities(ctx, iid); err != nil {
		return GroupView{}, err
	}
	return g, nil
}

// memberRows is the "instance" answer as the journal records it: the
// member's own row, or none.
func memberRows(row MemberRow, found bool) []any {
	if !found {
		return []any{}
	}
	var template any
	if row.Template != nil {
		template = row.Template
	}
	return []any{map[string]any{"iid": row.IID, "group": row.Group, "template": template,
		"state": row.Raw, "phase": string(row.Phase), "healthy": row.Healthy}}
}

// probeIdentity is the script's Probe.identity beyond the roll's: the
// member keeps no permit and, once validated, its original binary and
// edge process.
func (e *Engine) probeIdentity(s map[string]any, iid string) error {
	if e.header == nil || iid != e.hStr("iid") {
		return nil
	}
	if permitState(s) != "absent" {
		return refuse("permit")
	}
	if old, ok := e.header["old"]; ok {
		edge, _ := s["edge"].(map[string]any)
		if !pyEqual(s["binary_sha256"], old) || !pyEqual(edge["identity"], e.header["original_process"]) {
			return refuse("probe_unchanged")
		}
	}
	return nil
}

// probeFacts is the script's Probe.decision_facts: nothing to prepare,
// observe or verify, and a return hook seen in the member's own row is a
// hook too.
func (e *Engine) probeFacts(f *Facts) {
	f.Prepared, f.PendingChecked, f.ActionVerified = true, true, true
	if f.Hook || e.j == nil {
		return
	}
	iid := e.hStr("iid")
	for _, r := range e.j.Rows() {
		if r["kind"] != "response" || r["op"] != "instance" {
			continue
		}
		rows, _ := r["result"].([]any)
		for _, x := range rows {
			m, _ := x.(map[string]any)
			if m["iid"] == iid && m["group"] == e.c.Group && m["phase"] == string(ReturnHeld) {
				f.Hook = true
				return
			}
		}
	}
}

// probeFinish is the script's Probe.finish_return: the returned member is
// unchanged, the journal holds no lifecycle completion and no return hook
// evidence, and no divergence is flagged. It records and prints the
// no-hook observation and closes the transaction probe-pass.
func (e *Engine) probeFinish(ready *readiness) error {
	if ready == nil {
		return refuse("record")
	}
	iid := e.hStr("iid")
	if err := e.identity(ready.Status, iid); err != nil {
		return err
	}
	completions := 0
	for _, r := range e.j.Rows() {
		if op, _ := r["op"].(string); r["kind"] == "intent" && probeCompletions[op] {
			completions++
		}
	}
	f, err := e.decisionFacts("return", nil, false, observed{})
	if err != nil {
		return err
	}
	if completions != 0 {
		return refuse("record")
	}
	blocked, err := e.blocked()
	if err != nil {
		return err
	}
	if f.Hook || blocked {
		return refuse("blocked")
	}
	record := map[string]any{"v": 1, "group_arn": e.c.GroupARN, "hook": e.c.Hook,
		"template": e.header["template"], "documented_no_hook": true}
	line, err := pythonDumps(record)
	if err != nil {
		return refuse("record")
	}
	if _, err := e.event("probe-pass", map[string]any{"record": record, "return_completions": completions,
		"return_hook_observed": f.Hook}); err != nil {
		return err
	}
	if _, err := e.event("done", map[string]any{"outcome": "probe-pass"}); err != nil {
		return err
	}
	if err := e.s.Finish(); err != nil {
		return err
	}
	io.WriteString(e.out, line+"\n")
	e.say("journal", e.j.Path())
	return nil
}
