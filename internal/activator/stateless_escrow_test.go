package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func statelessEscrowCoordinator(t *testing.T, b *ExecBackend, rt registry.Route) replicas.Authority {
	t.Helper()
	b.Coordination = NewCoordinatorClient("box", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	a, err := b.Coordination.Acquire(context.Background(), replicas.Identity{Account: rt.Account, App: rt.App, Host: rt.Host, Incarnation: "one"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Coordination.Close(context.Background()) })
	return a
}

func statelessEscrowLaunch(b *ExecBackend, rt registry.Route) (map[string]string, error) {
	ctx := context.Background()
	defer b.endPrep(rt.Host)
	if err := b.ensureAdminTokenFor(ctx, rt, b.pathsFor(rt)); err != nil {
		return nil, err
	}
	if _, err := b.ensureInstanceKeyFor(ctx, rt, b.pathsFor(rt)); err != nil {
		return nil, err
	}
	env, _, err := b.launchEnvLayerForMode(ctx, rt)
	return env, err
}

func TestStatelessFollowerNeverMints(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		b, rt := escrowBackend(t, escrowHost)
		rt.Stateless = true // The fixture still holds a serving lease: it must grant nothing.
		count := &escrowCountingStore{Store: b.FilesStore}
		b.FilesStore = count
		_, err := statelessEscrowLaunch(b, rt)
		if !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("cold follower did not wait for shared secrets: %v", err)
		}
		if envFileBytes(t, b, rt) != "" || count.puts.Load() != 0 {
			t.Fatal("follower wrote secrets")
		}
	})
	for _, scenario := range []string{"restore", "divergent", "failed-read", "partial"} {
		t.Run(scenario, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			writeEnv(t, b, rt, envA)
			if scenario != "partial" {
				writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"})
			}
			mustPublish(t, b, rt)
			follower, frt := otherBox(t, b, rt)
			frt.Stateless = true
			if err := os.MkdirAll(follower.pathsFor(frt).dataDir, 0700); err != nil {
				t.Fatal(err)
			}
			count := &escrowCountingStore{Store: follower.FilesStore}
			follower.FilesStore = count
			if scenario == "divergent" {
				writeEnv(t, follower, frt, envA)
				writeFiles(t, follower, frt, map[string]string{"instance.key": "different"})
			}
			if scenario == "failed-read" {
				follower.FilesStore = &statelessReadFailure{Store: count}
			}
			env, err := statelessEscrowLaunch(follower, frt)
			if scenario != "restore" {
				if err == nil {
					t.Fatal("unsafe follower launch accepted")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if env["CARLOS_ADMIN_TOKEN"] != "tok-a" || env["CARLOS_INSTANCE_KEY"] != "key-a" {
					t.Fatalf("wrong launch env: %v", env)
				}
				if envFileBytes(t, follower, frt) != envA {
					t.Fatal("env was not restored identically")
				}
				for name, want := range map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"} {
					raw, err := os.ReadFile(filepath.Join(follower.pathsFor(frt).dataDir, frt.Host, name))
					if err != nil || string(raw) != want {
						t.Fatalf("%s restore: %q, %v", name, raw, err)
					}
				}
			}
			if count.puts.Load() != 0 {
				t.Fatal("follower published")
			}
		})
	}
	t.Run("failed-publish", func(t *testing.T) {
		b, rt := escrowBackend(t, escrowHost)
		rt.Stateless = true
		statelessEscrowCoordinator(t, b, rt)
		writeEnv(t, b, rt, envA)
		writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"})
		store := &switchingPuts{Store: b.FilesStore}
		store.failing.Store(true)
		count := &escrowCountingStore{Store: store}
		b.FilesStore = count
		if _, err := statelessEscrowLaunch(b, rt); err == nil {
			t.Fatal("first launch escaped failed publication")
		}
		if count.puts.Load() == 0 {
			t.Fatal("fixture failed before attempting escrow publication")
		}
	})
}

type statelessReadFailure struct{ release.Store }

func (s *statelessReadFailure) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("read failed")
}

func TestStatelessEscrowAuthorityLoss(t *testing.T) {
	t.Run("mint-and-publish", func(t *testing.T) {
		b, rt := escrowBackend(t, escrowHost)
		rt.Stateless = true
		a := statelessEscrowCoordinator(t, b, rt)
		writeEnv(t, b, rt, envA)
		writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"})
		mustPublish(t, b, rt)
		guard := b.escrowMintGuard(context.Background(), rt, false)
		if err := guard("NEW_SECRET"); err != nil {
			t.Fatal(err)
		}
		b.Coordination.Close(context.Background())
		select {
		case <-a.Lost():
		default:
			t.Fatal("authority not lost")
		}
		count := &escrowCountingStore{Store: b.FilesStore}
		b.FilesStore = count
		if err := guard("ANOTHER_SECRET"); err == nil {
			t.Fatal("cached mint guard allowed mint after loss")
		}
		if _, err := b.publishEscrow(context.Background(), rt, nil); err == nil {
			t.Fatal("publication allowed after loss")
		}
		b.EscrowSweep(context.Background(), []registry.Route{rt})
		if count.puts.Load() != 0 {
			t.Fatal("lost coordinator wrote escrow")
		}
		if _, err := statelessEscrowLaunch(b, rt); err != nil {
			t.Fatalf("former coordinator cannot read its published secrets: %v", err)
		}
	})
	t.Run("lost-before-commit", func(t *testing.T) {
		b, rt := escrowBackend(t, escrowHost)
		rt.Stateless = true
		statelessEscrowCoordinator(t, b, rt)
		writeEnv(t, b, rt, envA)
		escrowHooks.beforeCommit = func(string) { b.Coordination.Close(context.Background()) }
		t.Cleanup(func() { escrowHooks.beforeCommit = nil })
		if _, err := statelessEscrowLaunch(b, rt); err == nil {
			t.Fatal("first launch survived loss before commit")
		}
		if m := loadManifest(t, b, rt); len(m.Platform) != 0 {
			t.Fatal("lost coordinator committed escrow")
		}
	})
	t.Run("serving", func(t *testing.T) {
		r := newWakeRelRig(t)
		store := wireStatelessRig(r)
		workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
		r.a.backend = &statelessWakeBackend{r.b, workers}
		r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
		if err := waitErr(t, r.wake(r.a)); err != nil {
			t.Fatal(err)
		}
		r.a.rootfsTick()
		waitFor(t, "worker", func() bool { return workers.alive() == 1 })
		r.a.mu.Lock()
		web := r.a.entries[r.rt.Host].proc.(*fakeProc)
		r.a.mu.Unlock()
		store.held.lose(replicas.ErrFenced)
		r.a.rootfsTick()
		if err := waitErr(t, r.wake(r.a)); err != nil {
			t.Fatal(err)
		}
		if workers.alive() != 1 || web.stopEntered() != 0 || len(r.b.started()) != 1 {
			t.Fatal("coordination loss stopped serving processes")
		}
	})
}

func prepareReleasedEscrowForTest(t *testing.T, b *ExecBackend, rt registry.Route) error {
	t.Helper()
	id := replicas.Identity{Account: rt.Account, App: rt.App, Host: rt.Host, Incarnation: "one"}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	a := &Service{backend: &SplitBackend{Exec: b}, Coordinator: b.Coordination,
		ObserveReplicaRelease: func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
			return id, target, &replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Target: target, Phase: "released"}, nil
		},
	}
	return a.PrepareStatelessRelease(context.Background(), rt, release.StagedIdentity{Version: "v1"}, "deploy")
}

func TestStatelessEscrowRestartAfterFailedFirstPublish(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	rt.Stateless = true
	statelessEscrowCoordinator(t, b, rt)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"})
	store := &switchingPuts{Store: b.FilesStore}
	store.failing.Store(true)
	count := &escrowCountingStore{Store: store}
	b.FilesStore = count
	if err := prepareReleasedEscrowForTest(t, b, rt); err != nil {
		t.Fatal(err)
	}
	if err := b.launchForTest(rt); err == nil {
		t.Fatal("first launch escaped failed publish")
	}
	if count.puts.Load() == 0 {
		t.Fatal("first launch never attempted publication")
	}
	original := envFileBytes(t, b, rt)
	if original == "" {
		t.Fatal("first launch did not mint")
	}
	b.Coordination.Close(context.Background())
	restarted := restartEscrow(t, b)
	store.failing.Store(false)
	calls := 0
	restarted.Coordination = NewCoordinatorClient("box", "restarted", func(_ context.Context, id replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		if c.Op == "acquire" {
			calls++
		}
		if id.Incarnation != "one" {
			t.Fatalf("wrong lifetime: %+v", id)
		}
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "next", Box: c.Box, BootID: c.BootID}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	t.Cleanup(func() { restarted.Coordination.Close(context.Background()) })
	if err := prepareReleasedEscrowForTest(t, restarted, rt); err != nil {
		t.Fatal(err)
	}
	stageLive(t, restarted, rt.Host, "v1")
	unit := &haUnit{}
	ctl := haFixOf(restarted).ctl
	ctl.inv = "restarted-invocation"
	starts := 0
	ctl.onStart = func() {
		starts++
		unit.started(ctl.inv)
		t.Cleanup(serveOK(t, rt.Socket))
	}
	ctl.stopHook = func(string, instancectl.Role) { unit.stopped() }
	restarted.Control = haControl{identityControl{ctl}}
	restarted.UnitState, restarted.CgroupEvents, restarted.ObservePoll = unit.state, unit.events, 20*time.Millisecond
	proc, _, err := restarted.Start(context.Background(), rt)
	if err != nil {
		t.Fatalf("lone restarted box cannot start: %v", err)
	}
	if err := proc.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("unit starts=%d", starts)
	}
	if calls != 1 {
		t.Fatalf("initializer acquisitions=%d", calls)
	}
	if envFileBytes(t, restarted, rt) != original || platformEnv(t, restarted, rt) != original {
		t.Fatal("restart changed the first launch secrets")
	}
	for _, item := range []string{"env.sealed", "instance.key.sealed", "report.token.sealed"} {
		if _, ok := loadManifest(t, restarted, rt).Platform[item]; !ok {
			t.Fatalf("missing published %s", item)
		}
	}
}

func TestStatelessEscrowInitializerContention(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	rt.Stateless = true
	count := &escrowCountingStore{Store: b.FilesStore}
	b.FilesStore = count
	now := time.Now()
	retryAt := now.Add(time.Minute)
	calls := 0
	b.Coordination = NewCoordinatorClient("second", "boot", func(_ context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		if c.Op == "acquire" {
			calls++
			if now.Before(retryAt) {
				return replicas.CoordinatorReply{}, &replicas.CoordinatorHeldError{RetryAt: retryAt}
			}
		}
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "next", Box: c.Box, BootID: c.BootID}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	b.Coordination.now = func() time.Time { return now }
	t.Cleanup(func() { b.Coordination.Close(context.Background()) })
	for i := 0; i < 3; i++ {
		err := prepareReleasedEscrowForTest(t, b, rt)
		var held *replicas.CoordinatorHeldError
		if !errors.Is(err, errStatelessSecretsWaiting) || !errors.As(err, &held) || !held.RetryAt.Equal(retryAt) {
			t.Fatalf("contention did not wait: %v", err)
		}
	}
	if calls != 1 || count.puts.Load() != 0 || envFileBytes(t, b, rt) != "" {
		t.Fatalf("waiting follower did work: acquisitions=%d writes=%d", calls, count.puts.Load())
	}
	now = retryAt
	if err := prepareReleasedEscrowForTest(t, b, rt); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("wake at RetryAt did not retry: %d", calls)
	}
	if err := b.launchForTest(rt); err != nil {
		t.Fatal(err)
	}
}

func TestStatelessEscrowPublishedFollowerNeverAcquires(t *testing.T) {
	for _, scenario := range []string{"published", "failed-read", "divergent"} {
		t.Run(scenario, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			writeEnv(t, b, rt, envA)
			writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret"})
			mustPublish(t, b, rt)
			follower, frt := otherBox(t, b, rt)
			frt.Stateless = true
			count := &escrowCountingStore{Store: follower.FilesStore}
			follower.FilesStore = count
			calls := 0
			follower.Coordination = NewCoordinatorClient("second", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
				calls++
				return replicas.CoordinatorReply{}, replicas.ErrFenced
			}, nil)
			t.Cleanup(func() { follower.Coordination.Close(context.Background()) })
			if scenario == "failed-read" {
				follower.FilesStore = &statelessReadFailure{Store: count}
			}
			if scenario == "divergent" {
				writeEnv(t, follower, frt, envA)
				writeFiles(t, follower, frt, map[string]string{"instance.key": "different"})
			}
			err := prepareReleasedEscrowForTest(t, follower, frt)
			if err == nil {
				err = follower.launchForTest(frt)
			}
			if (err == nil) != (scenario == "published") {
				t.Fatalf("launch outcome: %v", err)
			}
			if calls != 0 || count.puts.Load() != 0 {
				t.Fatalf("follower acquired or published: %d %d", calls, count.puts.Load())
			}
			if scenario == "published" && envFileBytes(t, follower, frt) != envA {
				t.Fatal("follower changed published env")
			}
		})
	}
}
