//go:build linux

package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// Amadan #272, owed before O8: a cold wake's build-state record names the
// build about to run against the instance's database, and completes an
// install request (settings spec §4.2). It used to be written at step 2b,
// before the backend's own refusals: the replica-key gate and the cgroup's
// (a populated legacy parent, a killed cgroup kept, a limit not applied).
// A launch refused there ran nothing, yet left a record naming its build.
// The record is now written at the exec, so a refused launch leaves none.

// execIdentityBackend is fakeBackend for the lease and the restore, with a
// real ExecBackend for the identity, the seed and the spawn: the exec seams
// and the refusals under test are the production ones.
type execIdentityBackend struct {
	*fakeBackend
	eb *ExecBackend
}

func (b *execIdentityBackend) identityFor(registry.Route) identityBackend { return b.eb }

// stageScript makes body host's live build v1, as the adopt pass lays it
// out (<opt>/versions/v1/app, linked from <opt>/live/<host>).
func stageScript(t *testing.T, eb *ExecBackend, host, body string) {
	t.Helper()
	stageLive(t, eb, host, "v1")
	if err := writeExecutable(filepath.Join(eb.OptDir, "versions", "v1", "app"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// refusedWake runs one cold wake of rt over eb with a recording BeforeExec,
// and returns the wake's error and the records written.
func refusedWake(t *testing.T, eb *ExecBackend, rt registry.Route) (error, []string) {
	t.Helper()
	fb := &fakeBackend{restoreFresh: true}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, &execIdentityBackend{fakeBackend: fb, eb: eb}, reg)
	l := &execLog{}
	a.BeforeExec = l.hook
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done, err := a.beginRequest(ctx, rt)
	if err == nil {
		done()
	}
	calls, _, _ := l.seen()
	return err, calls
}

func TestARefusedLaunchLeavesNoBuildStateRecord(t *testing.T) {
	t.Parallel()
	const host = "shop.example.com"
	route := func(eb *ExecBackend) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Hibernate: true, App: "app",
			Socket: noControlSocket(t), DBPath: filepath.Join(eb.DataDir, host+".db")}
	}

	t.Run("replica seed refused by the replica-key gate", func(t *testing.T) {
		eb := testExecBackend(t)
		stageScript(t, eb, host, "#!/bin/sh\nexit 0\n")
		rt := route(eb)
		rt.Replica, rt.Seed = true, `["seed"]`
		err, calls := refusedWake(t, eb, rt)
		if !errors.Is(err, ErrReplicaKey) {
			t.Fatalf("wake = %v, want the replica-key gate's refusal", err)
		}
		if len(calls) != 0 {
			t.Fatalf("records %v after a refused seed, want none", calls)
		}
	})

	t.Run("replica spawn refused by the replica-key gate", func(t *testing.T) {
		eb := testExecBackend(t)
		stageScript(t, eb, host, "#!/bin/sh\nexit 0\n")
		rt := route(eb)
		rt.Replica = true
		err, calls := refusedWake(t, eb, rt)
		if !errors.Is(err, ErrReplicaKey) {
			t.Fatalf("wake = %v, want the replica-key gate's refusal", err)
		}
		if len(calls) != 0 {
			t.Fatalf("records %v after a refused spawn, want none", calls)
		}
	})

	t.Run("seed refused beside a populated legacy parent", func(t *testing.T) {
		eb, parent := delegatedBackend(t, host)
		eb.GenContainment = true
		if err := os.WriteFile(filepath.Join(parent, "cgroup.procs"), []byte("4242\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stageScript(t, eb, host, "#!/bin/sh\nexit 0\n")
		rt := route(eb)
		rt.Seed = `["seed"]`
		err, calls := refusedWake(t, eb, rt)
		if !errors.Is(err, cgroup.ErrLegacyParentPopulated) {
			t.Fatalf("wake = %v, want the cgroup's refusal", err)
		}
		if len(calls) != 0 {
			t.Fatalf("records %v after a refused seed, want none", calls)
		}
	})

	// The control: a seed that runs (and fails) did execute its build
	// against the database, so it is recorded, once, before it ran.
	t.Run("a seed that ran is recorded", func(t *testing.T) {
		eb := testExecBackend(t)
		stageScript(t, eb, host, "#!/bin/sh\nexit 1\n")
		rt := route(eb)
		rt.Seed = `["seed"]`
		err, calls := refusedWake(t, eb, rt)
		if err == nil {
			t.Fatal("a failing seed woke the instance")
		}
		if !slices.Equal(calls, []string{host + "@v1"}) {
			t.Fatalf("records %v, want v1 once", calls)
		}
	})
}
