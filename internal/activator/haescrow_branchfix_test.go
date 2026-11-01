package activator

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostfiles"
)

func TestHAKeptWakeChangedKeyRefusesEscrow(t *testing.T) {
	for _, trio := range []bool{false, true} {
		name := "env-only"
		if trio {
			name = "full-trio"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := haService(t, escrowHost)
			e, err := s.wakeForTest(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantEnv := envFileBytes(t, s.b, s.rt)
			if trio {
				writeFiles(t, s.b, s.rt, map[string]string{"instance.key": "ik-a", "report.token": "rt-a"})
			}
			s.stopForTest(e)
			view := s.lockView(t)
			if !s.stoppedFor(e) || view.Lock.Release == nil || !view.Lock.Release.Clean {
				t.Fatal("setup did not make a clean key-A release")
			}
			sealA := sealerOf(t, s.b, s.rt)
			before := prefixObjects(t, s.b, s.rt)
			next := s.restart(t)
			next.b.EscrowKey = testEscrowKey(t)
			sealB := sealerOf(t, next.b, next.rt)
			counted := &escrowCountingStore{Store: next.b.FilesStore}
			next.b.FilesStore = counted
			starts, restores := spawns(next.b), restoreCalls(next.b)
			_, err = next.wakeForTest(ctx)
			if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !exists(escrowConflictPath(next.b.DataDir, next.rt.Host)) {
				t.Errorf("kept wake with key B must refuse with alert and marker: %v", err)
			}
			if spawns(next.b) != starts || restoreCalls(next.b) != restores {
				t.Error("refused kept wake started an app or restored instead of keeping")
			}
			if counted.puts.Load() != 0 {
				t.Errorf("refused kept wake made %d files PUTs", counted.puts.Load())
			}
			after := prefixObjects(t, next.b, next.rt)
			if len(before) != len(after) {
				t.Error("refused kept wake changed the object set")
			}
			for key, body := range before {
				if !bytes.Equal(body, after[key]) {
					t.Errorf("refused kept wake changed %s", key)
				}
			}
			m := loadManifest(t, next.b, next.rt)
			items := map[string]string{hostfiles.SealedEnvItem: wantEnv}
			if trio {
				items["instance.key.sealed"], items["report.token.sealed"] = "ik-a", "rt-a"
			}
			for item, want := range items {
				plain, err := hostfiles.ReadSealed(ctx, next.b.FilesStore, next.b.filesPrefix(next.rt.Host), m, item, nil, sealA)
				if err != nil || string(plain) != want {
					t.Errorf("key A no longer opens %s: %v", item, err)
				}
				if _, err := hostfiles.ReadSealed(ctx, next.b.FilesStore, next.b.filesPrefix(next.rt.Host), m, item, nil, sealB); err == nil {
					t.Errorf("key B opens %s", item)
				}
			}
			// Restoring key A does not bypass the operator's conflict marker,
			// including the already-acknowledged env fast path.
			next.b.EscrowKey = s.b.EscrowKey
			if err := next.b.launchForTest(next.rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
				t.Fatalf("restoring key A bypassed the conflict marker: %v", err)
			}
		})
	}
}

func TestHAPublicationRefusesChangedMintedValues(t *testing.T) {
	for _, pass := range []string{"platform", "snapshot", "final", "launch"} {
		for _, name := range []string{"CARLOS_ADMIN_TOKEN", InstanceKeyVar, "instance.key", "report.token"} {
			t.Run(pass+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				b, rt := haLaunchBackend(t, escrowHost)
				counted := &escrowCountingStore{Store: b.FilesStore}
				b.FilesStore = counted
				writeEnv(t, b, rt, envA)
				writeFiles(t, b, rt, map[string]string{"instance.key": "ik-a", "report.token": "rt-a"})
				f, err := b.openHostFiles(ctx, rt)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.PublishPlatformNow(ctx); err != nil {
					t.Fatal(err)
				}
				b.haWakes.setFiles(rt.Host, f)
				if name == "instance.key" || name == "report.token" {
					writeFiles(t, b, rt, map[string]string{name: "changed"})
				} else {
					old := "tok-a"
					if name == InstanceKeyVar {
						old = "key-a"
					}
					writeEnv(t, b, rt, strings.Replace(envA, old, "changed", 1))
				}
				puts := counted.puts.Load()
				switch pass {
				case "platform":
					err = f.PublishPlatformNow(ctx)
				case "snapshot":
					err = f.publishSnapshot(ctx)
				case "final":
					_, _, err = f.Final(ctx)
				case "launch":
					err = b.launchForTest(rt)
				}
				if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !exists(escrowConflictPath(b.DataDir, rt.Host)) {
					t.Errorf("changed minted value must refuse with alert and marker: %v", err)
				}
				if counted.puts.Load() != puts {
					t.Error("divergent pass made PUTs")
				}
				if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
					t.Errorf("divergent pass replaced env: %q", got)
				}
				for item, want := range map[string]string{"instance.key.sealed": "ik-a", "report.token.sealed": "rt-a"} {
					if got := sealedItem(t, b, rt, item); got != want {
						t.Errorf("divergent pass replaced %s: %q", item, got)
					}
				}
			})
		}
	}
}

// A failed object GET refuses without creating a persistent key conflict.
// An ordinary env edit succeeds once storage recovers.
func TestHAEscrowReadFailureCanRetryOrdinaryEnvEdit(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, escrowHost)
	store := &objectGetsFail{Store: b.FilesStore}
	b.FilesStore = store
	writeEnv(t, b, rt, envA)
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, b, rt, envB)
	store.failing.Store(true)
	if err := f.PublishPlatformNow(ctx); err == nil || exists(escrowConflictPath(b.DataDir, rt.Host)) {
		t.Fatalf("object GET failure must refuse without a marker: %v", err)
	}
	store.failing.Store(false)
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatalf("retry ordinary env edit: %v", err)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envB {
		t.Fatalf("ordinary env edit did not publish: %q", got)
	}
}

// The first trio item lands, but its manifest PUT reply is lost. Every HA
// publication path must re-read that commit before judging the next value.
func TestHALostReplyRechecksWriteOnce(t *testing.T) {
	for _, pass := range []string{"platform", "snapshot", "final", "launch"} {
		for _, item := range []string{"instance.key", "report.token"} {
			t.Run(pass+"/"+item, func(t *testing.T) {
				ctx := context.Background()
				b, rt := haLaunchBackend(t, escrowHost)
				store := &escrowLostReply{Store: b.FilesStore, manifest: hostfiles.ManifestKey(b.filesPrefix(rt.Host))}
				b.FilesStore = store
				writeEnv(t, b, rt, envA)
				f, err := b.openHostFiles(ctx, rt)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.PublishPlatformNow(ctx); err != nil {
					t.Fatal(err)
				}
				b.haWakes.setFiles(rt.Host, f)
				writeFiles(t, b, rt, map[string]string{item: "first-value"})
				store.lose = true
				if err := f.PublishPlatformNow(ctx); err == nil || !strings.Contains(err.Error(), "response lost") {
					t.Fatalf("first trio PUT: %v", err)
				}
				if got := sealedItem(t, b, rt, item+".sealed"); got != "first-value" {
					t.Fatalf("first commit did not land: %q", got)
				}
				writeFiles(t, b, rt, map[string]string{item: "changed"})
				switch pass {
				case "platform":
					err = f.PublishPlatformNow(ctx)
				case "snapshot":
					err = f.publishSnapshot(ctx)
				case "final":
					_, _, err = f.Final(ctx)
				case "launch":
					err = b.launchForTest(rt)
				}
				if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !exists(escrowConflictPath(b.DataDir, rt.Host)) {
					t.Errorf("retry must refuse with alert and marker: %v", err)
				}
				if got := sealedItem(t, b, rt, item+".sealed"); got != "first-value" {
					t.Errorf("escrow = %q, want first-value", got)
				}
			})
		}
	}
}

// A platform retry may refresh while a snapshot walks without f.mu. App
// stages discarded by that refresh must not earn a completed tree digest.
func TestHASnapshotRefreshRestagesWholeTree(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, escrowHost)
	store := &escrowRecoveryReadFailure{Store: b.FilesStore, manifest: hostfiles.ManifestKey(b.filesPrefix(rt.Host))}
	b.FilesStore = store
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"a.txt": "a", "b.txt": "b"})
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	previous := syncFilesAt
	t.Cleanup(func() { syncFilesAt = previous })
	first := true
	syncFilesAt = func(ctx context.Context, p *hostfiles.Publisher, dir *os.File, skip func(string, bool) bool) (hostfiles.SyncStats, error) {
		if !first {
			return previous(ctx, p, dir, skip)
		}
		first = false
		if err := p.Stage(ctx, "a.txt", []byte("a"), 0o600, false); err != nil {
			t.Fatal(err)
		}
		store.armed = true
		if err := f.PublishPlatformNow(ctx); err == nil {
			t.Fatal("manifest failure not reached")
		}
		store.armed, store.recovery = false, false
		if err := f.PublishPlatformNow(ctx); err != nil {
			t.Fatal(err)
		}
		return hostfiles.SyncStats{}, p.Stage(ctx, "b.txt", []byte("b"), 0o600, false)
	}
	if err := f.publishSnapshot(ctx); err == nil || f.lastDigest != "" {
		t.Fatalf("discarded app stage earned a completed snapshot: %v", err)
	}
	if err := f.publishSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	m := loadManifest(t, b, rt)
	for _, path := range []string{"a.txt", "b.txt"} {
		if m.Entries[path].Object == "" {
			t.Errorf("retry omitted %s", path)
		}
	}
}

func TestHALostReplyRefreshFailureCanRetryOrdinaryEnvEdit(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, escrowHost)
	lost := &escrowLostReply{Store: b.FilesStore, manifest: hostfiles.ManifestKey(b.filesPrefix(rt.Host))}
	store := &escrowRecoveryReadFailure{Store: lost, manifest: lost.manifest}
	b.FilesStore = store
	writeEnv(t, b, rt, envA)
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	lost.lose = true
	if err := f.PublishPlatformNow(ctx); err == nil {
		t.Fatal("lost reply not reached")
	}
	writeEnv(t, b, rt, envB)
	store.recovery = true
	if err := f.PublishPlatformNow(ctx); !errors.Is(err, errEscrowUnreadable) {
		t.Fatalf("failed refresh must refuse: %v", err)
	}
	if exists(escrowConflictPath(b.DataDir, rt.Host)) {
		t.Fatal("failed GET created a conflict marker")
	}
	store.recovery = false
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("failed refresh changed escrow: %q", got)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatalf("retry after refresh: %v", err)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envB {
		t.Fatalf("ordinary edit not published: %q", got)
	}
}

func TestHASupersededPublisherStillRefusesFinal(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.StagePlatform(ctx, "other-writer", []byte("winner")); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, b, rt, envB)
	if err := f.PublishPlatformNow(ctx); !errors.Is(err, hostfiles.ErrSuperseded) {
		t.Fatalf("supersession not reached: %v", err)
	}
	if _, complete, err := f.Final(ctx); complete || !errors.Is(err, hostfiles.ErrSuperseded) {
		t.Fatalf("superseded Final must stay refused: complete=%v err=%v", complete, err)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("superseded Final replaced winner's env: %q", got)
	}
}
