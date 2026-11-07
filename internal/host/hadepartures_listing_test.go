package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
)

type listedScanReader struct {
	*scanReader
	lists int
	err   error
	omit  bool
	extra []string
}

func (r *listedScanReader) ListLocks(_ context.Context, _, root string) (map[string]bool, error) {
	r.lists++
	keys := map[string]bool{}
	if !r.omit {
		for key := range r.views {
			keys[root+"/"+key] = true
		}
	}
	for _, host := range r.extra {
		keys[root+"/"+host] = true
	}
	return keys, r.err
}

func (r *listedScanReader) ReadLock(ctx context.Context, bucket, prefix string) (hafresh.View, error) {
	return r.scanReader.ReadLock(ctx, bucket, path.Base(prefix))
}

func listedRig(x *scanRig, root string) *listedScanReader {
	x.c.cfg.Prefix = func(host string) string { return activator.HibernatePrefix(root, host) }
	r := &listedScanReader{scanReader: x.locks}
	x.c.cfg.NewReader = func(context.Context, string) (DepartureLockReader, error) { return r, nil }
	return r
}

func TestDepartureLockListingPages(t *testing.T) {
	x := newScanRig(t, 260)
	for _, h := range x.inv.Records[128:259] {
		delete(x.locks.views, h.Host)
	}
	l := listedRig(x, "instances")
	for i, want := range []int{128, 129, 257, 258} {
		x.pass(t)
		if x.locks.reads != want || l.lists != i/2+1 {
			t.Fatalf("page %d: reads=%d lists=%d", i, x.locks.reads, l.lists)
		}
	}
	row, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || row.Phase != "complete" {
		t.Fatal(row, err)
	}
}

func TestDepartureLockListing(t *testing.T) {
	for _, mode := range []string{"sparse", "empty", "failed", "seen", "catchup"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 260)
			for _, h := range x.inv.Records[1:] {
				delete(x.locks.views, h.Host)
			}
			if mode == "empty" {
				delete(x.locks.views, x.inv.Records[0].Host)
			}
			l := listedRig(x, "instances")
			logs := 0
			x.c.cfg.Logf = func(format string, _ ...any) {
				if strings.Contains(format, "lock_list_fallback") {
					logs++
				}
			}
			if mode == "failed" {
				l.err = errors.New("AccessDenied")
			}
			x.pass(t)
			if l.lists != 1 {
				t.Fatal("listing not taken once", l.lists)
			}
			if mode == "seen" {
				l.omit = true
			}
			if mode == "catchup" {
				h := x.inv.Records[259]
				x.inv.Records[259].Revision = "changed"
				marker := hafresh.Marker{V: 1, Box: x.d.Box.Ref, IID: x.d.Box.InstanceID, Lifetime: h.Lifetime}
				x.locks.views[h.Host] = hafresh.View{ETag: "late", Lock: hafresh.Lock{Generation: 1, Owner: hafresh.MarkerOwner(marker), Release: &marker, ExpiresAt: time.Unix(0, 0)}}
			}
			for i := 0; i < 24; i++ {
				x.pass(t)
				row, err := x.r.Departure(t.Context(), x.d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if row.Phase == "complete" {
					break
				}
			}
			row, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil || row.Phase != "complete" {
				t.Fatal(row, err)
			}
			switch mode {
			case "failed":
				if x.locks.reads != 520 || l.lists != 2 || logs != 2 {
					t.Fatalf("fallback reads=%d lists=%d logs=%d", x.locks.reads, l.lists, logs)
				}
			case "empty":
				if x.locks.reads != 0 || l.lists != 2 {
					t.Fatal(x.locks.reads, l.lists)
				}
			case "catchup":
				if x.imports != 2 {
					t.Fatal("new lock missed on rescan", x.imports)
				}
			default:
				if x.locks.reads != 2 || l.lists != 2 {
					t.Fatal(x.locks.reads, l.lists)
				}
			}
		})
	}
}

func TestDepartureG3FiveMinutes(t *testing.T) {
	for _, tc := range []struct {
		released bool
		live     int
	}{{false, 0}, {true, 0}, {false, 80}, {true, 80}} {
		released := tc.released
		t.Run(fmt.Sprintf("released=%v/live=%d", released, tc.live), func(t *testing.T) {
			x := newG3Departure(t, 260)
			for i := 1; i < len(x.records); i++ {
				rec := x.records[i]
				rec.HA = false
				if i <= tc.live {
					rec.Region = ""
				}
				_, tag, err := x.store.Get(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host))
				if err != nil {
					t.Fatal(err)
				}
				if err = provision.UpdateRecord(t.Context(), x.store, rec, tag); err != nil {
					t.Fatal(err)
				}
				x.records[i] = rec
			}
			x.expiry = x.start.Add(-time.Second)
			x.putLock(t, x.dead, 5, x.expiry)
			if released {
				entry, _ := provision.LifetimeEntryOf(x.records[0])
				raw, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: x.dead.Ref, IID: x.dead.InstanceID, Lifetime: entry.ID})
				x.fx.PutLock("instances/"+x.records[0].Host, raw)
			}
			for i := 1; i <= tc.live; i++ {
				rec := x.records[i]
				lock := hafresh.Lock{Generation: 5, Owner: hafresh.OwnerFor(hafresh.Self{Ref: x.peer.Ref, IID: x.peer.InstanceID}, 1, true), ExpiresAt: x.start.Add(time.Hour)}
				if i%2 == 0 {
					entry, _ := provision.LifetimeEntryOf(rec)
					lock.Release = &hafresh.Marker{V: 1, Box: x.peer.Ref, IID: x.peer.InstanceID, Lifetime: entry.ID}
					lock.Owner = hafresh.MarkerOwner(*lock.Release)
					lock.ExpiresAt = time.Unix(0, 0)
				}
				raw, _ := json.Marshal(lock)
				x.fx.PutLock("instances/"+rec.Host, raw)
			}
			ids := []string{x.id}
			keys := []string{x.edgesKey}
			for i := 3; i <= 4; i++ {
				b := hadeparture.Box{Account: x.dead.Account, Scope: x.dead.Scope, InstanceID: fmt.Sprintf("i-%d123456789abcdef0", i)}
				b.Ref = groupReferenceOf(b.Account, b.InstanceID)
				_, raw := x.signer.Record(t, b.Ref, b.Account, b.Scope.CloudRegion, b.InstanceID)
				if _, err := x.store.Put(t.Context(), boxid.Key(b.Ref), raw, ""); err != nil {
					t.Fatal(err)
				}
				key := "control/edges/" + b.Ref + ".json"
				// Unchanged, enrolled revisions use the real completion read/delete.
				tag, err := x.store.Put(t.Context(), key, []byte(`{"box":"`+b.Ref+`"}`), "")
				if err != nil {
					t.Fatal(err)
				}
				obs, err := x.c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: b, EdgesKey: key, EdgesETag: tag})
				if err != nil {
					t.Fatal(err)
				}
				if err = x.c.Enqueue(t.Context(), obs); err != nil {
					t.Fatal(err)
				}
				if err = x.c.record(t.Context(), hadeparture.Message{ID: b.InstanceID, Body: terminationHint(b.InstanceID), Receipt: x.queue.queue}); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, departureID(x.c.cfg.DeploymentBucket, obs.Box))
				keys = append(keys, key)
			}
			rows, err := x.a.Registry.PendingDepartures(t.Context(), x.now, 10)
			if err != nil || len(rows) != 3 {
				t.Fatalf("pending=%d %v", len(rows), err)
			}
			for _, row := range rows {
				if row.ProofDigest == "" || row.ProofKey == "" {
					t.Fatal("missing termination proof")
				}
			}
			requestStart := len(x.fx.Requests())
			for !x.now.After(x.start.Add(5 * time.Minute)) {
				// One unrelated write every 30 seconds, including between scan slots.
				rec := x.records[1]
				key := provision.RecordKey(rec.Account, rec.App, rec.Host)
				raw, tag, err := x.store.Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = x.store.Put(t.Context(), key, append(raw, '\n'), tag); err != nil {
					t.Fatal(err)
				}
				x.reconcile(t)
				if err = x.c.step(t.Context()); err != nil {
					t.Fatal(err)
				}
				complete := true
				for _, id := range ids {
					row, err := x.a.Registry.Departure(t.Context(), id)
					if err != nil {
						t.Fatal(err)
					}
					if row.LastError == "blocked" || row.RetryCount != 0 {
						t.Fatalf("churn blocked: %+v", row)
					}
					complete = complete && row.Phase == "complete"
				}
				if complete {
					break
				}
				x.now = x.now.Add(30 * time.Second)
			}
			if x.now.After(x.start.Add(5 * time.Minute)) {
				t.Fatal("departures missed five-minute deadline")
			}
			for _, key := range keys {
				if _, _, err := x.store.Get(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("edges retained", key, err)
				}
			}
			if _, _, acks := x.queue.counts(); acks != 3 {
				t.Fatal("receipts not acked", acks)
			}
			if x.pages != 0 {
				t.Fatal("churn paged", x.pages)
			}
			lists, unrelatedReads := 0, 0
			for _, req := range x.fx.Requests()[requestStart:] {
				if req == "LIST instances/" {
					lists++
				}
				if strings.HasPrefix(req, "GET instances/g3-") && strings.HasSuffix(req, "/lock.json") && req != "GET instances/"+x.records[0].Host+"/lock.json" {
					unrelatedReads++
				}
			}
			if lists != 6 || unrelatedReads != 6*tc.live {
				t.Fatalf("lists=%d unrelated lock reads=%d", lists, unrelatedReads)
			}
			timer, err := x.a.Registry.GetTimer(x.records[0].Host, "reminder")
			if err != nil || timer == nil || timer.Registration != "original" {
				t.Fatal("wake not adopted", timer, err)
			}
			t.Logf("three departures completed and acked in %s; %d listings, %d unrelated lock reads", x.now.Sub(x.start), lists, unrelatedReads)
		})
	}
}

func TestDepartureG3ListingDenied(t *testing.T) {
	x := newG3Departure(t, 65)
	x.expiry = x.start.Add(-time.Second)
	x.putLock(t, x.dead, 5, x.expiry)
	logs := 0
	x.c.cfg.Logf = func(format string, _ ...any) {
		if strings.Contains(format, "lock_list_fallback") {
			logs++
		}
	}
	for range 8 {
		x.fx.FailNext("LIST", http.StatusForbidden)
		if err := x.c.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if x.row(t).Phase == "complete" {
			break
		}
		x.now = x.row(t).NextAttempt
	}
	if x.row(t).Phase != "complete" || logs != 2 || x.pages != 0 {
		t.Fatalf("fallback: phase=%s logs=%d pages=%d", x.row(t).Phase, logs, x.pages)
	}
	reads := 0
	for _, req := range x.fx.Requests() {
		if req == "GET instances/"+x.records[64].Host+"/lock.json" {
			reads++
		}
	}
	if reads != 2 {
		t.Fatal("fallback did not walk complete inventory twice", reads)
	}
}

func TestDepartureG3PrefixSafety(t *testing.T) {
	for _, root := range []string{"fleet", ""} {
		for _, released := range []bool{false, true} {
			t.Run(fmt.Sprintf("root=%s/released=%v", root, released), func(t *testing.T) {
				x := newG3Departure(t, 65, root)
				if released {
					entry, _ := provision.LifetimeEntryOf(x.records[0])
					raw, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: x.dead.Ref, IID: x.dead.InstanceID, Lifetime: entry.ID})
					x.fx.PutLock(x.c.cfg.Prefix(x.records[0].Host), raw)
				}
				logs := 0
				x.c.cfg.Logf = func(format string, _ ...any) {
					if strings.Contains(format, "lock_list_fallback") {
						logs++
					}
				}
				for range 12 {
					if err := x.c.step(t.Context()); err != nil {
						t.Fatal(err)
					}
					_, _, edgeErr := x.store.Get(t.Context(), x.edgesKey)
					if errors.Is(edgeErr, os.ErrNotExist) {
						timer, err := x.a.Registry.GetTimer(x.records[0].Host, "reminder")
						if err != nil || timer == nil || timer.Registration != "original" {
							t.Fatal("deleted before adoption", timer, err)
						}
						if !released && !x.now.After(x.expiry) {
							t.Fatal("deleted before expiry")
						}
						break
					}
					if edgeErr != nil {
						t.Fatal(edgeErr)
					}
					x.now = x.row(t).NextAttempt
				}
				if x.row(t).Phase != "complete" {
					t.Fatal("did not complete", x.row(t))
				}
				lists := 0
				for _, req := range x.fx.Requests() {
					if req == "LIST "+root+"/" {
						lists++
					}
				}
				if root == "" && (lists != 0 || logs < 2) || root != "" && (lists < 2 || logs != 0) {
					t.Fatalf("prefix gate: lists=%d fallbacks=%d", lists, logs)
				}
			})
		}
	}
}

func TestDepartureLockListingPrefixMismatch(t *testing.T) {
	x := newScanRig(t, 260)
	l := listedRig(x, "fleet")
	prefix := x.c.cfg.Prefix
	x.c.cfg.Prefix = func(host string) string {
		if host == x.inv.Records[259].Host {
			return "other/" + host
		}
		return prefix(host)
	}
	logs := 0
	x.c.cfg.Logf = func(format string, _ ...any) {
		if strings.Contains(format, "lock_list_fallback") {
			logs++
		}
	}
	for range 18 {
		x.pass(t)
	}
	if l.lists != 0 || logs != 2 || x.imports != 260 || x.locks.reads != 520 {
		t.Fatalf("mismatch: lists=%d logs=%d imports=%d reads=%d", l.lists, logs, x.imports, x.locks.reads)
	}
}

func TestDepartureLockListingResume(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			x := newScanRig(t, 260)
			l := listedRig(x, "fleet")
			if !restart {
				x.locks.err = errors.New("unavailable")
			}
			x.pass(t)
			if l.lists != 1 {
				t.Fatal(l.lists)
			}
			if restart {
				x.c = &Controller{cfg: x.c.cfg, evidence: x.c.evidence}
			}
			x.locks.err = nil
			x.pass(t)
			if l.lists != 2 {
				t.Fatal("resumed without relisting", l.lists)
			}
			scan, err := x.r.DepartureScan(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(scan)
			if err != nil || strings.Contains(string(raw), "LockPrefixes") || strings.Contains(string(raw), "LocksListed") {
				t.Fatal("listing persisted", string(raw), err)
			}
		})
	}
}
