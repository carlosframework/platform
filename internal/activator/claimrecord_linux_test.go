//go:build linux

package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The claimed (CARLOS_HOST_CLAIM) path records its build before every exec
// (settings spec §4.2, settings plan 4 Task 5d). These tests launch through
// the root launch fixture (newRootLaunchFixture), so startAdmitted's
// beforeStart really runs inside RoleLaunch.Start, immediately before root's
// Launch: f.root.launches is the exec count.

// claimedBuildOf is the staged identity of the fixture's executable, as one
// resolution of the live link names it.
func claimedBuildOf(t *testing.T, f *rootLaunchFixture, ver string) release.StagedIdentity {
	t.Helper()
	raw, err := os.ReadFile(f.exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return release.StagedIdentity{Version: ver, StagedPath: f.exe, Digest: hex.EncodeToString(sum[:])}
}

// rootLaunched is s launching through f: the launcher, its attempt and its
// command, the staged identity the snapshot hashed (v1) and the version it
// read (v1).
func rootLaunched(t *testing.T, f *rootLaunchFixture, s ClaimStart) ClaimStart {
	t.Helper()
	s.RoleLauncher, s.PrepareLaunch = &f.launch, nil
	s.CurrentAttempt = func() hostclaim.WakeRetryAttempt { return f.attempt }
	s.Build = f.build
	s.Staged, s.Version = claimedBuildOf(t, f, "v1"), "v1"
	if s.OpenProbe != nil {
		// A probe's window opens at the start the journal was offered.
		s.OpenProbe = func(_ context.Context, at time.Time) (time.Time, error) { return at, nil }
	}
	return s
}

// launchedChild grants a launch on a real child process (sleep), so a start
// that root granted can be stopped and its exit watched; the child is
// killed when the test ends.
func launchedChild(t *testing.T) func(hostbox.RoleLaunchRequest) (hostbox.RoleLaunchGrant, error) {
	return func(q hostbox.RoleLaunchRequest) (hostbox.RoleLaunchGrant, error) {
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			return hostbox.RoleLaunchGrant{}, err
		}
		t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
		start, err := roleProcessStart(child.Process.Pid)
		if err != nil {
			return hostbox.RoleLaunchGrant{}, err
		}
		return hostbox.RoleLaunchGrant{ReservationID: q.Reservation.ID, Unit: "carlos-instance@tenant.test.service", UnitInvocationID: "unit-1", PID: child.Process.Pid, ProcessStart: start,
			Group: hostbox.LaunchGroup{RelativePath: q.Reservation.Group.RelativePath, Device: 3, Inode: 4, InvocationID: "unit-1"}}, nil
	}
}

// claimedRecord is a claims-on Service whose Prepare hands startAdmitted a
// start launching through the root fixture.
type claimedRecord struct {
	a        *Service
	f        *rootLaunchFixture
	obs      hostclaim.Observed
	log      *execLog
	mu       sync.Mutex
	reserved int
	failed   int
	restored int
}

func newClaimedRecord(t *testing.T, mutate func(*ClaimStart)) *claimedRecord {
	t.Helper()
	f := newRootLaunchFixture(t)
	c := &claimedRecord{f: f, obs: claimedObs("tenant.test")}
	c.log = &execLog{spawns: func() int { f.root.mu.Lock(); defer f.root.mu.Unlock(); return len(f.root.launches) }}
	work, _ := (hostwrite.Config{}).Select(t.Context(), c.obs.Host, "spawn")
	c.a = &Service{cfg: Config{HostWrites: hostwrite.Config{Enabled: true}, Claims: &ClaimRuntime{Box: "box", Bucket: "data",
		Read: func(context.Context, string) (hostclaim.Observed, error) { return c.obs, nil },
		Prepare: func(context.Context, registry.Route, hostclaim.Observed, startPolicy) (ClaimStart, error) {
			s := rootLaunched(t, f, claimedStartFor(c.obs, work, "v1"))
			s.Reserve = func(context.Context, int) error { c.mu.Lock(); c.reserved++; c.mu.Unlock(); return nil }
			s.Failed = func(context.Context, int) error { c.mu.Lock(); c.failed++; c.mu.Unlock(); return nil }
			s.Restore = func(context.Context) error { c.mu.Lock(); c.restored++; c.mu.Unlock(); return nil }
			s.Replicate = func(context.Context, string) (Rep, error) { return &fakeRep{}, nil }
			if mutate != nil {
				mutate(&s)
			}
			return s, nil
		}}}}
	c.a.BeforeExec = c.log.hook
	return c
}

func (c *claimedRecord) counts() (reserved, failed, restored, launches int) {
	c.mu.Lock()
	reserved, failed, restored = c.reserved, c.failed, c.restored
	c.mu.Unlock()
	c.f.root.mu.Lock()
	defer c.f.root.mu.Unlock()
	return reserved, failed, restored, len(c.f.root.launches)
}

func (c *claimedRecord) start(t *testing.T, e *actEntry, maxStarts int) error {
	t.Helper()
	return c.a.startAdmitted(t.Context(), e, c.obs, startPolicy{MaxStarts: maxStarts, Window: 30 * time.Second})
}

// One record of the claimed build, at the claim holder's Location in the
// claim actor's bucket, before each exec. A start that failed for any other
// reason is retried, and the retry is a new exec: it records again.
func TestAClaimedStartRecordsBeforeEachExec(t *testing.T) {
	t.Parallel()
	c := newClaimedRecord(t, nil)
	launches := 0
	granted := launchedChild(t)
	c.f.root.grant = func(q hostbox.RoleLaunchRequest) (hostbox.RoleLaunchGrant, error) {
		if launches++; launches == 1 {
			return hostbox.RoleLaunchGrant{}, errors.New("connection reset")
		}
		return granted(q)
	}
	e := &actEntry{host: c.obs.Host}
	if err := c.start(t, e, 2); err != nil {
		t.Fatalf("startAdmitted = %v", err)
	}
	calls, at, locs := c.log.seen()
	if !slices.Equal(calls, []string{"tenant.test@v1", "tenant.test@v1"}) || !slices.Equal(at, []int{0, 1}) {
		t.Fatalf("records %v at exec counts %v, want v1 before each of the two execs", calls, at)
	}
	want := BuildStateLocation{Bucket: "data", Prefix: c.obs.Claim.Holder.Location}
	for _, l := range locs {
		if l != want {
			t.Fatalf("recorded at %+v, want beside the claimed lease %+v (never a g-<gen>/ prefix)", l, want)
		}
	}
	if _, failed, _, n := c.counts(); failed != 1 || n != 2 {
		t.Fatalf("failed=%d launches=%d, want the first start failed and retried", failed, n)
	}
	// The identity it ran rides on the generation, so a legacy sidecar
	// restart runs the same file (Task 5d, C).
	g := e.claimResult.gen
	id := claimedBuildOf(t, c.f, "v1")
	if g.Build != "v1" || g.StagedPath != id.StagedPath || g.Digest != id.Digest {
		t.Fatalf("generation %+v, want the hashed v1 by path and digest", g)
	}
}

// A refused record is no failed attempt of the build (ruling
// R-EXEC-CLAIMRETRY): nothing execs, the claim's WakeRetry is not written
// (s.Failed), and the loop does not retry; the wake fails as fenced.
func TestAClaimedRecordRefusalIsTerminal(t *testing.T) {
	c := newClaimedRecord(t, nil)
	c.log.fail = failAll
	began := time.Now()
	err := c.start(t, &actEntry{host: c.obs.Host}, 5)
	if !errors.Is(err, errBuildStateUnwritten) || errors.Is(err, errClaimsAdmission) {
		t.Fatalf("startAdmitted = %v, want the record's refusal, not the admission's", err)
	}
	if got := memberSafeWakeReason(err); got != memberSafeWakeReason(ErrFenced) {
		t.Fatalf("member reads %q, want the fence's wording", got)
	}
	reserved, failed, _, launches := c.counts()
	if launches != 0 || failed != 0 || reserved != 1 {
		t.Fatalf("launches=%d failed=%d reserved=%d, want one attempt, nothing execed, no failed attempt", launches, failed, reserved)
	}
	if calls, _, _ := c.log.seen(); len(calls) != 1 {
		t.Fatalf("records %v, want one refused record and no retry", calls)
	}
	if took := time.Since(began); took >= time.Second {
		t.Fatalf("took %v: the refusal waited out a retry backoff", took)
	}
}

// Ruling R-EXEC-CLAIMVERSION: the record names the version of the bytes the
// snapshot hashed. A start whose hashed path names v1 while its version
// read says v2 (a repoint between the hash and the read) is refused before
// anything touches the database or execs, and says why.
func TestAClaimedVersionMismatchIsRefused(t *testing.T) {
	c := newClaimedRecord(t, func(s *ClaimStart) { s.Version = "v2" })
	err := c.start(t, &actEntry{host: c.obs.Host}, 5)
	if !errors.Is(err, errBuildStateUnwritten) || !strings.Contains(err.Error(), "v1") || !strings.Contains(err.Error(), "v2") {
		t.Fatalf("startAdmitted = %v, want a refusal naming v1 and v2", err)
	}
	if _, failed, restored, launches := c.counts(); launches != 0 || failed != 0 || restored != 0 {
		t.Fatalf("launches=%d failed=%d restored=%d, want nothing run", launches, failed, restored)
	}
	if calls, _, _ := c.log.seen(); len(calls) != 0 {
		t.Fatalf("records %v, want none", calls)
	}
	// With no hook (a box with no replica bucket) the start is today's.
	c = newClaimedRecord(t, func(s *ClaimStart) { s.Version = "v2" })
	c.a.BeforeExec = nil
	c.f.root.grant = func(hostbox.RoleLaunchRequest) (hostbox.RoleLaunchGrant, error) {
		return hostbox.RoleLaunchGrant{}, ErrAttemptOver
	}
	if err := c.start(t, &actEntry{host: c.obs.Host}, 1); !errors.Is(err, ErrAttemptOver) {
		t.Fatalf("no hook: startAdmitted = %v, want today's launch", err)
	}
}

// Ruling R-EXEC-PROBES: a moves probe runs a build against the moved
// database through the same beforeStart, so it records too, beside the
// holder's lease. Both entries: ProbeWake (a landing) and RecoveryProbe.
func TestAClaimedProbeRecords(t *testing.T) {
	refused := func(hostbox.RoleLaunchRequest) (hostbox.RoleLaunchGrant, error) {
		return hostbox.RoleLaunchGrant{}, ErrAttemptOver
	}
	t.Run("ProbeWake", func(t *testing.T) {
		r := &pwRuntime{observed: pwFlip()}
		a, _ := pwService(t, r)
		f := newRootLaunchFixture(t)
		f.launch.Target.Host = pwHost
		f.root.grant = refused
		a.cfg.Claims.Bucket = "data"
		prepare := a.cfg.Claims.Prepare
		a.cfg.Claims.Prepare = func(ctx context.Context, rt registry.Route, o hostclaim.Observed, p startPolicy) (ClaimStart, error) {
			s, err := prepare(ctx, rt, o, p)
			return rootLaunched(t, f, s), err
		}
		l := &execLog{spawns: func() int { f.root.mu.Lock(); defer f.root.mu.Unlock(); return len(f.root.launches) }}
		a.BeforeExec = l.hook
		if _, err := a.ProbeWake(t.Context(), pwConfig()); !errors.Is(err, ErrProbeFailed) || !errors.Is(err, ErrAttemptOver) {
			t.Fatalf("err = %v", err)
		}
		calls, at, locs := l.seen()
		want := BuildStateLocation{Bucket: "data", Prefix: r.admitted().Claim.Holder.Location}
		if !slices.Equal(calls, []string{pwHost + "@v1"}) || at[0] != 0 || locs[0] != want {
			t.Fatalf("records %v at exec counts %v, %+v; want v1 before the exec at %+v", calls, at, locs, want)
		}
	})
	t.Run("RecoveryProbe", func(t *testing.T) {
		obs := probeObserved(probeClaim(hostclaim.KindRestoring, hostclaim.PhaseProbing, "box"))
		a, r, _ := probeService(t, obs)
		f := newRootLaunchFixture(t)
		f.launch.Target.Host = probeHost
		f.root.grant = refused
		r.Bucket = "data"
		prepare := r.Prepare
		r.Prepare = func(ctx context.Context, rt registry.Route, o hostclaim.Observed, p startPolicy) (ClaimStart, error) {
			s, err := prepare(ctx, rt, o, p)
			return rootLaunched(t, f, s), err
		}
		l := &execLog{spawns: func() int { f.root.mu.Lock(); defer f.root.mu.Unlock(); return len(f.root.launches) }}
		a.BeforeExec = l.hook
		if err := a.RecoveryProbe(t.Context(), registry.Route{Host: probeHost}, probePolicy(probeInputs())); !errors.Is(err, ErrAttemptOver) {
			t.Fatalf("err = %v", err)
		}
		calls, at, locs := l.seen()
		want := BuildStateLocation{Bucket: "data", Prefix: obs.Claim.Holder.Location}
		if !slices.Equal(calls, []string{probeHost + "@v1"}) || at[0] != 0 || locs[0] != want {
			t.Fatalf("records %v at exec counts %v, %+v; want v1 before the exec at %+v", calls, at, locs, want)
		}
	})
}

// A claimed instance's legacy sidecar restart (Task 5d, C) runs the file its
// primary ran, by path, and records that build first. It names no location
// on its context: with claims on the agent locates the host through its
// claim's Holder.Location (internal/host buildStates.locate, ruling
// R-CLAIMPREFIX-2), which is the claimed lease's.
func TestAClaimedSidecarRestartRecordsTheBuildItsPrimaryRan(t *testing.T) {
	t.Parallel()
	claimedSidecarRestart(t, false)
}

// The same for a pinned claimed start (Task 12a): every claimed wake is
// pinned once a planner is on, and with no generation number the pin's
// start must still hand the sidecar the file it ran, by path, with the
// pin's demand. Prepare's start was checked against the pin (s.Version is
// Pin.Build), and s.Staged is what actually ran.
func TestAPinnedClaimedSidecarRestartRunsTheClaimedFile(t *testing.T) {
	t.Parallel()
	claimedSidecarRestart(t, true)
}

func claimedSidecarRestart(t *testing.T, pinned bool) {
	t.Helper()
	f := newRootLaunchFixture(t)
	f.root.grant = launchedChild(t)
	host := f.launch.Target.Host
	obs := claimedObs(host)
	obs.Claim.Holder.WriterBox = "box"
	admitted := probeAdmitted(obs)
	work, _ := (hostwrite.Config{}).Select(t.Context(), host, "spawn")
	var mu sync.Mutex
	reads := 0
	b := newPlanGenBackend()
	b.sidecarStaged = true
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := newTrackedService(t, Config{Idle: time.Hour, HostWrites: hostwrite.Config{Enabled: true}, Claims: &ClaimRuntime{Box: "box", Bucket: "data",
		Read: func(context.Context, string) (hostclaim.Observed, error) {
			mu.Lock()
			defer mu.Unlock()
			if reads++; reads > 1 {
				return admitted, nil
			}
			return obs, nil
		},
		StopForeign:   func(context.Context, string) error { return nil },
		Prerequisites: func(context.Context, registry.Route, hostclaim.Observed, startPolicy) error { return nil },
		Admit: func(context.Context, registry.Route, hostclaim.Observed, startPolicy) (hostclaim.Observed, error) {
			return admitted, nil
		},
		FailedAdmission: func(context.Context, hostclaim.Observed, error) error { return nil },
		Prepare: func(context.Context, registry.Route, hostclaim.Observed, startPolicy) (ClaimStart, error) {
			s := rootLaunched(t, f, claimedStartFor(admitted, work, "v1"))
			s.Replicate = func(context.Context, string) (Rep, error) { return &fakeRep{}, nil }
			return s, nil
		}}}, b, reg)
	l := &execLog{}
	a.BeforeExec = l.hook
	id := claimedBuildOf(t, f, "v1")
	wantDemand := ""
	if pinned {
		boot := id
		boot.Demand, wantDemand = "hold", "hold"
		a.Planner = func(context.Context, registry.Route) WakePlan {
			return WakePlan{Boot: boot, Mode: ModeHold}
		}
	}
	rt := registry.Route{Host: host, Kind: "instance", Hibernate: true, Socket: filepath.Join(f.runDir, "app.sock"), DBPath: filepath.Join(f.launchDir, "app.db")}
	done, err := a.beginRequest(t.Context(), rt)
	if err != nil {
		t.Fatalf("the claimed wake: %v", err)
	}
	done()
	g, ok := a.entryGen(host)
	if !ok || g.Build != "v1" || g.StagedPath != id.StagedPath || g.Digest != id.Digest || g.Demand != wantDemand {
		t.Fatalf("serving %+v (%v), want the hashed v1 by path and digest, demand %q", g, ok, wantDemand)
	}
	a.sweepOnce()
	waitFor(t, "the sidecar start", func() bool { return len(b.sidecarsOn()) == 1 && a.sidecarSettled(host) })
	if sc := b.sidecarsOn(); sc[0].StagedPath != id.StagedPath || sc[0].Digest != id.Digest || sc[0].Build != "v1" || b.sidecarStartCount() != 0 {
		t.Fatalf("sidecar on %+v (%d live-link starts), want the primary's v1 by path", sc[0], b.sidecarStartCount())
	}
	calls, _, locs := l.seen()
	if !slices.Equal(calls, []string{host + "@v1", host + "@v1"}) {
		t.Fatalf("records %v, want the primary's v1, then the sidecar's v1", calls)
	}
	if locs[0] != (BuildStateLocation{Bucket: "data", Prefix: admitted.Claim.Holder.Location}) || locs[1] != (BuildStateLocation{}) {
		t.Fatalf("locations %+v: want the primary's at the claimed lease, the sidecar's left to the claim read", locs)
	}
}

// The claimed exec asks its attempt gate again after the record, as
// startSidecar does (Task 12a): a fence raised or a lease lost while the
// build state was being written (the S3 PUT) execs nothing.
func TestAClaimedStartExecsOnlyIfStillGatedAfterItsRecord(t *testing.T) {
	c := newClaimedRecord(t, nil)
	var mu sync.Mutex
	fenced, gates := false, 0
	record := c.log.hook
	c.a.BeforeExec = func(ctx context.Context, host, build string) error {
		err := record(ctx, host, build)
		mu.Lock()
		fenced = true // the fence lands during the PUT
		mu.Unlock()
		return err
	}
	gate := func() error {
		mu.Lock()
		defer mu.Unlock()
		gates++
		if fenced {
			return ErrFenced
		}
		return nil
	}
	err := c.a.startAdmitted(t.Context(), &actEntry{host: c.obs.Host}, c.obs, startPolicy{MaxStarts: 1, Window: 30 * time.Second, Gate: gate})
	if !errors.Is(err, ErrFenced) {
		t.Fatalf("startAdmitted = %v, want the fence raised during the record", err)
	}
	if calls, _, _ := c.log.seen(); len(calls) != 1 {
		t.Fatalf("records %v, want the one record before the fence", calls)
	}
	mu.Lock()
	asked := gates
	mu.Unlock()
	if _, _, _, launches := c.counts(); launches != 0 || asked != 2 {
		t.Fatalf("launches=%d gates=%d, want the gate asked before and after the record and nothing execed", launches, asked)
	}
}
