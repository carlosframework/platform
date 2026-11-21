//go:build linux

package activator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// listCountingMirror counts the listings of the fleet's bucket: admission
// may list staging, and the retry restore must not.
type listCountingMirror struct {
	*fakeMirrorStore
	lists []string
}

func (m *listCountingMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	m.lists = append(m.lists, prefix)
	return m.fakeMirrorStore.List(ctx, bucket, prefix)
}

// fleetSeedRig is a customer-fleet box and a file seed's row on it.
type fleetSeedRig struct {
	b        *ExecBackend
	rt       registry.Route
	objs     *fakeSeedObjects
	id       string
	mirror   *listCountingMirror
	failed   []string // OnSeedFailed's codes
	placed   []string // OnSeedPlaced's calls
	restored int      // restoreReplica's calls
}

// fleetFileSeedRig builds the rig: nested, where a fleet file seed is
// placed, or flat, where it is refused; a ready file seed whose snapshot is a small database, an empty
// bucket, and no replica of the host's own unless a test says so.
func fleetFileSeedRig(t *testing.T, flat bool) *fleetSeedRig {
	t.Helper()
	r := &fleetSeedRig{mirror: &listCountingMirror{fakeMirrorStore: newFakeMirrorStore()}}
	if flat {
		r.b = testExecBackend(t)
		host := "shop.example.com"
		r.rt = registry.Route{Host: host, Kind: "instance", Hibernate: true,
			DBPath: provision.DefaultDBPath(r.b.DataDir, host), Socket: provision.DefaultSocket(host)}
	} else {
		r.b, r.rt = nestedBackend(t, &fakeControl{}, &fakeUnit{})
	}
	r.rt.Account, r.rt.App = "acct", "shop"
	r.rt, r.objs, r.id = seededRoute(t, r.b, r.rt, seeds.StateReady)
	src, _ := seeds.ParseRowSeed(r.rt.SeedSource)
	src.Kind = seeds.KindFile
	r.rt.SeedSource = src.Encode()
	r.b.CustomerFleet = true
	r.b.Mirror = r.mirror
	r.b.OnSeedFailed = func(_ context.Context, acct, app, host, id, code string) error {
		if acct != "acct" || app != "shop" || host != r.rt.Host || id != r.id {
			t.Errorf("OnSeedFailed(%s, %s, %s, %s): not this seed", acct, app, host, id)
		}
		r.failed = append(r.failed, code)
		return nil
	}
	r.b.OnSeedPlaced = func(_ context.Context, acct, app, host, id string) error {
		r.placed = append(r.placed, acct+"/"+app+"/"+host+"/"+id)
		return nil
	}
	setKnob(t, &hasOwnReplica, func(context.Context, string, string, string) (bool, error) { return false, nil })
	setKnob(t, &restoreReplica, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		r.restored++
		return true, writeMinimalSQLite(dbPath)
	})
	return r
}

func (r *fleetSeedRig) ownReplica(t *testing.T, has bool) *int {
	t.Helper()
	n := 0
	setKnob(t, &hasOwnReplica, func(context.Context, string, string, string) (bool, error) { n++; return has, nil })
	return &n
}

// writePlaced leaves this seed's database and its marker at the row's
// path, as the placement that made the replica did.
func (r *fleetSeedRig) writePlaced(t *testing.T) {
	t.Helper()
	r.writeMarker(t, r.id)
	if err := os.WriteFile(r.rt.DBPath, r.objs.body[r.id], 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeMarker leaves a marker naming id beside the row's database, and no
// database: a placement cut short between its marker and its rename.
func (r *fleetSeedRig) writeMarker(t *testing.T, id string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.rt.DBPath+SeedMarkerSuffix, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *fleetSeedRig) keys(prefix string) []string {
	got, _ := r.mirror.fakeMirrorStore.List(context.Background(), r.b.Cfg.Bucket, prefix)
	var out []string
	for k := range got {
		out = append(out, k)
	}
	return out
}

const copyExistsSentence = "h.example.com could not start from its seed: a copy of data already exists for this hostname."

func requireRefusal(t *testing.T, fresh bool, err error, want string) {
	t.Helper()
	var spe *SeedPlacementError
	if fresh || !errors.As(err, &spe) || !strings.Contains(spe.Sentence, want) {
		t.Fatalf("Restore = fresh %v, %v; want a %q refusal that is never fresh", fresh, err, want)
	}
}

func TestFleetFileSeedPlacesThroughStoreDoorAndReportsPlaced(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	fresh, err := r.b.Restore(context.Background(), r.rt)
	if err != nil || fresh {
		t.Fatalf("Restore = fresh %v, %v", fresh, err)
	}
	if want := []string{"acct/shop/" + r.rt.Host + "/" + r.id}; !reflect.DeepEqual(r.objs.opened, want) {
		t.Fatalf("snapshot opened as %q, want %q", r.objs.opened, want)
	}
	if got, _ := os.ReadFile(r.rt.DBPath); !bytes.Equal(got, r.objs.body[r.id]) {
		t.Fatal("the database at the row's path is not the snapshot")
	}
	if len(r.placed) != 0 {
		t.Fatalf("placed was reported before the first upload: %q", r.placed)
	}
	if err := r.b.SeedPlaced(context.Background(), r.rt, &syncRep{}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"acct/shop/" + r.rt.Host + "/" + r.id}; !reflect.DeepEqual(r.placed, want) {
		t.Fatalf("placed = %q, want %q", r.placed, want)
	}
	if len(r.failed) != 0 {
		t.Fatalf("failed reported: %q", r.failed)
	}
}

func TestFleetFileSeedCheckFailureReportsFailed(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	body := []byte("not sqlite at all, but the right length and hash")
	sum := sha256.Sum256(body)
	r.rt.SeedSource = seeds.RowSeed{ID: r.id, Kind: seeds.KindFile, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(body)), State: seeds.StateReady}.Encode()
	r.objs.body[r.id] = body
	fresh, err := r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "integrity check")
	if !reflect.DeepEqual(r.failed, []string{provision.SeedCodeNotADatabase}) {
		t.Fatalf("failed = %q, want one not-a-database", r.failed)
	}
	if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
		t.Fatalf("a refused snapshot left a database at the row's path: %v", err)
	}
}

func TestFleetFileSeedMismatchReportsFailed(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.objs.body[r.id] = r.objs.body[r.id][:100]
	fresh, err := r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "length or sha256")
	if !reflect.DeepEqual(r.failed, []string{provision.SeedCodeMismatch}) {
		t.Fatalf("failed = %q, want one mismatch", r.failed)
	}
	if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
		t.Fatalf("a refused snapshot left a database at the row's path: %v", err)
	}
	// A door that cannot be reached does not change the wake's answer.
	r.b.OnSeedFailed = func(context.Context, string, string, string, string, string) error { return errors.New("door down") }
	fresh, err = r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "length or sha256")
	r.b.OnSeedFailed = nil
	fresh, err = r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "length or sha256")
}

// Round 1 review, P1: the integrity check can fail without saying anything
// about the snapshot (a disk error, permissions, a busy database). That is
// not "not a database": nothing is reported, the seed stays ready, and the
// next wake checks again and places it. Only a verdict on the contents is
// terminal (TestFleetFileSeedCheckFailureReportsFailed, a real corrupt
// file through the real check).
func TestFleetFileSeedCheckCouldNotRunReportsNothing(t *testing.T) {
	real := checkSeedDB
	for name, transient := range map[string]error{
		"disk":        &os.PathError{Op: "read", Path: "snapshot", Err: syscall.EIO},
		"permissions": fmt.Errorf("open: %w", os.ErrPermission),
		"cancelled":   fmt.Errorf("integrity_check: %w", context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			r := fleetFileSeedRig(t, false)
			checks := 0
			setKnob(t, &checkSeedDB, func(ctx context.Context, path string) error {
				if checks++; checks == 1 {
					return transient
				}
				return real(ctx, path)
			})
			fresh, err := r.b.Restore(context.Background(), r.rt)
			if err == nil || fresh {
				t.Fatalf("Restore = fresh %v, %v; want a failed wake", fresh, err)
			}
			if len(r.failed) != 0 {
				t.Fatalf("a check that could not run was reported as %q", r.failed)
			}
			if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
				t.Fatalf("an unchecked snapshot is at the row's path: %v", err)
			}
			if fresh, err := r.b.Restore(context.Background(), r.rt); err != nil || fresh {
				t.Fatalf("the retry = fresh %v, %v; want the seed placed", fresh, err)
			}
			if got, _ := os.ReadFile(r.rt.DBPath); !bytes.Equal(got, r.objs.body[r.id]) || len(r.failed) != 0 {
				t.Fatalf("after the retry: failed %q, and the database is the snapshot: %v", r.failed, bytes.Equal(got, r.objs.body[r.id]))
			}
		})
	}
	// The mark the real check puts on damage is terminal, as is damage
	// SQLite names itself; an unmarked error with the same words is not.
	for name, c := range map[string]struct {
		err  error
		want []string
	}{
		"marked damage":        {fmt.Errorf("check: %w", lease.ErrCheckFailed), []string{provision.SeedCodeNotADatabase}},
		"unmarked, same words": {errors.New("file is not a database"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := fleetFileSeedRig(t, false)
			setKnob(t, &checkSeedDB, func(context.Context, string) error { return c.err })
			fresh, err := r.b.Restore(context.Background(), r.rt)
			requireRefusal(t, fresh, err, "integrity check")
			if !reflect.DeepEqual(r.failed, c.want) {
				t.Fatalf("failed = %q, want %q", r.failed, c.want)
			}
		})
	}
}

// A read that fails, a disk that fails: the wake fails, nothing is
// reported, and the next wake places the seed.
func TestFleetFileSeedUnreadReportsNothing(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.objs.err = errors.New("store door down")
	fresh, err := r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "could not be read")
	r.objs.err, r.objs.midway = nil, errors.New("connection reset")
	fresh, err = r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "could not be read")
	if len(r.failed) != 0 {
		t.Fatalf("a retryable failure was reported as %q", r.failed)
	}
	r.objs.midway = nil
	if fresh, err := r.b.Restore(context.Background(), r.rt); err != nil || fresh {
		t.Fatalf("the retry = fresh %v, %v; want the seed placed", fresh, err)
	}
}

// R2-2: a replica under the host's prefix is this seed's only with the
// marker to prove it. Without, nothing is restored.
func TestFleetFileSeedReplicaWithoutMarkerReportsFailed(t *testing.T) {
	other, _ := seeds.NewID()
	for name, leave := range map[string]func(t *testing.T, r *fleetSeedRig){
		"no marker":       func(*testing.T, *fleetSeedRig) {},
		"another seed's":  func(t *testing.T, r *fleetSeedRig) { r.writeMarker(t, other) },
		"an empty marker": func(t *testing.T, r *fleetSeedRig) { r.writeMarker(t, "") },
		// Slice 2 review P3-1: the marker is written before the rename, so
		// a marker with no database is a placement that never finished and
		// uploaded nothing. The replica beside it is not this seed's.
		"this seed's marker and no database": func(t *testing.T, r *fleetSeedRig) { r.writeMarker(t, r.id) },
		"this seed's marker and a database that is a link": func(t *testing.T, r *fleetSeedRig) {
			r.writeMarker(t, r.id)
			target := filepath.Join(t.TempDir(), "db")
			os.WriteFile(target, r.objs.body[r.id], 0o600)
			if err := os.Symlink(target, r.rt.DBPath); err != nil {
				t.Fatal(err)
			}
		},
		"a marker that is not a file": func(t *testing.T, r *fleetSeedRig) {
			if err := os.MkdirAll(r.rt.DBPath+SeedMarkerSuffix, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"a marker that is a link to this seed's id": func(t *testing.T, r *fleetSeedRig) {
			target := filepath.Join(t.TempDir(), "m")
			os.WriteFile(target, []byte(r.id+"\n"), 0o600)
			os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o700)
			if err := os.Symlink(target, r.rt.DBPath+SeedMarkerSuffix); err != nil {
				t.Fatal(err)
			}
		},
	} {
		{
			t.Run(name, func(t *testing.T) {
				r := fleetFileSeedRig(t, false)
				r.ownReplica(t, true)
				leave(t, r)
				fresh, err := r.b.Restore(context.Background(), r.rt)
				requireRefusal(t, fresh, err, "a copy of data already exists")
				if err.Error() != copyExistsSentence {
					t.Fatalf("sentence = %q, want FS-40 %q", err.Error(), copyExistsSentence)
				}
				if !reflect.DeepEqual(r.failed, []string{provision.SeedCodeCopyExists}) {
					t.Fatalf("failed = %q, want one copy-exists", r.failed)
				}
				if r.restored != 0 || r.objs.opens != 0 || len(r.placed) != 0 {
					t.Fatalf("restored %d, fetched %d, placed %q; want nothing restored, fetched or recorded", r.restored, r.objs.opens, r.placed)
				}
				if fi, err := os.Lstat(r.rt.DBPath); err == nil && fi.Mode().IsRegular() {
					t.Fatal("a database is at the row's path")
				}
			})
		}
	}
}

func TestFleetFileSeedReplicaWithMarkerRestoresAndReportsPlaced(t *testing.T) {
	// The lost placed report: this seed's database and marker are on the
	// box and its replica is in the bucket. The wake keeps the local
	// database, fetches nothing, and reports placed.
	r := fleetFileSeedRig(t, false)
	r.ownReplica(t, true)
	r.writePlaced(t)
	fresh, err := r.b.Restore(context.Background(), r.rt)
	if err != nil || fresh {
		t.Fatalf("Restore = fresh %v, %v", fresh, err)
	}
	if r.objs.opens != 0 {
		t.Fatalf("fetched %d; want no fetch", r.objs.opens)
	}
	if got, _ := os.ReadFile(r.rt.DBPath); !bytes.Equal(got, r.objs.body[r.id]) {
		t.Fatal("the seed's own database was replaced")
	}
	if want := []string{"acct/shop/" + r.rt.Host + "/" + r.id}; !reflect.DeepEqual(r.placed, want) {
		t.Fatalf("placed = %q, want %q", r.placed, want)
	}
	if len(r.failed) != 0 {
		t.Fatalf("failed reported: %q", r.failed)
	}
}

// The proof of a seed's own placement is taken under the start rule: on a
// labelled row, a copy that is not kept under the row's current assignment
// is set aside (never deleted) before it can count. With the proof gone the
// replica is refused, and nothing is restored.
func TestFleetFileSeedOwnPlacementIsJudgedUnderTheStartRule(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.ownReplica(t, true)
	r.writePlaced(t)
	r.rt.Assigned = assignB
	writeAssignedMarker(t, r.rt.DBPath, assignA) // kept under another assignment
	fresh, err := r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "a copy of data already exists")
	if r.restored != 0 || !reflect.DeepEqual(r.failed, []string{provision.SeedCodeCopyExists}) {
		t.Fatalf("restored %d, failed %q; want nothing restored and one copy-exists", r.restored, r.failed)
	}
	if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
		t.Fatalf("the copy under the old assignment is still at the row's path: %v", err)
	}
	if names := supersededEntries(t, r.b, r.rt.Host); len(names) != 1 {
		t.Fatalf("set-aside entries %q; want the copy moved aside, not deleted", names)
	}
	// Kept under the current assignment, it is this seed's own placement.
	k := fleetFileSeedRig(t, false)
	k.ownReplica(t, true)
	k.writePlaced(t)
	k.rt.Assigned = assignA
	writeAssignedMarker(t, k.rt.DBPath, assignA)
	if fresh, err := k.b.Restore(context.Background(), k.rt); err != nil || fresh || len(k.failed) != 0 {
		t.Fatalf("kept copy: fresh %v, %v, failed %q", fresh, err, k.failed)
	}
}

// R3-2: a matching marker does not bound what a restore would read while
// anything is staged, so a retry with staged objects is refused before the
// replica question is even asked. Nothing is promoted, nothing restored.
func TestFleetFileSeedRetryRefusesStaging(t *testing.T) {
	{
		r := fleetFileSeedRig(t, false)
		asked := r.ownReplica(t, true)
		r.writeMarker(t, r.id)
		staged := MovesPrefix(r.rt.Host) + "generations/a/snapshot"
		r.mirror.put(r.b.Cfg.Bucket, staged, "e1")
		fresh, err := r.b.Restore(context.Background(), r.rt)
		requireRefusal(t, fresh, err, "a copy of data already exists")
		if !reflect.DeepEqual(r.failed, []string{provision.SeedCodeCopyExists}) {
			t.Fatalf("failed = %q, want one copy-exists", r.failed)
		}
		if r.restored != 0 || r.objs.opens != 0 || *asked != 0 {
			t.Fatalf("restored %d, fetched %d, replica asked %d; want none", r.restored, r.objs.opens, *asked)
		}
		if got := r.keys(""); !reflect.DeepEqual(got, []string{staged}) {
			t.Fatalf("the bucket now holds %q; the staged object was promoted or dropped", got)
		}
		// With no replica either, the fresh fetch is refused the same way:
		// once placed, an ordinary wake would promote the staged copy over it.
		r2 := fleetFileSeedRig(t, false)
		r2.mirror.put(r2.b.Cfg.Bucket, staged, "e1")
		fresh, err = r2.b.Restore(context.Background(), r2.rt)
		requireRefusal(t, fresh, err, "a copy of data already exists")
		if r2.objs.opens != 0 || !reflect.DeepEqual(r2.failed, []string{provision.SeedCodeCopyExists}) {
			t.Fatalf("fresh placement over staging: fetched %d, failed %q", r2.objs.opens, r2.failed)
		}
	}
}

// R3-2, the other half: staging is empty at admission and an object lands
// there before the restore. The retry restore runs with promotion off, so
// the bucket is listed once, by admission, and the staged object is neither
// promoted nor dropped.
func TestFleetFileSeedRestoreOwnNeverPromotesStaging(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.writePlaced(t)
	staged := MovesPrefix(r.rt.Host) + "generations/a/snapshot"
	setKnob(t, &hasOwnReplica, func(context.Context, string, string, string) (bool, error) {
		r.mirror.put(r.b.Cfg.Bucket, staged, "e1") // after admission's listing
		return true, nil
	})
	fresh, err := r.b.Restore(context.Background(), r.rt)
	if err != nil || fresh {
		t.Fatalf("Restore = fresh %v, %v; want its own placement kept", fresh, err)
	}
	if want := []string{MovesPrefix(r.rt.Host)}; !reflect.DeepEqual(r.mirror.lists, want) {
		t.Fatalf("bucket listings = %q, want only admission's %q", r.mirror.lists, want)
	}
	if got := r.keys(""); !reflect.DeepEqual(got, []string{staged}) {
		t.Fatalf("the bucket now holds %q; the staged object was promoted or dropped", got)
	}
	if len(r.failed) != 0 {
		t.Fatalf("failed reported: %q", r.failed)
	}

	// The restore the retry runs, with nothing local to keep: staging off
	// reads the host's own prefix and never the bucket's staging prefix;
	// staging on (every other restore) promotes it, as it always did.
	for _, staging := range []bool{false, true} {
		r := fleetFileSeedRig(t, false)
		os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o700) // lease.Restore's own MkdirAll
		r.mirror.put(r.b.Cfg.Bucket, staged, "e1")
		fresh, err := r.b.restorePlainStaging(context.Background(), withSeedState(t, r.rt, seeds.StatePlaced), staging)
		if err != nil || fresh || r.restored != 1 {
			t.Fatalf("staging %v: fresh %v, %v, restored %d", staging, fresh, err, r.restored)
		}
		own := r.keys(r.b.Cfg.hibernatePrefix(r.rt.Host) + "/")
		if !staging && (len(r.mirror.lists) != 0 || len(own) != 0 || len(r.keys(MovesPrefix(r.rt.Host))) != 1) {
			t.Fatalf("staging off: listed %q, own prefix %q; want the staged copy neither read nor promoted", r.mirror.lists, own)
		}
		if staging && len(own) != 1 {
			t.Fatalf("staging on: own prefix %q; want the staged copy promoted", own)
		}
	}
}

// Slice 2 review P2-1: a fleet box whose door did not wire is still a fleet
// box. It has no seed reader and no reporter, and the fleet rules still
// hold: a replica it cannot prove is its own is never restored, the retry
// restore never promotes staging, and with no replica the placement fails
// at the missing reader. It never falls back to a region box's rules.
func TestMisWiredFleetBoxKeepsFleetRules(t *testing.T) {
	misWire := func(t *testing.T) *fleetSeedRig {
		r := fleetFileSeedRig(t, false)
		r.b.Seeds, r.b.OnSeedPlaced, r.b.OnSeedFailed = nil, nil, nil // wireSeedPlacement's early return
		return r
	}
	t.Run("a replica with no proof is not restored", func(t *testing.T) {
		r := misWire(t)
		r.ownReplica(t, true)
		fresh, err := r.b.Restore(context.Background(), r.rt)
		requireRefusal(t, fresh, err, "a copy of data already exists")
		if r.restored != 0 {
			t.Fatalf("restored %d: the marker check was skipped", r.restored)
		}
	})
	t.Run("staged objects refuse the wake", func(t *testing.T) {
		r := misWire(t)
		r.ownReplica(t, true)
		r.writePlaced(t)
		staged := MovesPrefix(r.rt.Host) + "generations/a/snapshot"
		r.mirror.put(r.b.Cfg.Bucket, staged, "e1")
		fresh, err := r.b.Restore(context.Background(), r.rt)
		requireRefusal(t, fresh, err, "a copy of data already exists")
		if got := r.keys(""); !reflect.DeepEqual(got, []string{staged}) {
			t.Fatalf("the bucket now holds %q: staging was promoted", got)
		}
	})
	t.Run("its own placement is kept with staging off", func(t *testing.T) {
		r := misWire(t)
		r.writePlaced(t)
		staged := MovesPrefix(r.rt.Host) + "generations/a/snapshot"
		setKnob(t, &hasOwnReplica, func(context.Context, string, string, string) (bool, error) {
			r.mirror.put(r.b.Cfg.Bucket, staged, "e1")
			return true, nil
		})
		if fresh, err := r.b.Restore(context.Background(), r.rt); err != nil || fresh {
			t.Fatalf("Restore = fresh %v, %v", fresh, err)
		}
		if len(r.mirror.lists) != 1 || !reflect.DeepEqual(r.keys(""), []string{staged}) {
			t.Fatalf("listed %q, bucket %q: the restore read staging", r.mirror.lists, r.keys(""))
		}
	})
	t.Run("no replica: no seed reader", func(t *testing.T) {
		r := misWire(t)
		fresh, err := r.b.Restore(context.Background(), r.rt)
		requireRefusal(t, fresh, err, "could not be read")
		if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
			t.Fatalf("a database is at the row's path: %v", err)
		}
	})
}

// Decision D7: a staging listing that fails is not an answer. The wake
// fails, nothing is reported, and nothing is read.
func TestFleetFileSeedStagingListErrorReportsNothing(t *testing.T) {
	for name, breakIt := range map[string]func(r *fleetSeedRig){
		"the listing fails":           func(r *fleetSeedRig) { r.mirror.failList = true },
		"no bucket reader on the box": func(r *fleetSeedRig) { r.b.Mirror = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := fleetFileSeedRig(t, false)
			asked := r.ownReplica(t, true)
			r.writeMarker(t, r.id)
			breakIt(r)
			fresh, err := r.b.Restore(context.Background(), r.rt)
			if err == nil || fresh {
				t.Fatalf("Restore = fresh %v, %v; want a failed wake", fresh, err)
			}
			if len(r.failed) != 0 || r.restored != 0 || r.objs.opens != 0 || *asked != 0 {
				t.Fatalf("failed %q, restored %d, fetched %d, replica asked %d; want nothing", r.failed, r.restored, r.objs.opens, *asked)
			}
		})
	}
}

// Design §3.6's last sentence: once placed, a fleet file seed's wakes are
// ordinary restores and staging behaves as it does today.
func TestFleetFileSeedOncePlacedPromotesStagingAsToday(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.rt = withSeedState(t, r.rt, seeds.StatePlaced)
	os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o700) // lease.Restore's own MkdirAll
	r.mirror.put(r.b.Cfg.Bucket, MovesPrefix(r.rt.Host)+"generations/a/snapshot", "e1")
	fresh, err := r.b.Restore(context.Background(), r.rt)
	if err != nil || fresh || r.restored != 1 || len(r.failed) != 0 {
		t.Fatalf("Restore = fresh %v, %v, restored %d, failed %q", fresh, err, r.restored, r.failed)
	}
	if got := r.keys(r.b.Cfg.hibernatePrefix(r.rt.Host) + "/"); len(got) != 1 {
		t.Fatalf("own prefix = %q; want the staged replica promoted", got)
	}
}

// Paul's ruling after Task 10's review round 3: a fleet file seed needs a
// nested box. A flat customer-fleet box refuses it as every box refuses
// every seed flat: the same sentence, nothing fetched, nothing listed,
// nothing reported, nothing at the row's path. The seed stays ready.
func TestFlatFleetBoxRefusesFileSeed(t *testing.T) {
	r := fleetFileSeedRig(t, true)
	if l, _ := r.b.Layout(r.rt); l != LayoutFlat {
		t.Fatalf("the rig's row classifies as %v, want flat", l)
	}
	for _, own := range []bool{false, true} { // with a replica of its own, too
		r.ownReplica(t, own)
		r.writeMarker(t, r.id)
		fresh, err := r.b.Restore(context.Background(), r.rt)
		requireRefusal(t, fresh, err, "this box does not run instances nested.")
		if r.objs.opens != 0 || r.restored != 0 || len(r.failed) != 0 || len(r.placed) != 0 || len(r.mirror.lists) != 0 {
			t.Fatalf("fetched %d, restored %d, reported %q, placed %q, listed %q; want none", r.objs.opens, r.restored, r.failed, r.placed, r.mirror.lists)
		}
		if _, err := os.Lstat(r.rt.DBPath); !os.IsNotExist(err) {
			t.Fatalf("a database is at the flat path: %v", err)
		}
	}
	// A nested fleet box places it.
	n := fleetFileSeedRig(t, false)
	if l, _ := n.b.Layout(n.rt); l != LayoutNested {
		t.Fatalf("the nested rig's row classifies as %v", l)
	}
	if fresh, err := n.b.Restore(context.Background(), n.rt); err != nil || fresh {
		t.Fatalf("nested: Restore = fresh %v, %v; want the seed placed", fresh, err)
	}
	if m, _ := os.ReadFile(n.rt.DBPath + SeedMarkerSuffix); strings.TrimSpace(string(m)) != n.id {
		t.Fatalf("marker = %q, want %s", m, n.id)
	}
	// Claim control refuses on a fleet as anywhere, and so does a row that
	// is neither flat nor nested.
	c := fleetFileSeedRig(t, false)
	c.b.ClaimArmed = true
	fresh, err := c.b.Restore(context.Background(), c.rt)
	requireRefusal(t, fresh, err, "claim control")
	f := fleetFileSeedRig(t, false)
	f.rt.Socket = filepath.Join(t.TempDir(), "x.sock")
	fresh, err = f.b.Restore(context.Background(), f.rt)
	requireRefusal(t, fresh, err, "nested")
	for _, x := range []*fleetSeedRig{c, f} {
		if x.objs.opens != 0 || len(x.failed) != 0 {
			t.Fatalf("a refused wake fetched %d and reported %q", x.objs.opens, x.failed)
		}
	}
}

func TestFlatNonFleetBoxStillRefuses(t *testing.T) {
	r := fleetFileSeedRig(t, true)
	r.b.CustomerFleet = false
	fresh, err := r.b.Restore(context.Background(), r.rt)
	requireRefusal(t, fresh, err, "nested")
	if r.objs.opens != 0 || len(r.failed) != 0 || len(r.mirror.lists) != 0 {
		t.Fatalf("fetched %d, reported %q, listed %q; want none", r.objs.opens, r.failed, r.mirror.lists)
	}
}

// Off a fleet a file seed is a --from seed to the box, exactly as before
// this change: no staging listing, no marker rule, no report, and a
// mismatch is a failed wake that is retried.
func TestRegionFileSeedPlacementUnchanged(t *testing.T) {
	r := fleetFileSeedRig(t, false)
	r.b.CustomerFleet = false
	r.ownReplica(t, true) // a replica with no marker restores, as today
	r.mirror.put(r.b.Cfg.Bucket, MovesPrefix(r.rt.Host)+"generations/a/snapshot", "e1")
	os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o700)
	fresh, err := r.b.Restore(context.Background(), r.rt)
	if err != nil || fresh || r.restored != 1 || len(r.failed) != 0 {
		t.Fatalf("Restore = fresh %v, %v, restored %d, failed %q", fresh, err, r.restored, r.failed)
	}
	m := fleetFileSeedRig(t, false)
	m.b.CustomerFleet = false
	m.objs.body[m.id] = m.objs.body[m.id][:100]
	fresh, err = m.b.Restore(context.Background(), m.rt)
	requireRefusal(t, fresh, err, "length or sha256")
	if len(m.failed) != 0 || len(m.mirror.lists) != 0 {
		t.Fatalf("a region box reported %q and listed %q", m.failed, m.mirror.lists)
	}
	// A check that fails, for any cause, is the same sentence and the same
	// retried wake it always was.
	for _, cause := range []error{&os.PathError{Op: "read", Path: "snapshot", Err: syscall.EIO}, fmt.Errorf("check: %w", lease.ErrCheckFailed)} {
		c := fleetFileSeedRig(t, false)
		c.b.CustomerFleet = false
		setKnob(t, &checkSeedDB, func(context.Context, string) error { return cause })
		fresh, err = c.b.Restore(context.Background(), c.rt)
		requireRefusal(t, fresh, err, "the snapshot is not a database that passes an integrity check.")
		if len(c.failed) != 0 {
			t.Fatalf("a region box reported %q", c.failed)
		}
	}
}

// snapshotWith is a small valid database holding one table named table, so
// two seeds' snapshots differ.
func snapshotWith(t *testing.T, table string) (body []byte, sha string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "snap.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("create table " + table + "(x)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	body, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:])
}

// Review focus 1 (R2-2), deterministic, over the real placement, the real
// purge and the real rollback. The replica uploads, the placed report
// fails, and the member deletes. The row goes; the next pass purges the
// box, finds the replica and holds the hostname; with the prefix emptied
// the pass after it reports rolledback. A second seed at the hostname then
// places its own snapshot, not the first seed's data.
func TestFleetFileSeedInterruptedPlacementHoldsHostname(t *testing.T) {
	ctx := context.Background()
	const host = "shop.example.com"
	store := release.NewDirStore(t.TempDir())
	acct := domains.Sqid(2)
	manifest, _ := json.Marshal(map[string]any{"id": 2, "sqid": acct, "name": "Shop", "created_at": "2026-08-02T09:00:00Z"})
	if _, err := store.Put(ctx, domains.AccountManifestKey(acct), manifest, ""); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	b := testExecBackend(t)
	b.CustomerFleet = true
	b.Cfg.Prefix = "instances"
	bucket := newFakeMirrorStore() // the fleet's own bucket: replica and staging
	b.Mirror = bucket
	objs := &fakeSeedObjects{body: map[string][]byte{}}
	b.Seeds = objs
	replicaPrefix := provision.FleetSeedReplicaPrefix(b.Cfg.Prefix, host)
	setKnob(t, &hasOwnReplica, func(ctx context.Context, bkt, prefix, _ string) (bool, error) {
		got, err := bucket.List(ctx, bkt, prefix+"/")
		return len(got) != 0, err
	})
	setKnob(t, &restoreReplica, func(context.Context, string, string, string, string) (bool, error) {
		t.Error("a replica was restored: the first seed's data came back")
		return false, errors.New("no restore in this test")
	})

	// The console's door, as slice 3 builds it: failed records the reason,
	// placed is unreachable, and rolledback is only noted here (the test
	// plays the console's finish itself).
	var reports []string
	placedErr := errors.New("door unreachable")
	report := func(ctx context.Context, a, app, h, id, op, code, held string) error {
		reports = append(reports, strings.TrimSpace(op+" "+code+" "+held))
		switch op {
		case provision.FleetSeedPlaced:
			return placedErr
		case provision.FleetSeedFailed:
			_, err := provision.SetRecordSeed(ctx, store, a, app, h, provision.SeedFail(id, code, held))
			return err
		}
		return nil
	}
	b.OnSeedPlaced = func(ctx context.Context, a, app, h, id string) error {
		return report(ctx, a, app, h, id, provision.FleetSeedPlaced, "", "")
	}
	b.OnSeedFailed = func(ctx context.Context, a, app, h, id, code string) error {
		return report(ctx, a, app, h, id, provision.FleetSeedFailed, code, "")
	}
	fenced, gen := false, uint64(0)
	hooks := &provision.SeedHooks{
		Data:         release.NewDirStore(t.TempDir()),
		NextFenceGen: func() (uint64, error) { gen++; return gen, nil },
		FenceForRollback: func(context.Context, string, uint64) (bool, error) {
			fenced = true
			return true, nil
		},
		LiftFence: func(string, uint64) { fenced = false },
		RemoveLocal: func(rt registry.Route) error {
			if !fenced {
				t.Error("purged while the host was not fenced")
			}
			return b.PurgeSeedLocalFor(rt)
		},
		LocalSeedID:   ReadSeedMarker,
		RetireKey:     RetireSeedKey,
		DeleteReplica: func(context.Context, string) error { return errors.New("a fleet box deletes no replica") },
		Fleet: &provision.FleetSeedHooks{
			Report:        report,
			ReplicaPrefix: b.Cfg.Prefix,
			ListPrefix: func(ctx context.Context, prefix string) ([]string, error) {
				got, err := bucket.List(ctx, b.Cfg.Bucket, prefix)
				var keys []string
				for k := range got {
					keys = append(keys, k)
				}
				return keys, err
			},
		},
	}
	cfg := provision.ReconcileConfig{Region: "fleet/pi", FleetBox: "pi-1", DataDir: b.DataDir, Seeds: hooks,
		Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	pass := func() {
		t.Helper()
		if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
			t.Fatal(err)
		}
	}
	seedRecord := func(table string, at time.Time) (provision.Record, []byte) {
		t.Helper()
		body, sha := snapshotWith(t, table)
		id, _ := seeds.NewID()
		objs.body[id] = body
		rec := provision.Record{Schema: 1, Account: acct, App: "shop", Host: host, Slug: "shop", Channel: "stable", Region: "fleet/pi", CreatedAt: at,
			Seed: &provision.SeedSource{ID: id, Kind: seeds.KindFile, State: seeds.StateReady, SHA256: sha, Bytes: int64(len(body)), By: "t", At: at}}
		if err := provision.CreateRecord(ctx, store, rec); err != nil {
			t.Fatal(err)
		}
		return rec, body
	}
	row := func() registry.Route {
		t.Helper()
		rt, err := reg.Get(host)
		if err != nil || rt == nil {
			t.Fatalf("no row for %s: %v", host, err)
		}
		return *rt
	}
	dbAt := provision.NestedDBPath(b.DataDir, host) // the row's database: nested, the only layout a fleet file seed takes

	// The first seed is minted nested, placed, and its replica uploads.
	first, firstBody := seedRecord("first", time.Now().UTC().Add(-time.Hour))
	pass()
	rt := row()
	if rt.DBPath != dbAt {
		t.Fatalf("minted at %s, want the nested path %s", rt.DBPath, dbAt)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh {
		t.Fatalf("placing the first seed: fresh %v, %v", fresh, err)
	}
	if got, _ := os.ReadFile(dbAt); !bytes.Equal(got, firstBody) {
		t.Fatal("the first seed's snapshot is not at the row's path")
	}
	bucket.put(b.Cfg.Bucket, replicaPrefix+"generations/g1/0000000000000001.ltx", "e1")
	// The placed report is lost.
	if err := b.SeedPlaced(ctx, rt, &syncRep{}); !errors.Is(err, placedErr) {
		t.Fatalf("SeedPlaced = %v, want the door's failure", err)
	}
	// The member deletes: the console aborts the seed.
	if _, err := provision.SetRecordSeed(ctx, store, acct, "shop", host, provision.SeedAbort(first.Seed.ID)); err != nil {
		t.Fatal(err)
	}
	reports = nil

	pass() // the row goes first
	if got, _ := reg.Get(host); got != nil {
		t.Fatalf("the aborted seed's row is still up: %+v", got)
	}
	if _, err := os.Lstat(dbAt); err != nil {
		t.Fatalf("the database went with the row: %v", err)
	}
	if len(reports) != 0 {
		t.Fatalf("the row's pass reported %q", reports)
	}

	pass() // purge, find the replica, hold
	for _, p := range []string{dbAt, dbAt + SeedMarkerSuffix} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived the purge: %v", p, err)
		}
	}
	if want := []string{"failed copy-in-storage replica"}; !reflect.DeepEqual(reports, want) {
		t.Fatalf("reports = %q, want %q", reports, want)
	}
	held, err := provision.GetRecord(ctx, store, acct, "shop", host)
	if err != nil || held.Seed.State != seeds.StateAborted || held.Seed.Reason != provision.SeedCodeCopyInStorage {
		t.Fatalf("record = %+v, %v; want aborted, holding the hostname, with the reason", held.Seed, err)
	}
	pass() // and again: still held
	if len(reports) != 2 || reports[1] != "failed copy-in-storage replica" {
		t.Fatalf("reports = %q; want the hostname still held", reports)
	}

	// The fleet owner empties the host's replica prefix.
	for k := range bucket.buckets[b.Cfg.Bucket] {
		if strings.HasPrefix(k, replicaPrefix) {
			bucket.Delete(ctx, b.Cfg.Bucket, k)
		}
	}
	reports = nil
	pass()
	if want := []string{"rolledback"}; !reflect.DeepEqual(reports, want) {
		t.Fatalf("reports = %q, want %q", reports, want)
	}
	if fenced {
		t.Fatal("the rollback left its fence")
	}

	// The console finishes the record, and a second seed takes the hostname.
	if err := provision.DeleteRecord(ctx, store, acct, "shop", host); err != nil {
		t.Fatal(err)
	}
	second, secondBody := seedRecord("second", time.Now().UTC())
	if bytes.Equal(firstBody, secondBody) {
		t.Fatal("the two snapshots are the same bytes; the test proves nothing")
	}
	pass()
	rt = row()
	opens := objs.opens
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh {
		t.Fatalf("placing the second seed: fresh %v, %v", fresh, err)
	}
	if got, _ := os.ReadFile(rt.DBPath); !bytes.Equal(got, secondBody) {
		t.Fatal("the second seed's database is not its own snapshot")
	}
	if m, _ := os.ReadFile(rt.DBPath + SeedMarkerSuffix); strings.TrimSpace(string(m)) != second.Seed.ID {
		t.Fatalf("marker = %q, want the second seed %s", m, second.Seed.ID)
	}
	if objs.opens != opens+1 || objs.opened[len(objs.opened)-1] != acct+"/shop/"+host+"/"+second.Seed.ID {
		t.Fatalf("the second placement opened %q", objs.opened)
	}
}
