package console

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The concurrent readers of hotreads.go and lifetimes_read.go against the
// sequential readers they stand in for, over the perf fixture's real store
// (the S3 client over the fake): the same answer, and the same requests.

// TestListRecordsCompleteMatchesProvision: the console's concurrent record
// listing answers what provision.ListRecordsCompleteJudged answers, judged
// and unjudged, capped and not, over a valid record, one its slot no longer
// vouches for, a tombstone, a corrupt body and a malformed slot, and makes
// the same number of requests.
func TestListRecordsCompleteMatchesProvision(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	ctx := context.Background()
	st, acct, app := fx.srv.cfg.Releases, fx.sqid, "kass"
	now := time.Now()
	put := func(key string, v any) {
		t.Helper()
		body, ok := v.([]byte)
		if !ok {
			var err error
			if body, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fx.rel.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	rec := func(host string) provision.Record {
		return provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: app, Account: acct,
			Channel: "stable", Region: "ie", CreatedAt: now, CreatedBy: "paul@keymail.dev"}
	}
	for i := range 3 {
		put(provision.RecordKey(acct, app, fmt.Sprintf("ok%d.example.com", i)), rec(fmt.Sprintf("ok%d.example.com", i)))
	}
	// Another app holds this host's slot: the record is stale.
	put(provision.RecordKey(acct, app, "stale.example.com"), rec("stale.example.com"))
	put(provision.HostIncarnationKey("stale.example.com"),
		provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: acct, App: "other"})
	// A tombstone.
	gone := rec("gone.example.com")
	gone.Retired = true
	put(provision.RecordKey(acct, app, "gone.example.com"), gone)
	// A body that will not decode, and a slot that will not.
	put(provision.RecordKey(acct, app, "corrupt.example.com"), []byte("{not json"))
	put(provision.RecordKey(acct, app, "badslot.example.com"), rec("badslot.example.com"))
	put(provision.HostIncarnationKey("badslot.example.com"), []byte("{not json"))

	type answer struct {
		Hosts     []string
		Truncated bool
		Skipped   []string
	}
	hostsOf := func(recs []provision.Record) []string {
		var out []string
		for _, r := range recs {
			out = append(out, r.Host)
		}
		return out
	}
	for _, judged := range []bool{false, true} {
		for _, max := range []int{instanceListMax, 4, 0} {
			t.Run(fmt.Sprintf("judged=%v/max=%d", judged, max), func(t *testing.T) {
				var j *provision.LifetimeJudge
				jctx := ctx
				if judged {
					j = provision.NewLifetimeJudge()
					jctx = provision.WithLifetimes(ctx, j)
				}
				s0, _ := lat.Calls()
				wantRecs, wantTrunc, wantSkipped, err := provision.ListRecordsCompleteJudged(ctx, st, j, acct, app, max)
				if err != nil {
					t.Fatal(err)
				}
				s1, _ := lat.Calls()
				gotRecs, gotTrunc, gotSkipped, err := fx.srv.listRecordsComplete(jctx, acct, app, max)
				if err != nil {
					t.Fatal(err)
				}
				s2, _ := lat.Calls()
				want := answer{hostsOf(wantRecs), wantTrunc, wantSkipped}
				got := answer{hostsOf(gotRecs), gotTrunc, gotSkipped}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("console listing = %+v, provision = %+v", got, want)
				}
				if !reflect.DeepEqual(gotRecs, wantRecs) {
					t.Errorf("records differ:\nconsole   %+v\nprovision %+v", gotRecs, wantRecs)
				}
				if s2-s1 != s1-s0 {
					t.Errorf("console listing made %d S3 requests, provision %d", s2-s1, s1-s0)
				}
				// The fixture's cases are live: judged, the stale record and
				// the tombstone are dropped and the corrupt body and the
				// malformed slot skipped; unjudged, the tombstone and the
				// corrupt body are skipped.
				live := []string{"corrupt.example.com", "gone.example.com"}
				if judged {
					live = []string{"badslot.example.com", "corrupt.example.com"}
				}
				if max == instanceListMax && !reflect.DeepEqual(want.Skipped, live) {
					t.Errorf("provision skipped %v, want %v: the fixture no longer tests what it says", want.Skipped, live)
				}
			})
		}
	}
}

// putBoxReport writes a raw body as a box report, past status.WriteBox's
// own checks, as a misbehaving box could.
func putBoxReport(t *testing.T, fx *consoleFixture, key string, body []byte) {
	t.Helper()
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

// TestLoadBoxesConcurrentlyMatchesStatus: loadBoxesConcurrently answers
// what status.LoadBoxesComplete answers (the reports, their order and the
// completeness) with the same number of requests, on the platform prefix
// (two listing pages, gone reports past the horizon) and a fleet's, with a
// corrupt and an oversized report among them.
func TestLoadBoxesConcurrentlyMatchesStatus(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	ctx := context.Background()
	putBoxReport(t, fx, "status/boxes/zz-corrupt.json", []byte("{not json"))
	putBoxReport(t, fx, "status/boxes/zz-huge.json", []byte(`{"label":"zz-huge","name":"`+strings.Repeat("x", 1<<20)+`"}`))
	for _, prefix := range []string{"", "fleets/fleet-a/"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			var st release.Store = fx.srv.cfg.Releases
			if prefix != "" {
				st = release.NewPrefixStore(st, prefix)
			}
			s0, _ := lat.Calls()
			want, wantComplete, wantErr := status.LoadBoxesComplete(ctx, st)
			s1, _ := lat.Calls()
			got, gotComplete, gotErr := loadBoxesConcurrently(ctx, st)
			s2, _ := lat.Calls()
			if !reflect.DeepEqual(got, want) || gotComplete != wantComplete || (gotErr == nil) != (wantErr == nil) {
				t.Errorf("concurrent = %d boxes, complete %v, err %v; status = %d boxes, complete %v, err %v",
					len(got), gotComplete, gotErr, len(want), wantComplete, wantErr)
			}
			if s2-s1 != s1-s0 {
				t.Errorf("concurrent load made %d S3 requests, status %d", s2-s1, s1-s0)
			}
			if len(want) == 0 {
				t.Error("the fixture has no box report here: it tests nothing")
			}
			if prefix == "" && wantComplete {
				t.Error("the corrupt and oversized reports should make the platform's read incomplete")
			}
		})
	}
}

// TestEdgesReadsConcurrentlyMatch: the edges snapshot and the edge address
// fold, read concurrently, answer what their sequential readers answer,
// with the same number of requests.
func TestEdgesReadsConcurrentlyMatch(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	ctx := context.Background()
	if _, err := fx.rel.Put(ctx, "control/edges/zz-unversioned.json", []byte(`{"box":"zz"}`), ""); err != nil {
		t.Fatal(err)
	}
	st := fx.srv.cfg.Releases
	s0, _ := lat.Calls()
	want, wantErr := readEdgesSnapshot(ctx, st)
	s1, _ := lat.Calls()
	got, gotErr := readEdgesSnapshotConcurrently(ctx, st)
	s2, _ := lat.Calls()
	if !reflect.DeepEqual(got, want) || (gotErr == nil) != (wantErr == nil) {
		t.Errorf("edges snapshot: concurrent = %+v (%v), sequential = %+v (%v)", got, gotErr, want, wantErr)
	}
	if s2-s1 != s1-s0 {
		t.Errorf("edges snapshot: concurrent read made %d S3 requests, sequential %d", s2-s1, s1-s0)
	}
	if len(want.Files) < len(perfFlagshipBoxes) || want.Complete {
		t.Errorf("edges snapshot: %d files, complete %v; want every seeded box and incomplete for the unversioned file", len(want.Files), want.Complete)
	}

	now := time.Now()
	s0, _ = lat.Calls()
	wantIPs := edgesfile.EdgeIPs(ctx, st, nil, now)
	s1, _ = lat.Calls()
	gotIPs := fx.srv.realFoldEdgeIPs(ctx)
	s2, _ = lat.Calls()
	wantSorted := slices.Sorted(slices.Values(wantIPs))
	if !reflect.DeepEqual(gotIPs, wantSorted) || len(wantIPs) == 0 {
		t.Errorf("edge fold: concurrent = %v, sequential = %v (want at least one address)", gotIPs, wantSorted)
	}
	if s2-s1 != s1-s0 {
		t.Errorf("edge fold: concurrent read made %d S3 requests, sequential %d", s2-s1, s1-s0)
	}
}

// TestForEachLimitRaisesAPanicOnTheCaller: a panic in one task reaches the
// caller once the workers have returned, as it would have in sequence.
func TestForEachLimitRaisesAPanicOnTheCaller(t *testing.T) {
	var ran atomic.Int32
	func() {
		defer func() {
			if v := recover(); v != "task 7" {
				t.Errorf("recovered %v, want the task's panic", v)
			}
		}()
		forEachLimit(20, 4, func(i int) {
			ran.Add(1)
			if i == 7 {
				panic("task 7")
			}
		})
	}()
	if ran.Load() < 8 {
		t.Errorf("%d tasks ran, want task 7 and those before it at least", ran.Load())
	}
}

// boxReportOfSize is a box report body of exactly n bytes that decodes.
func boxReportOfSize(t *testing.T, label string, n int) []byte {
	t.Helper()
	head, tail := `{"label":"`+label+`","name":"`, `"}`
	pad := n - len(head) - len(tail)
	if pad < 0 {
		t.Fatalf("a report of %d bytes is too small to build", n)
	}
	return []byte(head + strings.Repeat("x", pad) + tail)
}

// TestBoxReportCapIsStatusCap: the prefetch's cut (boxReportCap) is the
// size status.LoadBoxesComplete refuses past, so cutting a body there and
// one byte over never changes what the reader decides.
func TestBoxReportCapIsStatusCap(t *testing.T) {
	perfCaptureLogs(t)
	fx, _ := newPerfFixture(t)
	ctx := context.Background()
	for _, c := range []struct {
		size     int
		complete bool
	}{{boxReportCap, true}, {boxReportCap + 1, false}} {
		prefix := fmt.Sprintf("fleets/cap-%d/", c.size)
		putBoxReport(t, fx, prefix+"status/boxes/b.json", boxReportOfSize(t, "b", c.size))
		st := release.NewPrefixStore(fx.srv.cfg.Releases, prefix)
		boxes, complete, err := status.LoadBoxesComplete(ctx, st)
		if err != nil || complete != c.complete || (len(boxes) == 1) != c.complete {
			t.Errorf("a %d-byte report: %d boxes, complete %v, err %v; want accepted %v (status's cap moved: move boxReportCap with it)",
				c.size, len(boxes), complete, err, c.complete)
		}
		got, gotComplete, _ := loadBoxesConcurrently(ctx, st)
		if !reflect.DeepEqual(got, boxes) || gotComplete != complete {
			t.Errorf("a %d-byte report: the concurrent load answered %d boxes, complete %v; status %d, %v", c.size, len(got), gotComplete, len(boxes), complete)
		}
	}
}

// TestBoxLoadHoldsBoundedBytes: a fleet whose boxes write many oversized
// reports (a customer fleet writes its own prefix) costs the concurrent
// load at most readConcurrency bodies cut at the cap and one byte, never
// the reports themselves; the answer is status's, incomplete.
func TestBoxLoadHoldsBoundedBytes(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	ctx := context.Background()
	const prefix, huge, many = "fleets/flood/", 2 * boxReportCap, 3 * readConcurrency
	for i := range many {
		putBoxReport(t, fx, fmt.Sprintf("%sstatus/boxes/huge-%02d.json", prefix, i), boxReportOfSize(t, "huge", huge))
	}
	putBoxReport(t, fx, prefix+"status/boxes/ok.json", boxReportOfSize(t, "ok", 200))
	st := release.NewPrefixStore(fx.srv.cfg.Releases, prefix)
	s0, _ := lat.Calls()
	want, wantComplete, wantErr := status.LoadBoxesComplete(ctx, st)
	s1, _ := lat.Calls()
	type out struct {
		boxes    []status.Box
		complete bool
		err      error
	}
	got, held := readConcurrentlyStats(ctx, st, []byte("{}"), boxReportLimit, func(s release.Store) out {
		b, c, err := status.LoadBoxesComplete(ctx, s)
		return out{b, c, err}
	})
	s2, _ := lat.Calls()
	if wantErr != nil || got.err != nil || wantComplete || got.complete || len(want) != 1 || !reflect.DeepEqual(got.boxes, want) {
		t.Errorf("concurrent = %d boxes, complete %v, err %v; status = %d boxes, complete %v, err %v; want the one small report, incomplete",
			len(got.boxes), got.complete, got.err, len(want), wantComplete, wantErr)
	}
	if bound := int64(readConcurrency) * (boxReportCap + 1); held.Peak > bound {
		t.Errorf("the load held %d bytes at once, over %d (%d bodies cut at the cap and one byte)", held.Peak, bound, readConcurrency)
	}
	if held.Largest > boxReportCap+1 {
		t.Errorf("the load held a %d-byte body: an oversized report past the cap and one byte", held.Largest)
	}
	if s2-s1 != s1-s0 {
		t.Errorf("concurrent load made %d S3 requests, status %d", s2-s1, s1-s0)
	}
}

// TestPageBoxReportsTakesNoMemoReadFromBeforeAnInvalidation: a request
// whose own read of the box reports finished before an invalidation (a
// record deletion) does not hand that read to the page views' cache: the
// cache loads afresh and sees what changed. Without an invalidation the
// request's read is held and nothing is read again.
func TestPageBoxReportsTakesNoMemoReadFromBeforeAnInvalidation(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	s := fx.srv
	labels := func(boxes []status.Box) []string {
		var out []string
		for _, b := range boxes {
			out = append(out, b.Label)
		}
		return out
	}

	ctx := withReqMemo(context.Background())
	s.boxReports.invalidate()
	if _, _, err := s.loadBoxes(ctx, s.cfg.Releases, ""); err != nil {
		t.Fatal(err)
	}
	s0, _ := lat.Calls()
	s.pageBoxReports(ctx)
	if s1, _ := lat.Calls(); s1 != s0 {
		t.Errorf("no invalidation: the page views' cache read %d more requests, want the request's own read held", s1-s0)
	}

	ctx = withReqMemo(context.Background())
	s.boxReports.invalidate()
	if _, _, err := s.loadBoxes(ctx, s.cfg.Releases, ""); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(context.Background(), fx.rel, status.Box{GeneratedAt: time.Now(), Label: "box-new", Region: "eu-west-1"}); err != nil {
		t.Fatal(err)
	}
	s.boxReports.invalidate()
	boxes, _ := s.pageBoxReports(ctx)
	if !slices.Contains(labels(boxes), "box-new") {
		t.Errorf("after an invalidation the page views' cache holds %v, want a fresh read with box-new", labels(boxes))
	}
	if again, _ := s.pageBoxReports(context.Background()); !slices.Contains(labels(again), "box-new") {
		t.Errorf("the cache then holds %v, want box-new", labels(again))
	}
}
