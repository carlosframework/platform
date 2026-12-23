package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// A staged copy's trial restore reads S3 in production. In this package's
// tests it runs through restoreReplica, the restore every test already
// fakes, into the same private file, checked the same way: a test's fake
// decides what the staged copy restores to, as it decides the own
// prefix's. The tests about the proof itself swap proveStaged their own
// way. Set before TestMain runs, so no test sees the S3 one.
func init() { proveStaged = proveThroughRestoreReplica }

// proveThroughRestoreReplica is lease.ProveRestore's shape over
// restoreReplica: restore loc into dir/<name>.db, check it, remove it.
func proveThroughRestoreReplica(ctx context.Context, bucket, loc, region, dir, name string) error {
	out := filepath.Join(dir, name+".db")
	defer func() {
		for _, p := range []string{out, out + "-wal", out + "-shm"} {
			_ = os.Remove(p)
		}
	}()
	ok, err := restoreReplica(ctx, out, bucket, loc, region)
	switch {
	case err != nil:
		return err
	case !ok:
		return lease.ErrNoReplica
	}
	if err := lease.CheckDB(out); err != nil {
		if lease.CheckSaysDamaged(err) {
			return fmt.Errorf("%w: %w", lease.ErrRestoredCopyDamaged, err)
		}
		return err
	}
	return nil
}

// swapProveStaged replaces the trial restore for one test.
func swapProveStaged(t *testing.T, f func(ctx context.Context, bucket, loc, region, dir, name string) error) {
	t.Helper()
	prev := proveStaged
	proveStaged = f
	t.Cleanup(func() { proveStaged = prev })
}

// A staged copy the listing cannot fault, whose trial restore can (#2053,
// review round 5): it is not promoted, nothing in either prefix changes,
// and the page names the staged copy with the restore's reason. The
// listing let every one of these through in round 4.
func TestPromoteRefusesAStagedCopyItsTrialRestoreRefuses(t *testing.T) {
	host := "shop.example.com"
	for _, c := range []struct {
		err    error
		reason string
	}{
		{fmt.Errorf("%w: decode database: invalid LTX file", lease.ErrTrialRestoreFailed), "a trial restore of it failed"},
		{fmt.Errorf("%w: integrity_check: page 3", lease.ErrRestoredCopyDamaged), "the database a trial restore made from it failed its integrity check"},
	} {
		t.Run(c.reason, func(t *testing.T) {
			p := newPromoteGen(t)
			p.ownChain(host)
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
			var proofs []string
			swapProveStaged(t, func(_ context.Context, bucket, loc, _, dir, name string) error {
				proofs = append(proofs, bucket+"/"+loc+" into "+filepath.Join(dir, name))
				return c.err
			})
			var bodies []string
			p.b.PageDelivered = func(_ context.Context, _, _, body string) error {
				bodies = append(bodies, body)
				return nil
			}
			p.wakeRefused(t, host, c.err)
			if want := filepath.Join(p.b.DataDir, PromoteProofDir) + string(filepath.Separator); len(proofs) != 1 ||
				!strings.HasPrefix(proofs[0], p.b.Cfg.Bucket+"/"+strings.TrimSuffix(MovesPrefix(host), "/")+" into "+want) || strings.Contains(proofs[0], host+".") {
				t.Fatalf("trial restores %q, want one of the staged copy into a hashed name under %s", proofs, want)
			}
			if staged := "s3://" + p.b.Cfg.Bucket + "/" + MovesPrefix(host); len(bodies) != 1 || !strings.Contains(bodies[0], staged) || !strings.Contains(bodies[0], c.reason) {
				t.Fatalf("pages %q, want one naming %s and saying %q", bodies, staged, c.reason)
			}
		})
	}
}

// A trial restore that fails for any reason but the copy's own (storage,
// transport, this box's disk) is no verdict on the copy: the wake fails,
// both prefixes are as they were, and nobody is paged; the next wake
// tries again. The full disk is real here: the proof directory cannot be
// made.
func TestPromoteTrialRestoreFailingOrdinarilyRetriesWithoutAPage(t *testing.T) {
	host := "shop.example.com"
	for _, name := range []string{"storage", "a full disk"} {
		t.Run(name, func(t *testing.T) {
			p := newPromoteGen(t)
			p.ownChain(host)
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
			if name == "storage" {
				swapProveStaged(t, func(context.Context, string, string, string, string, string) error {
					return errors.New("lease: trial restore: s3: 503 SlowDown")
				})
			} else if err := os.WriteFile(filepath.Join(p.b.DataDir, PromoteProofDir), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			p.b.PageDelivered = func(context.Context, string, string, string) error {
				t.Error("an ordinary failure paged")
				return nil
			}
			if err := p.wakeRefused(t, host, nil); errors.Is(err, lease.ErrNoRestorableBackup) {
				t.Fatalf("wake = %v, an unusable-backup verdict", err)
			}
		})
	}
}

// sourceChangingMirror rewrites one staged object between the
// promotion's listing and its copy, so that copy is deferred.
type sourceChangingMirror struct {
	*recMirrorStore
	key  string
	once sync.Once
}

func (m *sourceChangingMirror) Copy(ctx context.Context, sb, sk, se, db, dk string) (string, error) {
	if sk == m.key {
		m.once.Do(func() { m.fakeMirrorStore.put(sb, sk, "rewritten") })
	}
	return m.recMirrorStore.Copy(ctx, sb, sk, se, db, dk)
}

// A proven staged copy whose object changes during the copy (#2053,
// review round 5, P1-3): the promotion stops before its delete phase, so
// every file the own prefix had is still there, and the wake fails
// without a page, for the next one to promote again.
func TestPromoteDeletesNothingWhenAStagedObjectChangesDuringTheCopy(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	old := []string{ownL0(p.b, host, 1, 4), ownL0(p.b, host, 5, 5)}
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
	p.b.Mirror = &sourceChangingMirror{recMirrorStore: p.m, key: stagedL0(host, 8, 8)}
	swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
		return true, writeMinimalSQLite(out) // the staged copy proves whole
	})
	_, err := p.b.promoteStagedReplica(context.Background(), host)
	for _, k := range old {
		if _, ok := p.m.buckets[p.b.Cfg.Bucket][k]; !ok {
			t.Fatalf("the own prefix lost %s to a promotion that did not land (%v)", k, err)
		}
	}
	for _, op := range p.m.ops {
		if strings.HasPrefix(op, "delete ") {
			t.Fatalf("mirror calls %v: a promotion that did not land deletes nothing", p.m.ops)
		}
	}
	if !errors.Is(err, lease.ErrPromotionIncomplete) || errors.Is(err, lease.ErrNoRestorableBackup) {
		t.Fatalf("promote = %v, want ErrPromotionIncomplete and no verdict on the copy", err)
	}
}

// renewingOwnMirror rewrites the own prefix's lock.json on its second
// listing, as a lease renewal would.
type renewingOwnMirror struct {
	*recMirrorStore
	own   string
	lists int
}

func (m *renewingOwnMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	got, err := m.recMirrorStore.List(ctx, bucket, prefix)
	if err == nil && prefix == m.own {
		if m.lists++; m.lists == 2 {
			got[m.own+"lock.json"] = lease.MirrorObject{ETag: "renewed", Size: 90}
		}
	}
	return got, err
}

// Staging with no backup file is promoted over an own prefix that held
// none when it was judged, and a lock.json renewed meanwhile is still no
// backup file: the promotion goes on (Fable round 4, P3).
func TestPromoteIgnoresALockRenewedAfterTheCheck(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	own := p.b.Cfg.hibernatePrefix(host) + "/"
	p.m.putSized(p.b.Cfg.Bucket, own+"lock.json", "l1", 90)
	p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"build-state.json", "b1", 120)
	p.b.Mirror = &renewingOwnMirror{recMirrorStore: p.m, own: own}
	if staged, err := p.b.promoteStagedReplica(context.Background(), host); err != nil || len(staged) != 1 {
		t.Fatalf("promote = %v, %v; want the staging promoted over a renewed lock", staged, err)
	}
}

// countedWake wakes host with restoreReplica counted: trial is how many
// restores were a staged copy's trial restore, own how many the
// instance's own. Every restore succeeds.
func (p *promoteGen) countedWake(t *testing.T, host string) (trial, own int, err error) {
	t.Helper()
	swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
		if isTrialRestore(p.b, out) {
			trial++
		} else {
			own++
		}
		return true, writeMinimalSQLite(out)
	})
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	_, err = p.b.Restore(context.Background(), rt)
	return trial, own, err
}

// stagedAndOwn stages a two-file chain and gives the own prefix the same
// files with the same ETags, as a promotion that landed leaves them, and a
// lock.json each side of its own.
func (p *promoteGen) stagedAndOwn(host string) {
	for _, f := range []struct {
		min, max ltx.TXID
		etag     string
	}{{1, 7, "s1"}, {8, 8, "s2"}} {
		p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, f.min, f.max), f.etag, wholeLTX)
		p.m.putSized(p.b.Cfg.Bucket, ownL0(p.b, host, f.min, f.max), f.etag, wholeLTX)
	}
	p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"lock.json", "l-staged", 90)
	p.m.putSized(p.b.Cfg.Bucket, p.b.Cfg.hibernatePrefix(host)+"/lock.json", "l-own", 90)
}

// A promotion that would replace nothing needs no proof (#2053, round 6,
// Fable P2): staging that is still there after a wake that promoted it
// (one whose restore ran out of time, say) leaves the own prefix holding
// exactly its files, by key and ETag, lock.json aside. Every later wake
// would otherwise pay a trial restore before its real one, and a database
// big enough to time out once would time out on every wake after. The
// wake makes one restore, the instance's own, and copies and deletes
// nothing.
func TestPromoteThatReplacesNothingIsNotProven(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.stagedAndOwn(host)
	logs := captureLog(t)
	trial, own, err := p.countedWake(t, host)
	if err != nil || trial != 0 || own != 1 {
		t.Fatalf("wake = %v with %d trial and %d own restores; want one restore, the own", err, trial, own)
	}
	if want := "activator: " + host + ": staged copy already promoted (no-op), restoring once without a trial restore"; !strings.Contains(logs.String(), want) {
		t.Fatalf("the log does not say the proof was skipped (%q):\n%s", want, logs.String())
	}
	for _, op := range p.m.ops {
		if strings.HasPrefix(op, "copy ") || strings.HasPrefix(op, "delete "+p.b.Cfg.Bucket+"/"+p.b.Cfg.hibernatePrefix(host)+"/") {
			t.Fatalf("mirror calls %v: a promotion that replaces nothing copies and deletes nothing in the own prefix", p.m.ops)
		}
	}
}

// One ETag apart is a promotion that replaces something, and it is
// proven first, as every one is.
func TestPromoteOneObjectApartIsStillProven(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.stagedAndOwn(host)
	p.m.putSized(p.b.Cfg.Bucket, ownL0(p.b, host, 8, 8), "s2-older", wholeLTX)
	trial, own, err := p.countedWake(t, host)
	if err != nil || trial != 1 || own != 1 {
		t.Fatalf("wake = %v with %d trial and %d own restores; want the copy proven, then the own restored", err, trial, own)
	}
}

// ownDivergingMirror changes one own object's ETag on the own prefix's
// second listing, the mirror's: after the no-op was decided.
type ownDivergingMirror struct {
	*recMirrorStore
	own, key string
	lists    int
}

func (m *ownDivergingMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	got, err := m.recMirrorStore.List(ctx, bucket, prefix)
	if err == nil && prefix == m.own {
		if m.lists++; m.lists == 2 {
			got[m.key] = lease.MirrorObject{ETag: "changed", Size: wholeLTX}
		}
	}
	return got, err
}

// The no-op is decided from the listings the mirror is pinned to: an own
// prefix that changes after the decision fails the wake, before any copy
// or delete, and is never promoted over unproven.
func TestPromoteNoOpDecisionIsPinned(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.stagedAndOwn(host)
	p.b.Mirror = &ownDivergingMirror{recMirrorStore: p.m, own: p.b.Cfg.hibernatePrefix(host) + "/", key: ownL0(p.b, host, 8, 8)}
	swapProveStaged(t, func(context.Context, string, string, string, string, string) error {
		t.Error("a promotion decided to be a no-op was proven")
		return nil
	})
	if err := p.wakeRefused(t, host, nil); !errors.Is(err, errOwnCopyChanged) {
		t.Fatalf("wake = %v, want errOwnCopyChanged", err)
	}
}

// v0.3 is never a no-op (#2053, round 7, Astra P1-1). Two prefixes with
// the same keys and ETags can still restore differently in v0.3:
// litestream picks the snapshot by the objects' LastModified, which a
// listing's identity does not carry, so staging can select a broken
// generation while the own prefix selects an older healthy one. Here the
// two v0.3 generations are byte-identical on both sides, staging's
// selection is broken (its trial restore refuses), and the own prefix's
// would restore. The wake refuses and staging survives; skipping the
// proof would have restored the older generation and dropped staging.
func TestPromoteOfV3IsNeverANoOp(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	gens := []string{"0000000000000001", "0000000000000002"} // A, healthy and older; B, missing a WAL index
	for i, g := range gens {
		for _, rel := range []string{"generations/" + g + "/snapshots/00000001.snapshot.lz4", "generations/" + g + "/wal/00000003_00000000.wal.lz4"} {
			etag := fmt.Sprintf("%s-%d", rel, i)
			p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+rel, etag, wholeLTX)
			p.m.putSized(p.b.Cfg.Bucket, p.b.Cfg.hibernatePrefix(host)+"/"+rel, etag, wholeLTX)
		}
	}
	before := p.snapshotBucket()
	proofs := 0
	swapProveStaged(t, func(context.Context, string, string, string, string, string) error {
		proofs++ // staging's LastModified selects B
		return fmt.Errorf("%w: apply WAL segments: missing WAL index: expected 1/0, got 3/0", lease.ErrTrialRestoreFailed)
	})
	ownRestores := 0
	swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
		ownRestores++ // the own prefix's LastModified selects A, which is whole
		return true, writeMinimalSQLite(out)
	})
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	_, err := p.b.Restore(context.Background(), rt)
	if !errors.Is(err, lease.ErrTrialRestoreFailed) || proofs != 1 || ownRestores != 0 {
		t.Fatalf("wake = %v after %d trial and %d own restores; want the staged copy proven and refused, and no restore", err, proofs, ownRestores)
	}
	for k := range before {
		if _, ok := p.m.buckets[p.b.Cfg.Bucket][k]; !ok {
			t.Fatalf("%s is gone: a refused promotion keeps staging and the own prefix", k)
		}
	}
}
