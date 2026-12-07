package grouproll

import (
	"context"
	"errors"
)

// errAbort carries a Ctrl-C out of plan's checks: the script's check()
// caught only Refusal, Uncertain and the damaged-record errors, so a
// KeyboardInterrupt ended the plan.
type errAbort struct{ err error }

func (e errAbort) Error() string { return e.err.Error() }
func (e errAbort) Unwrap() error { return e.err }

// Plan is the script's Operator.plan: read the group and every member's
// readiness, collect every refusal instead of stopping at the first, and
// change nothing. It journals into a new plan-<hex>.log, prints the
// state directory, each distinct refusal, the maintenance sequence and the
// log's path, and reports whether the group is ready.
//
// The caller holds the group lock. Before the log is created the engine
// asks the provider who it runs as, and the begin row records that user
// id; a failure there (an expired SSO token) is returned with no log
// written and no group read.
func (e *Engine) Plan(ctx context.Context, iid, sha string) (ok bool, err error) {
	if !e.s.Held() {
		return false, refuse("busy")
	}
	if e.Caller == nil {
		return false, refuse("unsupported")
	}
	user, _, err := e.Caller.CallerIdentity(ctx)
	if err != nil {
		return false, err
	}
	j, err := e.s.CreatePlanLog()
	if err != nil {
		return false, err
	}
	e.j = j
	defer func() {
		j.Close()
		e.j = nil
	}()
	if _, err := e.event("begin", map[string]any{"config": e.c.Map(), "attended_by": e.attended,
		"command": "plan", "caller_user_id": user}); err != nil {
		return false, err
	}
	var refusals []any
	check := func(fn func() error) bool {
		err := fn()
		if err == nil {
			return true
		}
		if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			panic(errAbort{err})
		}
		var r Refusal
		var u Uncertain
		switch {
		case errors.As(err, &r):
			refusals = append(refusals, r.Error())
		case errors.As(err, &u):
			refusals = append(refusals, u.Error())
		default:
			refusals = append(refusals, Text("record"))
		}
		return false
	}
	require := func(cond bool, key string) func() error {
		return func() error {
			if !cond {
				return refuse(key)
			}
			return nil
		}
	}
	defer func() {
		if r := recover(); r != nil {
			a, isAbort := r.(errAbort)
			if !isAbort {
				panic(r)
			}
			ok, err = false, a.err
		}
	}()

	e.say("state", e.s.Directory())
	check(require(IID.MatchString(iid) && SHA.MatchString(sha), "config_invalid"))
	check(func() error {
		active, err := e.s.ActiveID()
		if err != nil {
			return err
		}
		return require(active == "", "active")()
	})
	check(func() error {
		blocked, err := e.blocked()
		if err != nil {
			return err
		}
		return require(!blocked, "blocked")()
	})
	var snap snapshotView
	snapped := check(func() (err error) { snap, err = e.snapshot(ctx); return err })
	var h Hook
	hooked := check(func() (err error) { h, err = e.hook(ctx); return err })
	// The script compares the failed read's None with the hook too.
	check(require(hooked && e.hookOK(h), "hook"))
	if snapped {
		check(require(shapeOK(snap.View, iid), "shape"))
		check(func() error {
			// A missing or unreadable observation is the observation's
			// refusal, as preflight says it (the script said "record").
			obs, err := e.s.Read(e.s.ObservationPath())
			if err != nil {
				return refuse("observation")
			}
			accepted, err := e.observationAccepted(ctx, obs, snap.View.Template)
			if err != nil {
				return err
			}
			return require(accepted, "observation")()
		})
		for _, m := range sortedMembers(snap.View) {
			var on bool
			read := check(func() (err error) { on, err = e.online(ctx, m); return err })
			check(require(read && on, "offline"))
			check(require(peerOK(snap, m), "peer"))
			if read && on {
				var ready readiness
				if check(func() (err error) { ready, err = e.readiness(ctx, m); return err }) && m == iid {
					check(require(permitState(ready.Status) == "absent", "permit"))
					check(require(ready.Status["binary_sha256"] != sha, "process"))
				}
			}
		}
	}
	// #1762: what the roll refuses for the candidate's release, where the
	// roll's floor step maps it through the signed pointers (a release
	// key, and ha_floor, data_bucket and data_prefix set): below
	// generations_floor, below min_release, or an artifact the pointers
	// cannot map. A generations_floor the floor step cannot read is its
	// floor_config refusal. Elsewhere plan maps nothing, as the floor step
	// does, and prepare checks the release the member reports.
	floorRead := e.c.HAFloor != nil && e.c.DataBucket != nil && e.c.DataPrefix != nil
	if e.c.GenerationsFloor != nil {
		check(require(floorRead, "floor_config"))
	}
	if SHA.MatchString(sha) && floorRead && e.c.ReleasePublicKey != nil {
		check(func() error { return e.planReleaseFloors(ctx, sha) })
	}
	if refusals == nil {
		refusals = []any{}
	}
	if _, err := e.event("done", map[string]any{"outcome": "plan", "refusals": refusals}); err != nil {
		return false, err
	}
	seen := map[string]bool{}
	for _, r := range refusals {
		reason := r.(string)
		if !seen[reason] {
			seen[reason] = true
			e.say("refused", reason)
		}
	}
	e.say("plan", Text("sequence"))
	e.say("journal", j.Path())
	return len(refusals) == 0, nil
}

// planReleaseFloors is Plan's check of the candidate's release against
// generations_floor and min_release (#1762), mapped as the floor step maps
// it: a refusal, or nil.
func (e *Engine) planReleaseFloors(ctx context.Context, sha string) error {
	version, err := e.releaseForSHA(ctx, sha)
	if err != nil {
		return err
	}
	if g := e.c.GenerationsFloor; g != nil && belowFloor(version, *g) {
		return refuse("floor_generations_version", "release", version)
	}
	if belowFloor(version, e.c.MinRelease) {
		return refuse("release_floor")
	}
	return nil
}
