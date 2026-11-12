package host

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
)

// asAgentEuid runs the rest of the test as an agent with effective uid
// euid (agentEuid), whatever user runs the test.
func asAgentEuid(t *testing.T, euid int) {
	t.Helper()
	was := agentEuid
	agentEuid = func() int { return euid }
	t.Cleanup(func() { agentEuid = was })
}

type offEC2 struct{}

func (offEC2) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no IMDS here")
}

// TestAgentWritesSelfRefEqualToLeaseRef: the reference the agent writes
// for the nightly drill is the one its lease locks name, which is the
// label its metrics publish under, on a fixed box and on a group box.
func TestAgentWritesSelfRefEqualToLeaseRef(t *testing.T) {
	asAgentEuid(t, 1000)
	quick := func(int) time.Duration { return time.Millisecond }
	const account, instance = "123456789012", "i-0a61f580df1acfa65"
	for name, group := range map[string]bool{"fixed": false, "group": true} {
		t.Run(name, func(t *testing.T) {
			withGroupIdentity(t, account, instance, nil)
			dir := t.TempDir()
			env := map[string]string{"CARLOS_DATA_DIR": dir}
			if group {
				env[hostenv.BoxReference] = hostenv.GroupReference
			}
			getenv := groupEnv(env)
			// RunAgent's identity: a group box's reference from its boot
			// evidence, any other box's from haSelfNow.
			identity := func() hafresh.Self {
				if group {
					return hafresh.Self{Ref: groupReferenceOf(account, instance), IID: instance}
				}
				return haSelfNow(getenv, &http.Client{Transport: offEC2{}})
			}
			ran := false
			agentEntry(getenv, resolveGroupBoxReference, quick, func(string, ...any) {}, identity, func() { ran = true })
			if !ran {
				t.Fatal("the agent did not start")
			}
			got, err := boxself.ReadFresh(dir, time.Now(), 15*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			leaseRef := lease.CurrentSelf().Ref
			if got.Ref != leaseRef || got.Ref != metricsBoxLabel(getenv, readMachineID()) || got.Group != group {
				t.Fatalf("self file %+v; lease ref %q, metrics label %q, group %v", got, leaseRef, metricsBoxLabel(getenv, readMachineID()), group)
			}
		})
	}
}

// TestAgentFailedSelfRefLeavesNoIdentity: when the agent cannot record
// its reference, an earlier box's record does not survive for the drill
// to publish under.
func TestAgentFailedSelfRefLeavesNoIdentity(t *testing.T) {
	asAgentEuid(t, 1000)
	dir := t.TempDir()
	if err := boxself.Write(dir, boxself.Self{Ref: "g-0123456789abcdef0123", Group: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	logf := func(f string, args ...any) { lines = append(lines, fmt.Sprintf(f, args...)) }
	// An identity with no reference: the write is refused.
	lease.SetSelf(hafresh.Self{})
	agentEntry(groupEnv(map[string]string{"CARLOS_DATA_DIR": dir}), resolveGroupBoxReference, nil, logf, func() hafresh.Self { return hafresh.Self{} }, func() {})
	if s, err := boxself.Read(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after a failed write Read = %+v, %v; want os.ErrNotExist", s, err)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "restore drill") }) {
		t.Fatalf("the failure was not logged: %q", lines)
	}
}

// TestAgentRewritesSelfRefUntilItStops: the record is rewritten on every
// tick while the agent runs, so it stays fresh, and no longer once run
// returns.
func TestAgentRewritesSelfRefUntilItStops(t *testing.T) {
	asAgentEuid(t, 1000)
	was := boxSelfEvery
	boxSelfEvery = 10 * time.Millisecond
	t.Cleanup(func() { boxSelfEvery = was })
	dir := t.TempDir()
	at := func() time.Time {
		s, err := boxself.Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s.At
	}
	agentEntry(groupEnv(map[string]string{"CARLOS_DATA_DIR": dir}), resolveGroupBoxReference, nil, func(string, ...any) {},
		func() hafresh.Self { return hafresh.Self{Ref: "jolly-otter"} }, func() {
			first := at()
			deadline := time.Now().Add(5 * time.Second)
			for !at().After(first) {
				if time.Now().After(deadline) {
					t.Fatal("the record was not rewritten")
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	last := at()
	time.Sleep(50 * time.Millisecond)
	if !at().Equal(last) {
		t.Fatal("the record was rewritten after the agent stopped")
	}
}

func TestComputeAssignment(t *testing.T) {
	now := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	serving := func(refs ...string) []boxchoice.Candidate {
		var out []boxchoice.Candidate
		for _, r := range refs {
			out = append(out, boxchoice.Candidate{BoxID: r})
		}
		return out
	}
	snaps := map[string]boxchoice.WakeSnapshot{
		"two.example.com":      {Usable: true, Serving: serving("g-a", "g-b")},
		"one.example.com":      {Usable: true, Serving: serving("g-b")},
		"unusable.example.com": {Usable: false, Serving: serving("g-a")},
		"empty.example.com":    {Usable: true},
		"fixed.example.com":    {Usable: true, Serving: serving("g-a")},
	}
	var asked []string
	view := func(rt registry.Route) boxchoice.WakeSnapshot {
		asked = append(asked, rt.Host)
		return snaps[rt.Host]
	}
	routes := []registry.Route{
		{Host: "two.example.com", HA: true}, {Host: "one.example.com", HA: true},
		{Host: "unusable.example.com", HA: true}, {Host: "empty.example.com", HA: true},
		{Host: "fixed.example.com"},
	}
	got := computeAssignment(routes, view, now)
	win, _ := boxchoice.HRW("two.example.com", []string{"g-a", "g-b"})
	want := boxself.Assignment{At: now, Hosts: map[string]string{"two.example.com": win, "one.example.com": "g-b"}, Unknown: []string{"empty.example.com", "unusable.example.com"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("assignment %+v, want %+v", got, want)
	}
	if slices.Contains(asked, "fixed.example.com") {
		t.Fatal("asked the view about a route that is not HA")
	}
	if got := computeAssignment(nil, view, now); got.Hosts == nil || len(got.Hosts) != 0 || len(got.Unknown) != 0 {
		t.Fatalf("no routes: %+v", got)
	}
}

// TestAgentUsesOneDutyView: the view the HA duties read and the one the
// drill assignment reads are one value, so the two never judge a host's
// serving boxes differently; only a group box runs the assignment.
func TestAgentUsesOneDutyView(t *testing.T) {
	calls := 0
	view := func(registry.Route) boxchoice.WakeSnapshot {
		calls++
		return boxchoice.WakeSnapshot{Self: "g-a", Usable: true}
	}
	for _, tc := range []struct {
		name            string
		duties, group   bool
		wantSet, wantAs bool
	}{
		{"group box", true, true, true, true},
		{"fixed box", true, false, true, false},
		{"group box without hibernation", false, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var set, assigned func(registry.Route) boxchoice.WakeSnapshot
			var setter func(func(registry.Route) boxchoice.WakeSnapshot)
			if tc.duties {
				setter = func(v func(registry.Route) boxchoice.WakeSnapshot) { set = v }
			}
			armDutyView(view, setter, tc.group, func(v func(registry.Route) boxchoice.WakeSnapshot) { assigned = v })
			if (set != nil) != tc.wantSet || (assigned != nil) != tc.wantAs {
				t.Fatalf("duties got a view: %v, assignment got one: %v", set != nil, assigned != nil)
			}
			for _, v := range []func(registry.Route) boxchoice.WakeSnapshot{set, assigned} {
				if v == nil {
					continue
				}
				before := calls
				if s := v(registry.Route{Host: "shop.example.com", HA: true}); s.Self != "g-a" || calls != before+1 {
					t.Fatalf("a different view: %+v, calls %d -> %d", s, before, calls)
				}
			}
		})
	}
}

// TestAssignmentLoopWritesUntilStopped: the loop writes at once and on
// every tick, from the routes and view it was given, and stops with its
// context.
func TestAssignmentLoopWritesUntilStopped(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time)
	listed := make(chan struct{}, 8)
	list := func() ([]registry.Route, error) {
		listed <- struct{}{}
		return []registry.Route{{Host: "shop.example.com", HA: true}}, nil
	}
	view := func(registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Serving: []boxchoice.Candidate{{BoxID: "g-a"}}}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runVerifyAssign(ctx, list, view, dir, ticks, func() time.Time { return time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC) }, func(string, ...any) {})
	}()
	<-listed
	ticks <- time.Time{}
	<-listed
	cancel()
	<-done
	a, err := boxself.ReadAssignment(dir)
	if err != nil || a.Hosts["shop.example.com"] != "g-a" {
		t.Fatalf("assignment %+v, %v", a, err)
	}
	// A failed listing is logged and leaves the last assignment in place.
	stopped, stop := context.WithCancel(context.Background())
	stop()
	var logged []string
	failing := func() ([]registry.Route, error) { return nil, errors.New("registry busy") }
	runVerifyAssign(stopped, failing, view, dir, ticks, time.Now, func(f string, args ...any) { logged = append(logged, fmt.Sprintf(f, args...)) })
	if len(logged) != 1 || !strings.Contains(logged[0], "registry busy") {
		t.Fatalf("logged %q", logged)
	}
	if b, err := boxself.ReadAssignment(dir); err != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("assignment after a failed listing %+v, %v; want %+v", b, err, a)
	}
}

// TestRootAgentLeavesTheDrillRecordsAlone: a root-run agent neither
// writes self.json or verify-assign.json nor reads verify.json (ls284):
// agentEntry starts the agent without touching <data>/monitor, the
// assignment loop returns before listing anything, and the verify watch
// never works out its path or calls ReadVerify.
func TestRootAgentLeavesTheDrillRecordsAlone(t *testing.T) {
	asAgentEuid(t, 0)
	dir := t.TempDir()
	var lines []string
	logf := func(f string, args ...any) { lines = append(lines, fmt.Sprintf(f, args...)) }
	ran := false
	agentEntry(groupEnv(map[string]string{"CARLOS_DATA_DIR": dir}), resolveGroupBoxReference, nil, logf,
		func() hafresh.Self { return hafresh.Self{Ref: "jolly-otter"} }, func() { ran = true })
	if !ran {
		t.Fatal("the agent did not start")
	}
	if _, err := os.Lstat(filepath.Join(dir, "monitor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a root-run agent touched <data>/monitor: %v", err)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "runs as root") }) {
		t.Fatalf("the refusal was not logged: %q", lines)
	}

	listed := 0
	list := func() ([]registry.Route, error) {
		listed++
		return []registry.Route{{Host: "shop.example.com", HA: true}}, nil
	}
	view := func(registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Serving: []boxchoice.Candidate{{BoxID: "g-a"}}}
	}
	verifyAssignLoop(context.Background(), list, view, dir, logf)
	if _, err := boxself.ReadAssignment(dir); !errors.Is(err, os.ErrNotExist) || listed != 0 {
		t.Fatalf("a root-run agent's assignment loop listed %d times and left %v", listed, err)
	}

	reads := 0
	wasRead := readVerify
	readVerify = func(string, time.Time) (*metrics.VerifyReading, error) { reads++; return nil, nil }
	t.Cleanup(func() { readVerify = wasRead })
	w := newVerifyWatch(0, func() string { t.Fatal("a root-run agent worked out the verify path"); return "" })
	if v := w.read(time.Now()); v != nil || reads != 0 {
		t.Fatalf("a root-run agent's verify watch read %d times, got %+v", reads, v)
	}
	// The carlos user's agent reads it.
	if newVerifyWatch(1000, func() string { return dbverify.LocalPath(dir) }).read(time.Now()); reads != 1 {
		t.Fatalf("a non-root agent's verify watch read %d times, want 1", reads)
	}
}
