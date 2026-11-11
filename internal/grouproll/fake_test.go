//go:build linux || darwin

package grouproll

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The Go port of the script test's Fake (scripts/region_group_roll_test.py,
// class Fake): one provider group and its members' boxes, in memory, with
// the script's fixtures (testdata/live, copied from
// scripts/testdata/region_group_live). It implements Group, Box, Caller and
// Objects, records every operation by the script's op names, and moves time
// only through sleep.
//
// Extension points for later tasks (the script's tests wrap request and
// perform; these are the same seams):
//   - before runs before every operation, after the call is recorded: make
//     time pass, mutate state, or return an error to fail the operation.
//   - wrap sees every operation's result and error and may replace them
//     (racing readiness, malformed answers).
//   - after runs after every write, named as the script's writes list names
//     it (minimum, desired, enter, exit, terminate, or the box verb).
//   - fault/faultAt (with failBefore) inject a death or an Uncertain at the
//     Nth write, exactly as the script's fault and fault_at do. A death is a
//     panic(fakeDeath{...}); tests recover it with expectDeath.
//   - every field below is plain state a test may set before a run.

const (
	fakeIID  = "i-0123456789abcdef0"
	fakePeer = "i-0fedcba9876543210"
	fakeBox  = "g-00000000000000000000"
	fakePBox = "g-11111111111111111111"
)

var (
	oldSHA = strings.Repeat("a", 64)
	newSHA = strings.Repeat("b", 64)
	// fakeStart is the script Fake's now (1800000000.0).
	fakeStart = time.Unix(1800000000, 0).UTC()
	// fakeTemplate is the captured group's launch template.
	fakeTemplate = map[string]any{"LaunchTemplateId": "lt-0123456789abcdef0",
		"LaunchTemplateName": "example-group", "Version": "1"}
)

// fakeCall is one recorded operation: the script's op and its arguments.
type fakeCall struct {
	Op   string
	Args map[string]any
}

// fakeDeath is the script's Death: the process dies at that point.
type fakeDeath struct{ At string }

type fake struct {
	t *testing.T
	c Config

	now                       time.Time
	minimum, desired, maximum int
	order                     []string          // members in the order the group lists them
	states                    map[string]string // raw provider lifecycle state ("Terminated" = gone)
	ec2State                  string            // "" = not found
	tg                        map[string]string
	boxes                     map[string]map[string]any
	online                    bool
	admitted                  bool
	outage                    bool
	hook                      bool
	hookTimeout               int
	lossAfterExit             bool
	prepareBad                bool
	deadline                  time.Time
	launches, exits, abandons int
	activity                  []Activity
	used                      map[[2]string]bool
	permitBodies              map[string]map[string]any
	publicationLag            time.Duration
	published                 map[string]time.Time
	version                   string
	previousResult            any
	targetWarmup              time.Duration
	targetReadyAt             *time.Time
	templateRelease           string
	templateData              map[string]map[string]any // by version; default the same data for every version
	pinned                    map[string]any            // the group's pinned template; nil is fakeTemplate
	userID                    string

	writes []string
	calls  []fakeCall

	fault      string // "death" or "uncertain"
	faultAt    int
	failBefore bool
	before     func(op string, args map[string]any) error
	wrap       func(op string, args map[string]any, result any, err error) (any, error)
	after      func(name string)
	// cancelSession answers CancelSession; nil succeeds.
	cancelSession func(id string) error
	// sessions, when set, names the session each box call reports.
	sessions func(iid, verb string) []string
	// intercept, when set, runs every operation instead of the plain
	// path: perform runs the operation and records it as a write when it
	// is one (the seeded simulation's provider).
	intercept func(op string, args map[string]any, write bool, perform func() (any, error)) (any, error)
	// phase, when set, replaces the adapter's phase mapping (the
	// PreInService-as-InService mutation).
	phase func(raw string) Phase
	// violations are protocol breaches the fake saw (a permit outside
	// Standby, an action without its permit, a lifecycle completion).
	// collect keeps them for the test to read instead of failing it.
	violations []string
	collect    bool
	continues  int

	// The floor's objects (held-floor-sha-map's HeldFake). haTake is
	// each member box's ha_take by box ref when set (an absent ref
	// publishes 1, a nil value publishes none); a nil map publishes no
	// ha_take at all. haHandover is the same for ha_handover, the
	// capability the floor counts. fixed are boxes outside the group with
	// an edges file; pointers are the router pointers' bytes by channel (an
	// absent channel fails the GET).
	haTake     map[string]any
	haHandover map[string]any
	fixed      map[string]fixedEdges
	pointers   map[string][]byte

	// held is the planned handovers' provider and agent (the held
	// branch's HeldFake); nil keeps the roll fake as it was.
	held *heldFake

	// dataBucket and locks are the region's data bucket and its host
	// locks (host: its lock.json body; nil is no lock), which a DR-4
	// roll's lock sweep reads (spec V13). The held fake's own pair
	// replaces them when it is set.
	dataBucket string
	locks      map[string]any
}

// fixedEdges is a box outside the group: its ha_take and ha_handover
// (nil: none) and how old its edges file's generation is.
type fixedEdges struct {
	haTake, haHandover any
	age                time.Duration
}

// newFake is a group of n members (the script's Fake has two): the
// member fakeIID, the peer fakePeer, then generated peers.
func newFake(t *testing.T, n int) *fake {
	t.Helper()
	if n < 2 {
		t.Fatalf("newFake: n = %d, want at least two members", n)
	}
	f := &fake{
		t: t, c: testConfig(t), now: fakeStart,
		minimum: n, desired: n, maximum: n,
		states: map[string]string{}, ec2State: "running", tg: map[string]string{},
		boxes: map[string]map[string]any{}, online: true, admitted: true, hookTimeout: 900,
		used: map[[2]string]bool{}, permitBodies: map[string]map[string]any{},
		publicationLag: 2 * time.Second, published: map[string]time.Time{},
		version: "v0.34.0", targetWarmup: 30 * time.Second, templateRelease: "v0.34.0",
		userID:     "AIDAEXAMPLEOPERATOR",
		dataBucket: "example-bucket",
		locks:      map[string]any{"blog": heldLock(ref(fakePeer), fakePeer)},
	}
	f.order = []string{fakeIID, fakePeer}
	for i := 2; i < n; i++ {
		f.order = append(f.order, fmt.Sprintf("i-%017x", i))
	}
	for _, iid := range f.order {
		f.states[iid] = "InService"
		f.tg[iid] = "healthy"
		f.boxes[iid] = f.box(iid)
		f.published[iid] = f.now.Add(-5 * time.Second)
	}
	return f
}

// liveFixtures caches the fixtures' bytes: the simulation reads a status
// thousands of times.
var liveFixtures sync.Map

// liveFixture reads a copied live fixture.
func liveFixture(t *testing.T, name string) []byte {
	t.Helper()
	if b, ok := liveFixtures.Load(name); ok {
		return b.([]byte)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "live", name))
	if err != nil {
		t.Fatal(err)
	}
	liveFixtures.Store(name, b)
	return b
}

// liveStatus is the captured root status (live.status()).
func liveStatus(t *testing.T) map[string]any {
	t.Helper()
	lines := strings.Split(string(liveFixture(t, "status-framed-raw.txt")), "\n")
	v, err := decodeStrict([]byte(lines[1]))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

// liveEdges is a captured edges file.
func liveEdges(t *testing.T, box string) map[string]any {
	t.Helper()
	v, err := decodeStrict(liveFixture(t, "edges-"+box+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

// stamp is the script's stamp: an RFC 3339 UTC time with a Z.
func stamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.999999") + "Z"
}

// box is the script Fake's box(iid): the live status for this member.
func (f *fake) box(iid string) map[string]any {
	boot := "boot-" + iid
	s := liveStatus(f.t)
	s["iid"], s["boot_id"], s["account"] = iid, boot, f.c.Account
	s["region"], s["group"] = f.c.Region, f.c.Group
	s["config_digest"], s["box_ref"], s["binary_sha256"] = strings.Repeat("c", 64), "g-"+iid[2:], oldSHA
	e := s["edge"].(map[string]any)
	e["pid"], e["start_time"], e["identity"] = int64(100), "100", boot+":100:100"
	e["started_at"] = stamp(f.now.Add(-60 * time.Second))
	return s
}

func (f *fake) edge(iid string) map[string]any { return f.boxes[iid]["edge"].(map[string]any) }

func (f *fake) permit(iid string) map[string]any { return f.boxes[iid]["permit"].(map[string]any) }

// presentPermit leaves a present permit for action on the member's box,
// as another transaction's permit would be.
func (f *fake) presentPermit(iid, tx, action string) {
	p := f.permit(iid)
	p["state"], p["transaction"], p["action"] = "present", tx, action
	p["expires"], p["accepted"], p["consumed"], p["rollback_consumed"] = f.now.Unix()+3600, true, false, false
}

func (f *fake) clock() time.Time { return f.now }

// sleep is the script Fake's sleep: time passes, and a held return hook's
// deadline abandons the member and launches a replacement.
func (f *fake) sleep(d time.Duration) {
	f.now = f.now.Add(d)
	if !f.deadline.IsZero() && !f.now.Before(f.deadline) && f.states[fakeIID] == "Pending:Wait" {
		f.states[fakeIID] = "Terminated"
		f.abandons++
		f.launches++
		replacement := "i-" + strings.Repeat("3", 17)
		f.states[replacement] = "Pending:Wait"
		f.order = append(f.order, replacement)
		delete(f.tg, fakeIID)
		f.tg[replacement] = "initial"
		f.deadline = time.Time{}
	}
	if f.held != nil {
		f.heldSleep()
	}
}

func copyArgs(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	n, err := normalize(args)
	if err != nil {
		panic(err)
	}
	return n.(map[string]any)
}

// isWrite is the script Fake's write test.
func isWrite(op string, args map[string]any) bool {
	switch op {
	case "minimum", "enter", "exit", "complete", "desired", "terminate":
		return true
	case "session":
		return args["verb"] != "status"
	}
	return false
}

// violate records a protocol breach: a test failure, or kept in
// violations when collect is set.
func (f *fake) violate(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	f.violations = append(f.violations, msg)
	if !f.collect && f.t != nil {
		f.t.Error(msg)
	}
}

// request is the script Fake's request: record, inject, perform.
func (f *fake) request(op string, args map[string]any, perform func() (any, error)) (any, error) {
	f.calls = append(f.calls, fakeCall{op, copyArgs(args)})
	write := isWrite(op, args)
	if f.intercept != nil {
		return f.intercept(op, args, write, func() (any, error) {
			r, err := perform()
			if err == nil && write {
				name := op
				if op == "session" {
					name = args["verb"].(string)
				}
				f.writes = append(f.writes, name)
			}
			return r, err
		})
	}
	if write && f.failBefore && f.faultAt == len(f.writes)+1 {
		f.faultAt = 0
		panic(fakeDeath{op})
	}
	var result any
	var err error
	if f.before != nil {
		err = f.before(op, args)
	}
	if err == nil {
		result, err = perform()
	}
	if f.wrap != nil {
		result, err = f.wrap(op, args, result, err)
	}
	if err != nil {
		return nil, err
	}
	if write {
		name := op
		if op == "session" {
			name = args["verb"].(string)
		}
		f.writes = append(f.writes, name)
		if f.after != nil {
			f.after(name)
		}
		if f.faultAt != 0 && f.faultAt == len(f.writes) {
			fault := f.fault
			f.faultAt = 0
			if fault == "death" {
				panic(fakeDeath{name})
			}
			return nil, Uncertain{Key: "api"}
		}
	}
	return result, nil
}

// expectDeath runs fn and reports whether it died at a fault.
func expectDeath(t *testing.T, fn func()) (died bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(fakeDeath); !ok {
				panic(r)
			}
			died = true
		}
	}()
	fn()
	return false
}

func fakePhase(raw string) Phase {
	switch {
	case raw == "InService":
		return Serving
	case raw == "EnteringStandby":
		return Parking
	case raw == "Standby":
		return Parked
	case raw == "Pending", raw == "PreInService", raw == "Pending:Proceed":
		return Returning
	case raw == "Pending:Wait":
		return ReturnHeld
	case strings.HasPrefix(raw, "Terminat"):
		return Leaving
	}
	return Unknown
}

func (f *fake) phaseOf(raw string) Phase {
	if f.phase != nil {
		return f.phase(raw)
	}
	return fakePhase(raw)
}

func (f *fake) view() GroupView {
	g := GroupView{
		Name: f.c.Group, ARN: f.c.GroupARN, Deployment: f.c.Deployment, Region: f.c.Region,
		Minimum: f.minimum, Desired: f.desired, Maximum: f.maximum,
		Members:      map[string]Member{},
		Template:     copyArgs(fakeTemplate),
		TargetGroups: append([]string(nil), f.c.TargetGroups...),
	}
	if f.pinned != nil {
		g.Template = copyArgs(f.pinned)
	}
	for _, iid := range f.order {
		if raw, ok := f.states[iid]; ok && raw != "Terminated" {
			g.Members[iid] = Member{Phase: f.phaseOf(raw), Raw: raw, Healthy: true}
		}
	}
	return g
}

// Group.

func (f *fake) Describe(ctx context.Context) (GroupView, error) {
	r, err := f.request("group", nil, func() (any, error) { return f.view(), nil })
	if err != nil {
		return GroupView{}, err
	}
	return r.(GroupView), nil
}

func (f *fake) Targets(ctx context.Context, arn string) (map[string]string, error) {
	r, err := f.request("targets", map[string]any{"arn": arn}, func() (any, error) {
		if f.targetReadyAt != nil && !f.now.Before(*f.targetReadyAt) {
			switch f.states[fakeIID] {
			case "InService", "PreInService", "Pending:Proceed":
				f.tg[fakeIID] = "healthy"
			}
		}
		out := map[string]string{}
		for iid, s := range f.tg {
			out[iid] = s
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return r.(map[string]string), nil
}

func (f *fake) Hook(ctx context.Context) (Hook, error) {
	r, err := f.request("hooks", nil, func() (any, error) {
		return Hook{Name: f.c.Hook, Timeout: f.hookTimeout, Default: "ABANDON",
			Transition: "autoscaling:EC2_INSTANCE_LAUNCHING"}, nil
	})
	if err != nil {
		return Hook{}, err
	}
	return r.(Hook), nil
}

func (f *fake) Online(ctx context.Context, iid string) (bool, error) {
	r, err := f.request("online", map[string]any{"iid": iid}, func() (any, error) {
		// The captured instance list names the boxes the fake runs.
		_, known := f.boxes[iid]
		return known && f.online, nil
	})
	if err != nil {
		return false, err
	}
	return r.(bool), nil
}

func (f *fake) Activities(ctx context.Context, iid string) ([]Activity, error) {
	r, err := f.request("activities", map[string]any{"iid": iid}, func() (any, error) {
		// The script Fake's activities all name the member.
		if iid != fakeIID {
			return []Activity{}, nil
		}
		return append([]Activity{}, f.activity...), nil
	})
	if err != nil {
		return nil, err
	}
	return r.([]Activity), nil
}

func (f *fake) Membership(ctx context.Context, iid string) (MemberRow, bool, error) {
	var found bool
	r, err := f.request("instance", map[string]any{"iid": iid}, func() (any, error) {
		raw, ok := f.states[iid]
		if !ok || raw == "Terminated" {
			return MemberRow{}, nil
		}
		found = true
		return MemberRow{IID: iid, Group: f.c.Group, Template: copyArgs(fakeTemplate), Raw: raw,
			Phase: fakePhase(raw), Healthy: true}, nil
	})
	if err != nil {
		return MemberRow{}, false, err
	}
	return r.(MemberRow), found, nil
}

func (f *fake) Instance(ctx context.Context, iid string) (InstanceState, error) {
	r, err := f.request("ec2_instance", map[string]any{"iid": iid}, func() (any, error) {
		state := f.ec2State
		if state == "" {
			state = "not-found"
		}
		return InstanceState{IID: iid, State: state, Describe: map[string]any{}}, nil
	})
	if err != nil {
		return InstanceState{}, err
	}
	return r.(InstanceState), nil
}

func (f *fake) TemplateRelease(ctx context.Context, tpl map[string]any) (string, error) {
	r, err := f.request("template_release", map[string]any{"template": tpl}, func() (any, error) {
		return f.templateRelease, nil
	})
	if err != nil {
		return "", err
	}
	return r.(string), nil
}

func (f *fake) TemplateData(ctx context.Context, tpl map[string]any) (map[string]any, error) {
	r, err := f.request("template_data", map[string]any{"template": tpl}, func() (any, error) {
		v, _ := tpl["Version"].(string)
		if d, ok := f.templateData[v]; ok {
			return d, nil
		}
		return map[string]any{"ImageId": "ami-0123", "InstanceType": "t4g.small"}, nil
	})
	if err != nil {
		return nil, err
	}
	return r.(map[string]any), nil
}

func (f *fake) SetMinimum(ctx context.Context, n int) (WriteResult, error) {
	r, err := f.request("minimum", map[string]any{"value": n}, func() (any, error) {
		f.minimum = n
		if f.desired < f.minimum {
			f.desired = f.minimum
		}
		return WriteResult{Response: map[string]any{}}, nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

func (f *fake) RaiseDesired(ctx context.Context, n int) (WriteResult, error) {
	r, err := f.request("desired", map[string]any{"value": n}, func() (any, error) {
		// The adapter's own H4 guard: this call only raises desired.
		if n < f.desired || n > f.maximum {
			return nil, Refusal{Key: "h4"}
		}
		f.desired = n
		return WriteResult{Response: map[string]any{}}, nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

func (f *fake) Park(ctx context.Context, iid string) (WriteResult, error) {
	r, err := f.request("enter", map[string]any{"iid": iid, "decrement": true}, func() (any, error) {
		if f.desired-1 < f.minimum {
			return nil, Uncertain{Key: "api"} // ValidationError: desired below minimum
		}
		id := fmt.Sprintf("enter-%d", len(f.activity))
		f.activity = append(f.activity, Activity{ID: id, Kind: "enter", Time: f.now.UnixMilli()})
		f.states[iid] = "Standby"
		f.tg[iid] = "unused"
		f.targetReadyAt = nil
		f.desired--
		return WriteResult{Activity: id}, nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

func (f *fake) Unpark(ctx context.Context, iid string) (WriteResult, error) {
	r, err := f.request("exit", map[string]any{"iid": iid}, func() (any, error) {
		f.exits++
		f.desired++
		f.tg[iid] = "initial"
		if f.hook {
			f.states[iid] = "Pending:Wait"
			f.targetReadyAt = nil
			f.deadline = f.now.Add(900 * time.Second)
		} else {
			f.states[iid] = "InService"
			ready := f.now.Add(f.targetWarmup)
			f.targetReadyAt = &ready
		}
		f.activity = append(f.activity, Activity{ID: "exit-1", Kind: "exit", Time: f.now.UnixMilli()})
		if f.lossAfterExit {
			f.admitted = false
		}
		return WriteResult{Activity: "exit-1"}, nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

// Terminate removes a parked member without decrement. With held set it
// is HeldFake's: queued outcomes first, then a terminate the group shows
// at once, whose departure and replacement follow in sleep.
func (f *fake) Terminate(ctx context.Context, iid string) (WriteResult, error) {
	r, err := f.request("terminate", map[string]any{"iid": iid, "decrement": false}, func() (any, error) {
		if f.states[iid] != "Standby" || f.desired != f.minimum {
			return nil, Refusal{Key: "h4"}
		}
		if f.held != nil {
			return f.heldTerminate(iid), nil
		}
		id := fmt.Sprintf("terminate-%d", len(f.activity))
		f.activity = append(f.activity, Activity{ID: id, Kind: "terminate", Status: "Successful", Time: f.now.UnixMilli()})
		f.states[iid] = "Terminated"
		delete(f.tg, iid)
		return WriteResult{Activity: id}, nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

// complete is the lifecycle completion the tool must never send (the
// script Fake's "complete"): it is not on Group, and only the CONTINUE and
// ABANDON mutants reach it.
func (f *fake) complete(iid, result string) (any, error) {
	return f.request("complete", map[string]any{"iid": iid, "hook": f.c.Hook, "result": result}, func() (any, error) {
		f.continues++
		f.states[iid] = "InService"
		f.tg[iid] = "initial"
		ready := f.now.Add(f.targetWarmup)
		f.targetReadyAt = &ready
		return map[string]any{}, nil
	})
}

// Caller.

func (f *fake) CallerIdentity(ctx context.Context) (string, string, error) {
	r, err := f.request("caller", nil, func() (any, error) { return f.userID, nil })
	if err != nil {
		return "", "", err
	}
	return r.(string), "arn:aws:iam::" + f.c.Account + ":user/operator", nil
}

// Box.

func (f *fake) Run(ctx context.Context, iid, verb string, a BoxArgs, onSession func(string)) (BoxResult, error) {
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
	r, err := f.request("session", args, func() (any, error) {
		if f.sessions != nil {
			for _, id := range f.sessions(iid, verb) {
				onSession(id)
			}
		}
		return f.session(iid, verb, a)
	})
	if err != nil {
		return BoxResult{}, err
	}
	n, err := normalize(r)
	if err != nil {
		return BoxResult{}, err
	}
	return BoxResult{Verb: verb, Value: n}, nil
}

func (f *fake) CancelSession(ctx context.Context, id string) error {
	_, err := f.request("terminate_session", map[string]any{"session_id": id}, func() (any, error) {
		if f.cancelSession != nil {
			return nil, f.cancelSession(id)
		}
		return map[string]any{}, nil
	})
	return err
}

// session is the script Fake's perform for op "session".
func (f *fake) session(iid, verb string, a BoxArgs) (any, error) {
	s, ok := f.boxes[iid]
	if !ok {
		return nil, Refusal{Key: "remote"}
	}
	if f.held != nil {
		if r, err, ok := f.heldSession(iid, verb, a); ok {
			return r, err
		}
	}
	switch verb {
	case "status":
		p := s["permit"].(map[string]any)
		if p["state"] == "present" {
			p["accepted"] = p["expires"].(int64) > f.now.Unix()
			p["consumed"] = f.used[[2]string{p["transaction"].(string), p["action"].(string)}]
		}
		return s, nil
	case "prepare":
		if f.prepareBad {
			return nil, Refusal{Key: "prepare"}
		}
		return map[string]any{"v": 1, "version": f.version, "previous_result": f.previousResult,
			"artifact_sha256": a.SHA256, "old_binary_sha256": oldSHA, "cache_state": "verified",
			"request_written": true, "config_check": "valid"}, nil
	case "permit":
		p := copyArgs(a.Permit)
		if f.states[fakeIID] != "Standby" || f.tg[fakeIID] != "unused" {
			f.violate("permit outside Standby: %v %v", f.states[fakeIID], f.tg[fakeIID])
			return nil, Refusal{Key: "permit"}
		}
		if f.desired != f.minimum || f.minimum != f.maximum-1 {
			f.violate("permit outside the held shape: %d %d %d", f.minimum, f.desired, f.maximum)
			return nil, Refusal{Key: "permit"}
		}
		if f.used[[2]string{fmt.Sprint(p["transaction"]), fmt.Sprint(p["action"])}] {
			f.violate("permit replays a consumed action: %v", p)
			return nil, Refusal{Key: "permit"}
		}
		f.permitBodies[iid] = p
		permit := liveStatus(f.t)["permit"].(map[string]any)
		for _, k := range []string{"transaction", "action", "expires"} {
			permit[k] = p[k]
		}
		permit["state"], permit["accepted"], permit["consumed"], permit["rollback_consumed"] = "present", true, false, false
		s["permit"] = permit
		return s, nil
	case "revoke":
		s["permit"] = liveStatus(f.t)["permit"]
		delete(f.permitBodies, iid)
		return map[string]any{}, nil
	case "apply", "rollback":
		p := s["permit"].(map[string]any)
		if p["action"] != verb || p["accepted"] != true || p["consumed"] != false || f.states[fakeIID] != "Standby" {
			f.violate("%s without an accepted, unconsumed permit in Standby: %v", verb, p)
			return nil, Refusal{Key: "permit"}
		}
		f.used[[2]string{p["transaction"].(string), verb}] = true
		body := f.permitBodies[iid]
		e := s["edge"].(map[string]any)
		if verb == "apply" {
			s["binary_sha256"] = body["new_sha256"]
			e["pid"] = int64(101)
		} else {
			s["binary_sha256"] = body["old_sha256"]
			e["pid"] = int64(102)
		}
		e["identity"], e["started_at"] = verb+"-process", stamp(f.now)
		f.now = f.now.Add(time.Second)
		if f.held != nil {
			// A restarted agent: a new incarnation that is not draining.
			f.held.incarnation = heldRestarted
			f.held.drainState = idleDrain(heldRestarted)
		}
		if f.outage {
			f.admitted = false
			h := s["health"].(map[string]any)
			h["state"], h["code"] = "unhealthy", int64(503)
		}
		return map[string]any{}, nil
	}
	f.violate("fake: unsupported box verb %q", verb)
	return nil, Refusal{Key: "remote"}
}

// Objects: the config bucket's edges files, published as the script
// Fake's get-object publishes them.

func (f *fake) Bucket(name string) release.Store { return fakeStore{f: f, bucket: name} }

// lockStore is the data bucket and its locks: the held fake's when set.
func (f *fake) lockStore() (string, map[string]any) {
	if f.held != nil {
		return f.held.dataBucket, f.held.locks
	}
	return f.dataBucket, f.locks
}

type fakeStore struct {
	release.Store // nil: only Get is modelled
	f             *fake
	bucket        string
}

// List is the config bucket's edges listing (the floor's edges_list):
// every box's edges file, members first, then fixed boxes, and one key the
// floor must skip.
func (s fakeStore) List(ctx context.Context, prefix string) ([]string, error) {
	f := s.f
	if bucket, _ := f.lockStore(); s.bucket == bucket {
		return s.lockList(prefix)
	}
	r, err := f.request("edges_list", map[string]any{"prefix": prefix}, func() (any, error) {
		if s.bucket != f.c.Bucket || prefix != "control/edges/" {
			return nil, Uncertain{Key: "api"}
		}
		var keys []string
		for _, iid := range sortedKeys(f.boxes) {
			ref := f.boxes[iid]["box_ref"].(string)
			if f.held != nil && f.held.departed[ref] {
				continue
			}
			keys = append(keys, "control/edges/"+ref+".json")
		}
		for _, ref := range sortedKeys(f.fixed) {
			keys = append(keys, "control/edges/"+ref+".json")
		}
		return append(keys, "control/edges/index/v1"), nil
	})
	if err != nil {
		return nil, err
	}
	return r.([]string), nil
}

func (s fakeStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	f := s.f
	if bucket, _ := f.lockStore(); s.bucket == bucket {
		return s.lockGet(key)
	}
	if channel, ok := strings.CutPrefix(key, "control/system/router/"); ok {
		channel = strings.TrimSuffix(channel, ".json")
		r, err := f.request("release_pointer", map[string]any{"channel": channel}, func() (any, error) {
			body, ok := f.pointers[channel]
			if s.bucket != f.c.Bucket || !ok {
				return nil, Uncertain{Key: "api"}
			}
			return body, nil
		})
		if err != nil {
			return nil, "", err
		}
		return r.([]byte), "etag", nil
	}
	ref := strings.TrimSuffix(strings.TrimPrefix(key, "control/edges/"), ".json")
	if fx, ok := f.fixed[ref]; ok && s.bucket == f.c.Bucket {
		r, err := f.request("edges", map[string]any{"box_ref": ref}, func() (any, error) {
			e := liveEdges(f.t, fakePBox)
			e["box"], e["box_id"], e["generation"] = ref, ref, stamp(f.now.Add(-fx.age))
			if fx.haTake != nil {
				e["ha_take"] = fx.haTake
			}
			if fx.haHandover != nil {
				e["ha_handover"] = fx.haHandover
			}
			return e, nil
		})
		if err != nil {
			return nil, "", err
		}
		if b, ok := r.([]byte); ok {
			return b, "etag", nil
		}
		b, err := json.Marshal(r)
		return b, "etag", err
	}
	r, err := f.request("edges", map[string]any{"box_ref": ref}, func() (any, error) {
		if s.bucket != f.c.Bucket || !strings.HasPrefix(key, "control/edges/") {
			return nil, os.ErrNotExist
		}
		if f.outage {
			return nil, Uncertain{Key: "api"}
		}
		var iid string
		for _, m := range sortedKeys(f.boxes) {
			if f.boxes[m]["box_ref"] == ref {
				iid = m
			}
		}
		if iid == "" {
			return nil, os.ErrNotExist
		}
		started, err := time.Parse(time.RFC3339Nano, f.edge(iid)["started_at"].(string))
		if err != nil {
			return nil, err
		}
		lag := 2 * time.Second
		if iid == fakeIID {
			lag = f.publicationLag
		}
		if !f.now.Before(started.Add(lag)) {
			f.published[iid] = started.Add(lag)
		}
		fixture := fakePBox
		if iid == fakeIID {
			fixture = fakeBox
		}
		e := liveEdges(f.t, fixture)
		e["box"], e["box_id"], e["generation"], e["admitted"] = ref, ref, stamp(f.published[iid]), f.admitted
		if f.haTake != nil {
			take, set := f.haTake[ref]
			if !set {
				take = int64(1)
			}
			if take != nil {
				e["ha_take"] = take
			}
		}
		if f.haHandover != nil {
			handover, set := f.haHandover[ref]
			if !set {
				handover = int64(1)
			}
			if handover != nil {
				e["ha_handover"] = handover
			}
		}
		if f.held != nil {
			if pools, ok := f.held.pools[ref]; ok {
				e["served_pools"] = pools
			}
			if f.held.edgesBody != nil {
				f.held.edgesBody(ref, e)
			}
		}
		return e, nil
	})
	if err != nil {
		return nil, "", err
	}
	if b, ok := r.([]byte); ok {
		return b, "etag", nil
	}
	b, err := json.Marshal(r)
	return b, "etag", err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ops lists the recorded operations' names.
func (f *fake) ops() []string {
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.Op
	}
	return out
}

// harness is the script tests' StandbyTests.setUp: a private state
// directory with the approved observation, a fake group of n members and
// an engine over both.
type harness struct {
	t     *testing.T
	f     *fake
	c     Config
	root  string
	state *State
	out   strings.Builder

	// Applied to every engine the harness makes (roll tests, the
	// simulation and the mutations).
	seams       seams
	classify    func(Facts) Decision
	afterEvent  func(kind string, row Row)
	beforeEvent func(kind string, data map[string]any)
	// objects, when set, replaces the fake's object store (the end to end
	// tests read MinIO or a directory store the fake publishes into).
	objects Objects
}

func newHarness(t *testing.T, n int) *harness {
	t.Helper()
	return newHarnessAt(t, stateRoot(t), n)
}

// newHarnessAt is newHarness with its state under root (the simulation
// gives each seed its own directory under one stateRoot).
func newHarnessAt(t *testing.T, root string, n int) *harness {
	t.Helper()
	return newHarnessWith(t, root, n, nil)
}

// newHarnessWith is newHarnessAt with the config changed by configure
// before the state opens, so the journals record the config the engine
// runs with.
func newHarnessWith(t *testing.T, root string, n int, configure func(c *Config)) *harness {
	t.Helper()
	f := newFake(t, n)
	// A deployment's data bucket and prefix, so a DR-4 roll can sweep the
	// locks (V13); configure may take them away again.
	prefix, bucket := "instances", f.dataBucket
	f.c.DataPrefix, f.c.DataBucket = &prefix, &bucket
	if configure != nil {
		configure(&f.c)
	}
	h := &harness{t: t, f: f, c: f.c, root: root}
	s, err := OpenState(h.root, h.c, false)
	if err != nil {
		t.Fatal(err)
	}
	h.state = s
	// Journal fsyncs cost milliseconds each on a disk; the roll tests and
	// the simulation write thousands of rows. Durability has its own
	// tests (journal_test.go, TestRollFsyncPrecedesProviderWrite).
	s.fsync = func(*os.File) error { return nil }
	h.withLock(func() {
		if err := s.Write(s.ObservationPath(), map[string]any{"v": 1, "group_arn": h.c.GroupARN,
			"hook": h.c.Hook, "template": copyArgs(fakeTemplate), "documented_no_hook": true}); err != nil {
			t.Fatal(err)
		}
	})
	return h
}

// engine is StandbyTests.engine: the fake's clock and sleep.
func (h *harness) engine() *Engine {
	e := NewEngine(h.c, h.f, h.f, h.state, h.f.clock, h.f.sleep, &h.out, "test operator")
	e.ConfigPath = "/etc/carlos-group/test.json"
	e.seams, e.classify, e.afterEvent, e.beforeEvent = h.seams, h.classify, h.afterEvent, h.beforeEvent
	if h.objects != nil {
		e.Objects = h.objects
	}
	return e
}

func (h *harness) withLock(fn func()) {
	h.t.Helper()
	unlock, err := h.state.Lock()
	if err != nil {
		h.t.Fatal(err)
	}
	defer unlock()
	fn()
}

// plan runs Plan under the lock.
func (h *harness) plan(iid, sha string) (ok bool, err error) {
	h.withLock(func() { ok, err = h.engine().Plan(context.Background(), iid, sha) })
	return ok, err
}

// planLog opens the one plan log read-only.
func (h *harness) planLog() *Journal {
	h.t.Helper()
	paths, err := filepath.Glob(filepath.Join(h.state.Directory(), "plan-*.log"))
	if err != nil || len(paths) != 1 {
		h.t.Fatalf("plan logs = %v (%v), want one", paths, err)
	}
	j, err := openJournal(paths[0], os.Geteuid(), false, true)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { j.Close() })
	return j
}

// The planned handovers' fake: held-floor-sha-map's HeldFake
// (scripts/region_group_held_test.py). The member's agent drains, fences
// and stops its edge; the data bucket holds the region's host locks; a
// terminate leaves the group after 30 s, its edges file after
// departureDelay, and a replacement launches when fewer members serve than
// desired.

const replacementIID = "i-0bbbbbbbbbbbbbbbb"

var (
	heldIncarnation = strings.Repeat("1", 32)
	heldRestarted   = strings.Repeat("2", 32)
)

// termOutcome is one queued terminate's provider answer: an activity with
// status listed at once (none when lagging), which settles after after
// (0: never) into a group showing the member terminating.
type termOutcome struct {
	status  string
	after   time.Duration
	lagging bool
}

type termSettle struct {
	at time.Time
	id string // the activity that turns Successful; "" lists none
}

type heldFake struct {
	dataBucket     string
	locks          map[string]any // host: its lock.json body; nil is no lock
	drainMode      string         // ok, fail, refused, uncertain, remote-timeout, drop-once, drop-running, drop-done
	drainCalls     int
	afterDrain     func()
	reportEdit     func(report map[string]any) // changes the drain's report before it is printed
	incarnation    string
	drainState     map[string]any
	statusDrain    func(map[string]any) map[string]any // what status reports of the drain (nil: the truth)
	fence          string                              // the fence's transaction; "" when absent
	edgeStops      bool
	edgeStopAnswer map[string]any // what a refused stop reports (nil: MainPID 4242, active)
	h4             []string
	departureDelay time.Duration
	terminatedAt   time.Time
	departureAt    time.Time
	departed       map[string]bool
	launchDelay    time.Duration
	launchedAt     time.Time
	pools          map[string]any // box ref: served_pools (absent: the fixture's)
	enteringPolls  int
	cancel         string // "" succeeds, "refused", or "status-disagrees"
	starts         []bool
	outcomes       []termOutcome
	settles        []termSettle
	edgesBody      func(ref string, body map[string]any)
	// drainAtStop and incarnationAtStop are the agent's drain and
	// incarnation when the edge stopped (the drain socket goes with it):
	// what the depart simulation's terminate audit reads.
	drainAtStop       map[string]any
	incarnationAtStop string
}

func idleDrain(incarnation string) map[string]any {
	return map[string]any{"state": "known", "incarnation": incarnation, "transaction": nil, "step": nil,
		"result": "none", "error": nil}
}

func moveDrain(incarnation, tx, result string) map[string]any {
	return map[string]any{"state": "known", "incarnation": incarnation, "transaction": tx, "step": "move",
		"result": result, "error": nil}
}

// heldMarker and heldLock are the Python test's marker and held_lock.
func heldMarker(box string) map[string]any {
	return map[string]any{"generation": int64(3), "expires_at": "1970-01-01T00:00:00Z",
		"owner":          "released/v1;ref=" + box,
		"carlos_release": map[string]any{"box": box, "lifetime": "l1", "clean": true}}
}

func heldLock(ref, iid string) map[string]any {
	return map[string]any{"generation": int64(4), "expires_at": "2030-01-01T00:00:00Z",
		"owner": fmt.Sprintf("box/v1;ref=%s;iid=%s;pid=7;ha=1", ref, iid)}
}

// newHeldFake is HeldFake.__init__ over f.
func newHeldFake(f *fake) *heldFake {
	return &heldFake{
		dataBucket: "example-bucket",
		locks: map[string]any{"shop": heldMarker(ref(fakePeer)), "blog": heldLock(ref(fakePeer), fakePeer),
			"idle": nil},
		drainMode: "ok", incarnation: heldIncarnation, drainState: idleDrain(heldIncarnation),
		edgeStops: true, departureDelay: 120 * time.Second, departed: map[string]bool{},
		launchDelay: 60 * time.Second, pools: map[string]any{},
	}
}

// tenantStart is the agent's start gate: refused while a fence is present.
func (h *heldFake) tenantStart() bool {
	allowed := h.fence == ""
	h.starts = append(h.starts, allowed)
	return allowed
}

// restartAgent is a restarted edge: a new process and incarnation, not
// draining.
func (f *fake) restartAgent() {
	s := f.boxes[fakeIID]
	e := s["edge"].(map[string]any)
	pid, _ := e["pid"].(int64)
	if pid == 0 {
		pid = 299
	}
	e["state"], e["pid"], e["identity"] = "known", pid+1, fmt.Sprintf("restarted-%d", len(f.held.starts))
	e["started_at"] = stamp(f.now)
	s["health"] = map[string]any{"state": "healthy", "code": int64(200), "error": nil}
	f.held.incarnation = heldRestarted
	f.held.drainState = idleDrain(heldRestarted)
}

func (f *fake) addMember(iid, state string) {
	f.states[iid] = state
	f.tg[iid] = "initial"
	if state == "InService" {
		f.tg[iid] = "healthy"
	}
	f.boxes[iid] = f.box(iid)
	f.published[iid] = f.now.Add(-5 * time.Second)
	f.order = append(f.order, iid)
}

// heldTerminating is the provider acting on a received terminate.
func (f *fake) heldTerminating() {
	f.states[fakeIID] = "Terminating"
	delete(f.tg, fakeIID)
	f.held.terminatedAt = f.now
	f.held.departureAt = f.now.Add(f.held.departureDelay)
}

func (f *fake) heldTerminate(iid string) WriteResult {
	h := f.held
	if len(h.outcomes) > 0 {
		o := h.outcomes[0]
		h.outcomes = h.outcomes[1:]
		if o.lagging {
			// Accepted, but the activity and the group lag for 20 s.
			h.settles = append(h.settles, termSettle{at: f.now.Add(20 * time.Second)})
			return WriteResult{Activity: "terminate-lagging"}
		}
		id := fmt.Sprintf("terminate-%d", len(f.activity))
		f.activity = append(f.activity, Activity{ID: id, Kind: "terminate", Status: o.status, Time: f.now.UnixMilli()})
		if o.after > 0 {
			h.settles = append(h.settles, termSettle{at: f.now.Add(o.after), id: id})
		}
		return WriteResult{Activity: id}
	}
	f.heldTerminating()
	return WriteResult{Activity: fmt.Sprintf("terminate-ok-%d", len(f.activity))}
}

// terminateDecrement is the H4 mutant's terminate: with decrement, which
// lowers desired, and the provider punishes it by terminating a peer.
func (f *fake) terminateDecrement(iid string) (WriteResult, error) {
	r, err := f.request("terminate", map[string]any{"iid": iid, "decrement": true}, func() (any, error) {
		f.held.h4 = append(f.held.h4, "terminate with decrement")
		f.states[fakePeer] = "Terminated"
		delete(f.tg, fakePeer)
		f.desired--
		return f.heldTerminate(iid), nil
	})
	if err != nil {
		return WriteResult{}, err
	}
	return r.(WriteResult), nil
}

// settleTerminates is the provider catching up with every terminate it
// received (the simulation's operator fixing the provider).
func (f *fake) settleTerminates() {
	for i := range f.held.settles {
		f.held.settles[i].at = f.now
	}
	f.heldSleep()
}

func (f *fake) heldSleep() {
	h := f.held
	if f.states[fakeIID] == "EnteringStandby" {
		h.enteringPolls--
		if h.enteringPolls <= 0 {
			f.states[fakeIID], f.tg[fakeIID] = "Standby", "unused"
		}
	}
	var later []termSettle
	for _, st := range h.settles {
		if f.now.Before(st.at) {
			later = append(later, st)
			continue
		}
		for i := range f.activity {
			if st.id != "" && f.activity[i].ID == st.id {
				f.activity[i].Status = "Successful"
			}
		}
		if f.states[fakeIID] == "Standby" {
			f.heldTerminating()
		}
	}
	h.settles = later
	if !h.terminatedAt.IsZero() && !f.now.Before(h.terminatedAt.Add(30*time.Second)) {
		f.states[fakeIID] = "Terminated"
	}
	if !h.departureAt.IsZero() && !f.now.Before(h.departureAt) {
		h.departed[ref(fakeIID)] = true
	}
	serving := 0
	for _, st := range f.states {
		if st == "InService" || st == "Pending" || st == "PreInService" {
			serving++
		}
	}
	if _, ok := f.states[replacementIID]; !ok && serving < f.desired {
		f.addMember(replacementIID, "Pending")
		f.edge(replacementIID)["started_at"] = stamp(f.now)
		f.published[replacementIID] = f.now.Add(2 * time.Second)
		h.launchedAt = f.now
	}
	if f.states[replacementIID] == "Pending" && !f.now.Before(h.launchedAt.Add(h.launchDelay)) {
		f.states[replacementIID] = "InService"
	}
	if f.states[replacementIID] == "InService" && !f.now.Before(h.launchedAt.Add(h.launchDelay+20*time.Second)) {
		f.tg[replacementIID] = "healthy"
	}
}

// heldSession is HeldFake.session: the drain verbs, and status with the
// fence and drain sections. ok is false for the verbs the roll fake runs.
func (f *fake) heldSession(iid, verb string, a BoxArgs) (r any, err error, ok bool) {
	h := f.held
	s := f.boxes[iid]
	mine := iid == fakeIID
	if verb == "status" {
		fence := map[string]any{"state": "absent", "transaction": nil, "error": nil}
		drain := idleDrain(strings.Repeat("9", 32))
		if mine {
			if h.fence != "" {
				fence = map[string]any{"state": "present", "transaction": h.fence, "error": nil}
			}
			drain = copyArgs(h.drainState)
			if h.statusDrain != nil {
				drain = h.statusDrain(drain)
			}
		}
		s["fence"], s["drain"] = fence, drain
		return nil, nil, false
	}
	switch verb {
	case "drain", "drain-cancel", "fence-clear", "edge-stop":
	default:
		return nil, nil, false
	}
	if !mine {
		f.violate("%s on another member %s", verb, iid)
		return nil, Refusal{Key: "remote"}, true
	}
	tx := a.Transaction
	status := func() (any, error, bool) {
		r, err := f.session(iid, "status", BoxArgs{})
		return r, err, true
	}
	switch verb {
	case "drain":
		if f.states[fakeIID] != "Standby" || f.tg[fakeIID] != "unused" || f.desired != f.minimum ||
			f.minimum != f.maximum-1 {
			f.violate("drain outside Standby: %v %v %d %d %d", f.states[fakeIID], f.tg[fakeIID],
				f.minimum, f.desired, f.maximum)
			return nil, Refusal{Key: "remote"}, true
		}
		switch h.drainMode {
		case "uncertain":
			return nil, Uncertain{Key: "remote"}, true
		case "refused":
			// The verb refused before any report (a fence of another
			// transaction, say).
			h.drainCalls++
			return map[string]any{"exit": int64(1), "report": nil}, nil, true
		case "remote-timeout":
			if h.drainCalls == 0 {
				// The remote bound killed the verb (exit 124); the move goes on.
				h.drainCalls = 1
				h.fence = tx
				h.drainState = moveDrain(h.incarnation, tx, "running")
				return nil, Uncertain{Key: "remote", Timeout: true}, true
			}
		}
		h.drainCalls++
		switch h.drainMode {
		case "drop-once", "drop-running", "drop-done":
			// The session drops; the agent's move step goes on.
			h.fence = tx
			result := "running"
			if h.drainMode == "drop-done" {
				result = "ok"
			}
			h.drainState = moveDrain(h.incarnation, tx, result)
			if h.drainMode != "drop-once" || h.drainCalls == 1 {
				return nil, Uncertain{Key: "remote"}, true
			}
		}
		okDrain := h.drainMode == "ok" || h.drainMode == "drop-once" || h.drainMode == "remote-timeout"
		if h.fence != "" && h.fence != tx {
			f.violate("drain under another transaction's fence %s", h.fence)
		}
		h.fence = tx
		result, exit, reasons := "ok", int64(0), []any{}
		if !okDrain {
			result, exit, reasons = "failed", 1, []any{"the connections did not drain"}
		}
		h.drainState = moveDrain(h.incarnation, tx, result)
		report := map[string]any{"v": int64(1), "transaction": tx, "incarnation": h.incarnation, "step": "move",
			"result": result, "reasons": reasons, "fence": tx,
			"moved":    []any{map[string]any{"host": "blog", "holder": ref(fakePeer), "gen": int64(4), "confirmed": "take"}},
			"released": []any{}, "unclean": []any{}, "left": []any{},
			"holds":                       map[string]any{"longest_ms": int64(1500), "todays_answer": int64(0), "refused_at_once": int64(0)},
			"connections_closed_at_bound": int64(0)}
		if h.afterDrain != nil {
			h.afterDrain()
		}
		if h.reportEdit != nil {
			h.reportEdit(report)
		}
		return map[string]any{"exit": exit, "report": report}, nil, true
	case "drain-cancel":
		if h.cancel == "refused" {
			return map[string]any{"exit": int64(1),
				"detail": "group-maintenance: the edge runs but its drain socket does not answer; the fence stays"}, nil, true
		}
		if h.fence != "" && h.fence != tx {
			f.violate("drain-cancel of another transaction's fence %s", h.fence)
		}
		if h.cancel != "status-disagrees" {
			h.fence = ""
		}
		h.drainState = idleDrain(h.incarnation)
		h.statusDrain = nil
		return status()
	case "fence-clear":
		if h.fence != "" && h.fence != tx {
			f.violate("fence-clear of another transaction's fence %s", h.fence)
		}
		h.fence = ""
		return status()
	}
	// edge-stop
	if !h.edgeStops {
		if h.edgeStopAnswer != nil {
			return copyArgs(h.edgeStopAnswer), nil, true
		}
		return map[string]any{"main_pid": int64(4242), "active_state": "active"}, nil, true
	}
	if h.drainState["state"] == "known" {
		h.drainAtStop, h.incarnationAtStop = copyArgs(h.drainState), h.incarnation
	}
	e := s["edge"].(map[string]any)
	e["state"], e["pid"], e["identity"] = "unknown", nil, nil
	s["health"] = map[string]any{"state": "unhealthy", "code": nil, "error": nil}
	// The drain socket went with the agent.
	h.drainState = map[string]any{"state": "unknown", "incarnation": nil, "transaction": nil, "step": nil,
		"result": nil, "error": "dial"}
	return map[string]any{"main_pid": int64(0), "active_state": "inactive"}, nil, true
}

// The data bucket: the region's host locks, as HeldFake's list-objects-v2
// (a delimiter listing of hosts, then an exact-key listing per lock) and
// get-object answer them.

func (s fakeStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	f := s.f
	r, err := f.request("lock_hosts", map[string]any{"bucket": s.bucket, "prefix": prefix}, func() (any, error) {
		bucket, locks := f.lockStore()
		if s.bucket != bucket || prefix != "instances/" {
			f.violate("lock listing of %s/%s", s.bucket, prefix)
			return nil, Uncertain{Key: "api"}
		}
		var out []string
		for _, host := range sortedKeys(locks) {
			out = append(out, "instances/"+host+"/")
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return r.([]string), nil
}

func lockHost(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "instances/")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(rest, "/lock.json")
}

func (s fakeStore) lockList(prefix string) ([]string, error) {
	f := s.f
	r, err := f.request("lock_list", map[string]any{"key": prefix}, func() (any, error) {
		host, ok := lockHost(prefix)
		if !ok {
			f.violate("lock key listing of %s", prefix)
			return nil, Uncertain{Key: "api"}
		}
		if _, locks := f.lockStore(); locks[host] == nil {
			return []string{}, nil
		}
		return []string{prefix}, nil
	})
	if err != nil {
		return nil, err
	}
	return r.([]string), nil
}

func (s fakeStore) lockGet(key string) ([]byte, string, error) {
	f := s.f
	r, err := f.request("lock_get", map[string]any{"key": key}, func() (any, error) {
		_, locks := f.lockStore()
		host, ok := lockHost(key)
		if !ok || locks[host] == nil {
			return nil, os.ErrNotExist
		}
		return json.Marshal(locks[host])
	})
	if err != nil {
		return nil, "", err
	}
	return r.([]byte), "etag", nil
}
