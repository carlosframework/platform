package activator

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// TestExecBackendTierSeam: a nil Tier means the default tier, and a set
// Tier is consulted with the route. The cgroup manager is nil here (no
// delegation in a test), so this pins the seam's contract, not the write.
func TestExecBackendTierSeam(t *testing.T) {
	var b ExecBackend
	rt := registry.Route{Host: "h.example.com"}
	if got := b.tier(rt); got != cgroup.TierDefault {
		t.Fatalf("nil Tier: %v, want TierDefault", got)
	}
	b.Tier = func(registry.Route) cgroup.Limit { return cgroup.TierChildren }
	if got := b.tier(rt); got != cgroup.TierChildren {
		t.Fatalf("set Tier: %v, want TierChildren", got)
	}
}

// TestSpawnInCgroupAppliesTheTier: the seam every spawn site uses really
// writes the route's tier into the host cgroup — a regression that swapped
// a site back to a bare Cgroups.Start(…, cgroup.Limit{}, …) compiles fine
// and this is what catches the class. Real cgroup.SetupAt against a
// temp-dir fixture; the spawn is /bin/true.
func TestSpawnInCgroupAppliesTheTier(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := cgroup.SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	b := ExecBackend{Cgroups: m, Tier: func(registry.Route) cgroup.Limit { return cgroup.TierChildren }}
	rt := registry.Route{Host: "h.example.com"}
	cmd, err := b.spawnInCgroup(rt, func() *exec.Cmd { return exec.Command("/bin/true") })
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	got, err := os.ReadFile(filepath.Join(root, "carlos-exec@h.example.com", "memory.max"))
	if err != nil {
		t.Fatalf("memory.max not written: %v", err)
	}
	if string(got) != "1073741824" {
		t.Errorf("memory.max = %q, want the children tier", got)
	}
}

// The box's placement code reaches every exec child as CARLOS_REGION (issue
// #329) — agent-owned in both directions: set from ExecBackend.Region, and
// STRIPPED when the backend has none, even when a tenant's own env file
// tries to supply it. Same rule and same reason as CARLOS_CONTROL_SOCKET /
// CARLOS_PURGE: an app must not be told it runs somewhere the agent never
// vouched for.
func TestExecBackendStartChildRegion(t *testing.T) {
	for _, tc := range []struct {
		name, backendRegion, want string
		wantSet                   bool
	}{
		{"set from the backend", "uk", "uk", true},
		{"stripped when the backend has none", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testExecBackend(t)
			b.Region = tc.backendRegion
			host := "region-env.example.com"
			_, envPath := stageRecordingLiveFullEnv(t, b, host, "v1")
			// A tenant-supplied value that must never survive as-is.
			if err := os.WriteFile(filepath.Join(b.DataDir, host+".config.env"), []byte("CARLOS_REGION=forged\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "instance.sock")}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			proc, _, _ := b.Start(ctx, rt) // fake binary never binds the socket; health-wait error expected
			if proc != nil {
				defer proc.Stop(context.Background())
			}
			child := map[string]string{}
			for _, line := range strings.Split(waitForFile(t, envPath, time.Second), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					child[k] = v
				}
			}
			got, ok := child["CARLOS_REGION"]
			if ok != tc.wantSet || got != tc.want {
				t.Fatalf("child CARLOS_REGION = %q (set=%v), want %q (set=%v)", got, ok, tc.want, tc.wantSet)
			}
		})
	}
}

// The staging fallback (issue #331): a host whose ordinary prefix is empty
// restores from a move's staged copy — promoted server-side, dropped after
// a clean restore — and the ordinary prefix ALWAYS wins when it exists.
func TestRestoreStagingFallback(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t)
	f := newFakeMirrorStore()
	b.Mirror = f

	host := "moved.example.com"
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}

	// restoreReplica is stubbed for the WHOLE test (the real one dials S3):
	// it restores — materializing a genuinely valid SQLite file, so CheckDB
	// passes — exactly when the fake bucket holds objects under the prefix
	// it was pointed at, which is the promotion's observable effect.
	var restoredFrom []string
	oldRestore := restoreReplica
	restoreReplica = func(_ context.Context, dbPath, bucket, prefix, region string) (bool, error) {
		objs, _ := f.List(context.Background(), bucket, prefix)
		if len(objs) == 0 {
			return false, nil
		}
		restoredFrom = append(restoredFrom, bucket+"/"+prefix)
		return true, writeMinimalSQLite(dbPath)
	}
	defer func() { restoreReplica = oldRestore }()

	// Nothing staged, nothing own: plain fresh boot (restored=false→fresh=true).
	fresh, err := b.Restore(ctx, rt)
	if err != nil || !fresh {
		t.Fatalf("empty everything: fresh=%v err=%v, want fresh boot", fresh, err)
	}

	// Staged copy present, own prefix empty: promoted then restored.
	f.put(b.Cfg.Bucket, "moves/"+host+"/generations/a/snapshot", "e1")
	_ = os.Remove(filepath.Join(b.DataDir, host+".db"))
	fresh, err = b.Restore(ctx, rt)
	if err != nil {
		t.Fatalf("staged restore: %v", err)
	}
	if fresh {
		t.Fatal("staged restore reported a fresh boot")
	}
	if len(restoredFrom) != 1 || restoredFrom[0] != b.Cfg.Bucket+"/"+b.Cfg.hibernatePrefix(host) {
		t.Fatalf("restored from %v, want the promoted ordinary prefix %s", restoredFrom, b.Cfg.hibernatePrefix(host))
	}
	own, _ := f.List(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
	if len(own) != 1 {
		t.Fatalf("promotion left own prefix = %v", own)
	}
	staged, _ := f.List(ctx, b.Cfg.Bucket, "moves/"+host+"/")
	if len(staged) != 0 {
		t.Fatalf("staging not dropped after a clean restore: %v", staged)
	}

	// STAGING WINS (review round 1): a fresh staged copy beside a stale
	// own lineage is the boomerang landing — the staged bytes replace the
	// own prefix and are what gets restored.
	f.put(b.Cfg.Bucket, "moves/"+host+"/generations/b/newer-snapshot", "e9")
	_ = os.Remove(filepath.Join(b.DataDir, host+".db"))
	restoredFrom = nil
	if _, err := b.Restore(ctx, rt); err != nil {
		t.Fatal(err)
	}
	own, _ = f.List(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
	if len(own) != 1 {
		t.Fatalf("own prefix after boomerang promote = %v, want exactly the staged copy", own)
	}
	for k := range own {
		if !strings.Contains(k, "newer-snapshot") {
			t.Fatalf("own prefix kept the stale lineage: %v", own)
		}
	}
	staged, _ = f.List(ctx, b.Cfg.Bucket, "moves/"+host+"/")
	if len(staged) != 0 {
		t.Fatalf("staging not dropped after the boomerang restore: %v", staged)
	}

	// A staging-fallback ERROR fails the wake — never a fresh boot + seed
	// that would shadow the staged data forever.
	f.put(b.Cfg.Bucket, "moves/"+host+"/generations/c/snapshot", "eA")
	f.failList = true
	_ = os.Remove(filepath.Join(b.DataDir, host+".db"))
	if _, err := b.Restore(ctx, rt); err == nil {
		t.Fatal("List failure in the staging fallback did not fail the restore")
	}
	f.failList = false
}

// A move's copy receipts live in the SOURCE box's own bucket at
// MoveReceiptsKey, and this box may be that source for an earlier move of
// the same host (a move back). Landing must never take them for data:
// they are not under MovesPrefix, so they are never promoted, and not
// under the hibernate prefix, so they are never restored from or swept.
func TestRestoreIgnoresMoveReceipts(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t)
	f := newFakeMirrorStore()
	b.Mirror = f
	host := "moved.example.com"
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}

	receipts := MoveReceiptsKey(host)
	if strings.HasPrefix(receipts, MovesPrefix(host)) || strings.HasPrefix(receipts, b.Cfg.hibernatePrefix(host)+"/") ||
		strings.HasPrefix(receipts, b.Cfg.Prefix+"/") {
		t.Fatalf("receipts key %q sits under a data prefix", receipts)
	}

	var restoredFrom []string
	oldRestore := restoreReplica
	restoreReplica = func(_ context.Context, dbPath, bucket, prefix, region string) (bool, error) {
		objs, _ := f.List(context.Background(), bucket, prefix)
		if len(objs) == 0 {
			return false, nil
		}
		restoredFrom = append(restoredFrom, bucket+"/"+prefix)
		return true, writeMinimalSQLite(dbPath)
	}
	defer func() { restoreReplica = oldRestore }()

	// Receipts alone: a fresh boot, nothing promoted, receipts untouched.
	f.put(b.Cfg.Bucket, receipts, "r1")
	fresh, err := b.Restore(ctx, rt)
	if err != nil || !fresh || len(restoredFrom) != 0 {
		t.Fatalf("receipts alone: fresh=%v err=%v restored=%v, want a fresh boot", fresh, err, restoredFrom)
	}
	// Beside a staged copy: only the staged data is promoted.
	f.put(b.Cfg.Bucket, "moves/"+host+"/ltx/0/a.ltx", "e1")
	_ = os.Remove(filepath.Join(b.DataDir, host+".db"))
	if _, err := b.Restore(ctx, rt); err != nil {
		t.Fatal(err)
	}
	own, _ := f.List(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
	if len(own) != 1 {
		t.Fatalf("own prefix after promotion = %v, want only the staged object", own)
	}
	if _, ok := f.buckets[b.Cfg.Bucket][receipts]; !ok {
		t.Fatal("landing deleted the receipts of a move it did not make")
	}
}

// fakeMirrorStore is the test double for lease.MirrorStore, bucket→key→object.
type fakeMirrorStore struct {
	buckets  map[string]map[string]lease.MirrorObject
	failList bool
}

func newFakeMirrorStore() *fakeMirrorStore {
	return &fakeMirrorStore{buckets: map[string]map[string]lease.MirrorObject{}}
}
func (f *fakeMirrorStore) put(bucket, key, etag string) {
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]lease.MirrorObject{}
	}
	f.buckets[bucket][key] = lease.MirrorObject{ETag: etag}
}
func (f *fakeMirrorStore) List(_ context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	if f.failList {
		return nil, context.DeadlineExceeded
	}
	out := map[string]lease.MirrorObject{}
	for k, v := range f.buckets[bucket] {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}
func (f *fakeMirrorStore) Copy(_ context.Context, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (string, error) {
	o, ok := f.buckets[srcBucket][srcKey]
	if !ok || (srcETag != "" && o.ETag != srcETag) {
		return "", lease.ErrCopySourceChanged
	}
	if f.buckets[dstBucket] == nil {
		f.buckets[dstBucket] = map[string]lease.MirrorObject{}
	}
	f.buckets[dstBucket][dstKey] = o
	return o.ETag, nil
}
func (f *fakeMirrorStore) Get(_ context.Context, bucket, key string) ([]byte, error) {
	if _, ok := f.buckets[bucket][key]; !ok {
		return nil, lease.ErrMirrorNotFound
	}
	return []byte("{}"), nil
}
func (f *fakeMirrorStore) Put(_ context.Context, bucket, key string, _ []byte) error {
	f.put(bucket, key, "receipts")
	return nil
}
func (f *fakeMirrorStore) Delete(_ context.Context, bucket, key string) error {
	delete(f.buckets[bucket], key)
	return nil
}

// writeMinimalSQLite creates a genuinely valid empty SQLite database so
// lease.CheckDB passes on the stubbed restore's output.
func writeMinimalSQLite(dbPath string) error {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	if _, err := db.Exec("create table t(x)"); err != nil {
		return err
	}
	return db.Close()
}
