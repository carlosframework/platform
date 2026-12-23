package activator

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// The promotion invariant (#2053, review rounds 1 and 2): the legacy
// promotion mirrors moves/<host>/ over the instance's own prefix and
// deletes what staging lacks, so it never runs unless the staged copy is
// proven restorable from the very listing the mirror acts on. A staged
// copy that is not (no chain start, a file shorter than an LTX header,
// two formats side by side, or no backup file at all over an own prefix
// that has one) is refused with both prefixes as they were: no copy, no
// delete, no restore, so no seed and no start. A valid staged chain still
// wins (the boomerang rule), and nothing on either side still boots fresh.

const wholeLTX = 4096 // a listed size past any LTX header

func (f *fakeMirrorStore) putSized(bucket, key, etag string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(bucket, key, etag)
	f.buckets[bucket][key] = lease.MirrorObject{ETag: etag, Size: size}
}

func stagedL0(host string, min, max ltx.TXID) string {
	return MovesPrefix(host) + "0000/" + ltx.FormatFilename(min, max)
}

func ownL0(b *ExecBackend, host string, min, max ltx.TXID) string {
	return b.Cfg.hibernatePrefix(host) + "/0000/" + ltx.FormatFilename(min, max)
}

// snapshotBucket is the bucket's keys and ETags, to compare before and
// after.
func (p *promoteGen) snapshotBucket() map[string]string {
	p.m.mu.Lock()
	defer p.m.mu.Unlock()
	out := map[string]string{}
	for k, v := range p.m.buckets[p.b.Cfg.Bucket] {
		out[k] = v.ETag
	}
	return out
}

// wakeRefused wakes host through Restore and checks the refusal changed
// nothing: only listings were made, the bucket is as it was, and no
// restore ran (so nothing was seeded or started).
func (p *promoteGen) wakeRefused(t *testing.T, host string, want error) error {
	t.Helper()
	before := p.snapshotBucket()
	restored := false
	swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
		if isTrialRestore(p.b, out) {
			return true, writeMinimalSQLite(out) // the staged copy proves whole
		}
		restored = true
		return true, nil
	})
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	fresh, err := p.b.Restore(context.Background(), rt)
	p.pages.advance(unrestorablePageWindow) // the page window closes
	if fresh || err == nil || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("wake = fresh %v, %v; want a refusal (%v)", fresh, err, want)
	}
	if restored {
		t.Fatal("the refused promotion went on to restore")
	}
	for _, op := range p.m.ops {
		if !strings.HasPrefix(op, "list ") {
			t.Fatalf("mirror calls %v: a refused promotion copies and deletes nothing", p.m.ops)
		}
	}
	if after := p.snapshotBucket(); !reflect.DeepEqual(after, before) {
		t.Fatalf("bucket changed:\n got %v\nwant %v", after, before)
	}
	return err
}

// isTrialRestore reports whether out is a staged copy's trial restore,
// which promote_guard.go writes under the agent's PromoteProofDir.
func isTrialRestore(b *ExecBackend, out string) bool {
	return strings.HasPrefix(out, filepath.Join(b.DataDir, PromoteProofDir)+string(filepath.Separator))
}

func (p *promoteGen) ownChain(host string) {
	p.m.putSized(p.b.Cfg.Bucket, ownL0(p.b, host, 1, 4), "d1", wholeLTX)
	p.m.putSized(p.b.Cfg.Bucket, ownL0(p.b, host, 5, 5), "d2", wholeLTX)
}

func TestPromoteRefusesAStagedCopyWithoutItsChainStart(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 6, 7), "s1", wholeLTX)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
	p.wakeRefused(t, host, lease.ErrNoChainStart)
}

// Staging left with a metadata object only (a drop that deleted the LTX
// files and failed on build-state.json), over an own prefix that holds the
// instance's newer chain: neither lineage is served, and the own chain is
// never mirrored away (Astra round 2, P1-1).
func TestPromoteRefusesStagingWithNoBackupOverAnOwnChain(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"build-state.json", "b1", 120)
	p.wakeRefused(t, host, lease.ErrNoRestorableBackup)
}

// A staged first file listed shorter than an LTX header (Astra round 2,
// P1-2).
func TestPromoteRefusesATruncatedStagedFile(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", ltx.HeaderSize-1)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
	p.wakeRefused(t, host, lease.ErrShortBackupFile)
}

// An LTX chain beside a v0.3 WAL segment: which a restore reads depends
// on their times (Astra round 2, P1-2).
func TestPromoteRefusesMixedFormatStaging(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
	p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"generations/0123456789abcdef/wal/00000001_00000000.wal.lz4", "w1", wholeLTX)
	p.wakeRefused(t, host, lease.ErrMixedBackupFormats)
}

// changingMirror lists staging with one more file the second time, as if
// it was uploaded after the promotion judged it: the mirror must act on
// nothing but the copy that was judged.
type changingMirror struct {
	*recMirrorStore
	host  string
	lists int
}

func (m *changingMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	got, err := m.recMirrorStore.List(ctx, bucket, prefix)
	if err == nil && prefix == MovesPrefix(m.host) {
		if m.lists++; m.lists == 2 {
			// A file uploaded to staging between the two listings.
			got[stagedL0(m.host, 9, 9)] = lease.MirrorObject{ETag: "late", Size: wholeLTX}
		}
	}
	return got, err
}

func TestPromoteRefusesStagingThatChangedAfterItsCheck(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
	p.b.Mirror = &changingMirror{recMirrorStore: p.m, host: host}
	err := p.wakeRefused(t, host, nil)
	if !errors.Is(err, errStagedCopyChanged) {
		t.Fatalf("wake = %v, want errStagedCopyChanged", err)
	}
}

// A staged chain from TXID 1 wins over an own chain (the boomerang rule),
// and staging with no backup over an own prefix with none promotes as
// before (nothing on either side boots fresh).
func TestPromoteStillPromotesARestorableStagedCopy(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", wholeLTX)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
	proven := 0
	swapRestoreReplica(t, func(_ context.Context, out, _, loc, _ string) (bool, error) {
		if !isTrialRestore(p.b, out) || loc+"/" != MovesPrefix(host) {
			t.Errorf("a promotion restored %s into %s; want only the staged copy's trial restore", loc, out)
		}
		proven++
		return true, writeMinimalSQLite(out)
	})
	staged, err := p.b.promoteStagedReplica(context.Background(), host)
	if proven != 1 {
		t.Fatalf("the staged copy was proven %d times, want once", proven)
	}
	if err != nil || len(staged) != 2 {
		t.Fatalf("promote = %v, %v; want both staged files promoted", staged, err)
	}
	if _, ok := p.m.buckets[p.b.Cfg.Bucket][ownL0(p.b, host, 8, 8)]; !ok {
		t.Fatal("the staged copy was not promoted")
	}
	if _, ok := p.m.buckets[p.b.Cfg.Bucket][ownL0(p.b, host, 5, 5)]; ok {
		t.Fatal("the own chain the staged copy replaces is still there: the promotion is an exact mirror")
	}

	q := newPromoteGen(t)
	q.m.putSized(q.b.Cfg.Bucket, MovesPrefix(host)+"build-state.json", "b1", 120)
	if staged, err := q.b.promoteStagedReplica(context.Background(), host); err != nil || len(staged) != 1 {
		t.Fatalf("staging with no backup over an empty own prefix: %v, %v; want it promoted as before", staged, err)
	}
}

// A refused promotion pages naming the staged copy that is broken, not the
// instance's own replica, which is whole (Fable round 2, P3-1).
func TestPromoteRefusalPagesNamingTheStagedCopy(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.ownChain(host)
	p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 6, 7), "s1", wholeLTX)
	var bodies []string
	p.b.PageDelivered = func(_ context.Context, _, _, body string) error {
		bodies = append(bodies, body)
		return nil
	}
	p.wakeRefused(t, host, lease.ErrNoChainStart)
	staged := "s3://" + p.b.Cfg.Bucket + "/" + MovesPrefix(host)
	if len(bodies) != 1 || !strings.Contains(bodies[0], staged) {
		t.Fatalf("pages %q, want one naming %s", bodies, staged)
	}
}

// Review round 3: staged copies the listing alone proves cannot restore,
// each over a healthy own chain, which none of them may touch.
func TestPromoteRefusesWhatTheListingProvesCannotRestore(t *testing.T) {
	host := "shop.example.com"
	snap := MovesPrefix(host) + "generations/0123456789abcdef/snapshots/00000001.snapshot.lz4"
	wal := MovesPrefix(host) + "generations/0123456789abcdef/wal/00000001_00000000.wal.lz4"
	for _, tc := range []struct {
		name  string
		stage func(p *promoteGen)
		want  error
	}{
		{"a first file exactly a header long", func(p *promoteGen) {
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 7), "s1", ltx.HeaderSize)
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
		}, lease.ErrShortBackupFile},
		{"a snapshot covering 6-7 and no TXID 1", func(p *promoteGen) {
			p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"0009/"+ltx.FormatFilename(6, 7), "s1", wholeLTX)
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 8, 8), "s2", wholeLTX)
		}, lease.ErrNoChainStart},
		{"a zero-byte v0.3 snapshot", func(p *promoteGen) {
			p.m.putSized(p.b.Cfg.Bucket, snap, "s1", 0)
			p.m.putSized(p.b.Cfg.Bucket, wal, "s2", wholeLTX)
		}, lease.ErrShortBackupFile},
		{"a gap between its files", func(p *promoteGen) {
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 1, 4), "s1", wholeLTX)
			p.m.putSized(p.b.Cfg.Bucket, stagedL0(host, 7, 8), "s2", wholeLTX)
		}, lease.ErrChainGap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPromoteGen(t)
			p.ownChain(host)
			tc.stage(p)
			p.wakeRefused(t, host, tc.want)
		})
	}
}

// changingOwnMirror lists the instance's own prefix with a chain the second
// time, as if one was uploaded after the promotion found it empty: staging
// with no backup file is promoted only over the own listing it judged
// (review round 3, P1-2).
type changingOwnMirror struct {
	*recMirrorStore
	own   string
	lists int
}

func (m *changingOwnMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	got, err := m.recMirrorStore.List(ctx, bucket, prefix)
	if err == nil && prefix == m.own {
		if m.lists++; m.lists == 2 {
			got[m.own+"0000/"+ltx.FormatFilename(1, 4)] = lease.MirrorObject{ETag: "late", Size: wholeLTX}
		}
	}
	return got, err
}

func TestPromoteRefusesAnOwnPrefixThatChangedAfterItsCheck(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.m.putSized(p.b.Cfg.Bucket, MovesPrefix(host)+"build-state.json", "b1", 120)
	p.b.Mirror = &changingOwnMirror{recMirrorStore: p.m, own: p.b.Cfg.hibernatePrefix(host) + "/"}
	if err := p.wakeRefused(t, host, nil); !errors.Is(err, errOwnCopyChanged) {
		t.Fatalf("wake = %v, want errOwnCopyChanged", err)
	}
}
