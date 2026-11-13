package ops

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Astra's review of R1b: a legacy move (MovesEnabled false) completes
// through MoveComplete, which clears Move and flips Region without writing
// LastMove. A round trip there and back inside one host's test, with the
// first wake's promotion done and its staging dropped before the close,
// leaves the record's bytes as they were, so its identity, its LastMove,
// its ETag (a content hash) and both staging checks all match. The bracket
// therefore also compares the record's stamp: on the versioned deployment
// bucket every write has a new version id, whatever its bytes.

// versionedStore is a DirStore with S3's versioning: every Put and Delete
// of a key is a new version, and GetStamped reports the current one with
// the ETag (DirStore's, a content hash like SSE-S3's MD5).
type versionedStore struct {
	*release.DirStore
	mu       sync.Mutex
	versions map[string]int
}

func newVersionedStore(dir string) *versionedStore {
	return &versionedStore{DirStore: release.NewDirStore(dir), versions: map[string]int{}}
}

func (v *versionedStore) bump(key string) {
	v.mu.Lock()
	v.versions[key]++
	v.mu.Unlock()
}

func (v *versionedStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := v.DirStore.Put(ctx, key, body, ifMatch)
	if err == nil {
		v.bump(key)
	}
	return etag, err
}

func (v *versionedStore) Delete(ctx context.Context, key string) error {
	err := v.DirStore.Delete(ctx, key)
	if err == nil {
		v.bump(key)
	}
	return err
}

func (v *versionedStore) GetStamped(ctx context.Context, key string) ([]byte, release.ObjectStamp, error) {
	body, etag, err := v.DirStore.Get(ctx, key)
	if err != nil {
		return nil, release.ObjectStamp{}, err
	}
	v.mu.Lock()
	n := v.versions[key]
	v.mu.Unlock()
	return body, release.ObjectStamp{ETag: etag, VersionID: "v" + strconv.Itoa(n)}, nil
}

var _ release.StampedGetter = (*versionedStore)(nil)

// legacyMove drives host's record to region `to` through the transitions a
// legacy move makes, as the box's move pass applies them (SetRecordMove):
// request, ready, cutting, and MoveComplete, which flips Region and clears
// Move and writes no LastMove.
//
// The cut is the one a box older than member backups 2b writes. Since 2b
// MoveComplete also stamps RegionChangedAt (wall clock), so a round trip by
// a current box changes the record's bytes. An older box's MoveComplete has
// no such field, and its decode and rewrite drop region_changed_at, so its
// round trip can still bring the bytes back exactly. That is the case the
// bracket must still catch while such boxes run, so the fixture writes it.
func (fx *drillFx) legacyMove(host, to string) {
	fx.t.Helper()
	ctx := context.Background()
	preRegionChangedAtComplete := func(rec *provision.Record) error {
		err := provision.MoveComplete()(rec)
		rec.RegionChangedAt = time.Time{}
		return err
	}
	for _, mut := range []func(*provision.Record) error{
		provision.MoveRequest(to, fx.clock.Now()),
		provision.MovePromoteReady(fx.clock.Now()),
		provision.MoveMarkCutting(),
		preRegionChangedAtComplete,
	} {
		if _, err := provision.SetRecordMove(ctx, fx.store, fxAccount, fxApp, host, mut); err != nil {
			fx.t.Fatalf("legacy move of %s to %s: %v", host, to, err)
		}
	}
	if rec := fx.record(host); rec.Region != to || rec.Move != nil || rec.LastMove != nil {
		fx.t.Fatalf("fixture: after the legacy move the record is in %q, move %+v, last move %+v", rec.Region, rec.Move, rec.LastMove)
	}
}

// copyTree replaces dst's contents with src's: a file replica mirrored
// exactly, as the promotion's MirrorPrefix does (own keys the source lacks
// are deleted).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.RemoveAll(dst); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(src, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if de.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// stageFrom puts a move's staged copy of host under moves/<host>/: every
// object of the replica in dir, at its relative key.
func (fx *drillFx) stageFrom(host, dir string) {
	fx.t.Helper()
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_, err = fx.staging.Put(context.Background(), activator.MovesPrefix(host)+filepath.ToSlash(rel), b, "")
		return err
	})
	if err != nil {
		fx.t.Fatal(err)
	}
}

// dropStaging deletes every staged key of host, as the first wake's
// dropStagedReplica does once its restore succeeds.
func (fx *drillFx) dropStaging(host string) {
	fx.t.Helper()
	keys, err := fx.staging.List(context.Background(), activator.MovesPrefix(host))
	if err != nil || len(keys) == 0 {
		fx.t.Fatalf("fixture: nothing staged to drop (%v)", err)
	}
	for _, k := range keys {
		if err := fx.staging.Delete(context.Background(), k); err != nil {
			fx.t.Fatal(err)
		}
	}
}

// A legacy round trip (uk -> us -> uk), cut by a box older than member
// backups 2b (legacyMove: a current box's cut stamps RegionChangedAt and so
// changes the bytes), with the returning move's staged copy promoted over
// the replica under test and its staging dropped, all inside the host's
// test. The old and new replicas are distinct lineages.
// Whether the restore read the old copy before the round trip (a stale
// pass), the promoted new copy after it, or reported damage from a mixed
// read, the verdict is unverified, record_changed: never passed, never
// failed. The fixture proves the record's bytes, ETag and LastMove come
// back unchanged and staging is gone at the close, so only the stamp can
// see it.
func TestDrillLegacyRoundTripInsideTheTestIsNeverAResult(t *testing.T) {
	const host = "a.example.com"
	newReplica := t.TempDir()
	dbdoortest.Replicate(t, newReplica, 5)
	for name, c := range map[string]struct {
		restoreFirst bool  // the restore reads before the round trip, else after the promotion
		damage       error // what the restore reports instead of its own result, when set
	}{
		"old copy restored, then the round trip": {restoreFirst: true},
		"round trip, then the promoted copy":     {},
		"round trip, then a mixed read":          {damage: fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed)},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, host)
			hostDir := filepath.Join(t.TempDir(), "replica")
			copyTree(t, fx.replica, hostDir)
			fx.replicaFor[fx.prefix(host)] = hostDir
			_, etagBefore, err := fx.store.Get(context.Background(), provision.RecordKey(fxAccount, fxApp, host))
			if err != nil {
				t.Fatal(err)
			}

			roundTrip := func() {
				fx.legacyMove(host, "us")
				fx.legacyMove(host, fxRegion)
				fx.stageFrom(host, newReplica)
				copyTree(t, newReplica, hostDir) // the first wake's promotion: an exact mirror
				fx.dropStaging(host)
				_, etagAfter, err := fx.store.Get(context.Background(), provision.RecordKey(fxAccount, fxApp, host))
				if err != nil || etagAfter != etagBefore {
					t.Fatalf("fixture: the round trip changed the record's bytes (etag %q -> %q, %v); it must not, to be the case under test", etagBefore, etagAfter, err)
				}
			}
			swap(t, &verifyAt, func(ctx context.Context, rd lease.ReplicaReader, prefix, dir string, txid uint64) (uint32, error) {
				var counter uint32
				var err error
				if c.restoreFirst {
					counter, err = lease.VerifyReaderAt(ctx, rd, prefix, dir, txid)
					roundTrip()
				} else {
					roundTrip()
					counter, err = lease.VerifyReaderAt(ctx, rd, prefix, dir, txid)
				}
				if c.damage != nil {
					return 0, c.damage
				}
				return counter, err
			})
			plans := 0
			real := openReplica
			swap(t, &openReplica, func(ctx context.Context, bucket, prefix, region string) (dbdoor.ReplicaReader, error) {
				plans++
				return real(ctx, bucket, prefix, region)
			})

			v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
			if v.Result != dbverify.ResultUnverified || v.Reason != ReasonRecordChanged {
				t.Fatalf("verdict %s/%s, want unverified/record_changed (%+v)", v.Result, v.Reason, v)
			}
			if v.TXID != 0 || v.RestoredBytes != 0 {
				t.Fatalf("a discarded restore left its findings in the verdict: %+v", v)
			}
			// Staging was empty at the open (listed once) and dropped before
			// the close, whose record check decided first: no staging check
			// could have seen this.
			if n := fx.listedStaging(host); n != 1 {
				t.Fatalf("staging listed %d times, want once, at the open", n)
			}
			if keys, err := fx.staging.List(context.Background(), activator.MovesPrefix(host)); err != nil || len(keys) != 0 {
				t.Fatalf("staging at the close: %v, %v; want none", keys, err)
			}
			fx.scratchEmpty()
		})
	}
}

// Any write of the record during the test is a change, even one that
// leaves its bytes as they were: unverified, record_changed. A record
// nobody wrote passes, as before.
func TestDrillAnyRecordWriteDuringTheTestIsAChange(t *testing.T) {
	const host = "a.example.com"
	for name, c := range map[string]struct {
		write  bool
		result string
		reason string
	}{
		"untouched":             {false, dbverify.ResultPassed, ""},
		"rewritten, same bytes": {true, dbverify.ResultUnverified, ReasonRecordChanged},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, host)
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
				if c.write {
					raw, etag, err := fx.store.Get(context.Background(), provision.RecordKey(fxAccount, fxApp, host))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := fx.store.Put(context.Background(), provision.RecordKey(fxAccount, fxApp, host), raw, etag); err != nil {
						t.Fatal(err)
					}
				}
				return 1, nil
			})
			v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
			if v.Result != c.result || v.Reason != c.reason {
				t.Fatalf("verdict %s/%s, want %s/%s (%+v)", v.Result, v.Reason, c.result, c.reason, v)
			}
		})
	}
}
