package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3meter"
)

// The judged-selection walk (S3 polling part 4, Task 1): unit tests of the
// private selectJudged and of ListAllRecordsSelected against a copy of the
// walk as it was before selection (readAllRecordsJudgedLegacy). The
// differential tests are in judgeselect_diff_test.go (package
// provision_test), which is the only kind of test file that may import
// judgediff.

func listedFor(t *testing.T, keys ...string) []ListedRecord {
	t.Helper()
	var out []ListedRecord
	for _, k := range keys {
		host := strings.TrimSuffix(k, ".json")
		lr := ListedRecord{Key: RecordKey("bab", "shop", host), Account: "bab", App: "shop", Host: host}
		switch {
		case strings.HasPrefix(k, "corrupt"):
			lr.Raw = []byte("broken")
		case strings.HasPrefix(k, "unread"):
			lr.ReadErr = os.ErrPermission
		default:
			rec := judgeRecord()
			rec.Host = host
			lr.Rec = &rec
			lr.Raw, _ = json.Marshal(rec)
		}
		out = append(out, lr)
	}
	return out
}

func TestSelectJudgedAlwaysJudgesUnreadBodies(t *testing.T) {
	listed := listedFor(t, "ok.example.com", "corrupt.example.com", "unread.example.com")
	judge, cov := selectJudged(listed, func([]ListedRecord) map[string]bool { return map[string]bool{} })
	want := map[string]bool{listed[1].Key: true, listed[2].Key: true}
	if !reflect.DeepEqual(judge, want) {
		t.Fatalf("judge %v, want %v", judge, want)
	}
	if cov.Listed != 3 || cov.Judged != 2 || !cov.Filtered() {
		t.Fatalf("coverage %+v filtered %v", cov, cov.Filtered())
	}
	if !reflect.DeepEqual(cov.Skipped, map[string]bool{listed[0].Key: true}) ||
		!reflect.DeepEqual(cov.SkippedHosts, map[string]bool{"ok.example.com": true}) {
		t.Fatalf("skipped %v hosts %v", cov.Skipped, cov.SkippedHosts)
	}
}

// A host with one judged key is not a skipped host, though another of its
// keys was skipped.
func TestSelectJudgedSkippedHostsOnlyWhollySkipped(t *testing.T) {
	listed := listedFor(t, "a.example.com", "b.example.com")
	other := listed[0]
	other.App, other.Key = "blog", RecordKey("bab", "blog", other.Host)
	listed = append(listed, other)
	judge, cov := selectJudged(listed, func([]ListedRecord) map[string]bool { return map[string]bool{other.Key: true} })
	if len(judge) != 1 || !judge[other.Key] {
		t.Fatalf("judge %v", judge)
	}
	if len(cov.Skipped) != 2 || !reflect.DeepEqual(cov.SkippedHosts, map[string]bool{"b.example.com": true}) {
		t.Fatalf("skipped %v hosts %v", cov.Skipped, cov.SkippedHosts)
	}
}

func TestCoverageCertifies(t *testing.T) {
	full := Coverage{Listed: 3, Judged: 3}
	filtered := Coverage{Listed: 3, Judged: 2}
	if !full.Certifies(true) || full.Certifies(false) {
		t.Fatalf("full: %v %v", full.Certifies(true), full.Certifies(false))
	}
	if filtered.Certifies(true) || filtered.Certifies(false) || !filtered.Filtered() || full.Filtered() {
		t.Fatalf("filtered: %v %v", filtered.Certifies(true), filtered.Certifies(false))
	}
}

func TestForceJudgeAllForTest(t *testing.T) {
	listed := listedFor(t, "a.example.com", "b.example.com", "corrupt.example.com")
	none := func([]ListedRecord) map[string]bool { return map[string]bool{} }
	restore := ForceJudgeAllForTest(true)
	if !JudgeAllForced() {
		t.Fatal("seam not on")
	}
	judge, cov := selectJudged(listed, none)
	restore()
	if len(judge) != 3 || cov.Filtered() || cov.Judged != 3 || len(cov.Skipped) != 0 || len(cov.SkippedHosts) != 0 {
		t.Fatalf("forced: judge %v cov %+v", judge, cov)
	}
	if JudgeAllForced() {
		t.Fatal("restore left the seam on")
	}
	if judge, cov := selectJudged(listed, none); len(judge) != 1 || !cov.Filtered() {
		t.Fatalf("after restore: judge %v cov %+v", judge, cov)
	}
}

func TestForceFilteredForTest(t *testing.T) {
	listed := listedFor(t, "a.example.com", "b.example.com")
	restore := ForceFilteredForTest(true)
	judge, cov := selectJudged(listed, nil)
	restore()
	if len(judge) != 2 || cov.Judged != 2 || !cov.Filtered() || cov.Certifies(true) {
		t.Fatalf("forced filtered: judge %v cov %+v filtered %v", judge, cov, cov.Filtered())
	}
	if _, cov := selectJudged(listed, nil); cov.Filtered() || !cov.Certifies(true) {
		t.Fatalf("after restore: %+v", cov)
	}

	// The walk's own Coverage reports it too, judged or not.
	d, _ := selectWalkFixture(t, nil)
	restore = ForceFilteredForTest(true)
	defer restore()
	ctx := context.Background()
	for _, j := range []*LifetimeJudge{NewLifetimeJudge(), nil} {
		_, complete, _, cov, err := ListAllRecordsSelected(ctx, d, j, false, nil, nil)
		if err != nil || !complete || !cov.Filtered() || cov.Certifies(complete) {
			t.Fatalf("judge %v: complete %v cov %+v err %v", j != nil, complete, cov, err)
		}
	}
}

// selectWalkFixture is a store with a valid, a stale, a corrupt, a
// pre-lifetime, a tombstoned and (with failSlot) a slot-unreadable record over
// two accounts. failHost's slot GET fails when failSlot is set. The returned
// keys are every listed record key.
func selectWalkFixture(t *testing.T, failSlot map[string]bool) (*release.DirStore, []string) {
	t.Helper()
	d := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	other := domains.Sqid(7)
	manifest, err := json.Marshal(domains.AccountManifest{ID: 7, Sqid: other, Name: "other", CreatedAt: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(ctx, domains.AccountManifestKey(other), manifest, ""); err != nil {
		t.Fatal(err)
	}
	ops := domains.OpsSqid
	var keys []string
	put := func(acct, app, host string, inc uint64, retired bool, slot *HostIncarnation) {
		rec := Record{Schema: 1, Account: acct, App: app, Host: host, Channel: "edge", Incarnation: inc, Retired: retired}
		key := RecordKey(acct, app, host)
		judgePut(t, d, key, rec)
		keys = append(keys, key)
		if slot != nil {
			judgePut(t, d, HostIncarnationKey(host), *slot)
		}
	}
	live := func(acct, app string, n uint64) *HostIncarnation {
		return &HostIncarnation{Account: acct, App: app, Incarnation: n, State: SlotLive}
	}
	put(ops, "shop", "a.example.com", 1, false, live(ops, "shop", 1))
	put(ops, "shop", "b.example.com", 1, false, live(ops, "shop", 2)) // stale
	put(ops, "shop", "c.example.com", 1, false, live(ops, "shop", 1))
	putReplace(t, d, RecordKey(ops, "shop", "c.example.com"), []byte("broken"))
	put(ops, "blog", "d.example.com", 0, false, nil) // pre-lifetime
	put(other, "web", "e.example.com", 1, false, live(other, "web", 1))
	put(other, "web", "f.example.com", 1, true, live(other, "web", 1)) // tombstone
	put(other, "web", "g.example.com", 1, false, live(other, "web", 1))
	if failSlot != nil {
		d.GetHook = func(key string) error {
			for host := range failSlot {
				if key == HostIncarnationKey(host) {
					return os.ErrPermission
				}
			}
			return nil
		}
	}
	return d, keys
}

func TestListAllRecordsSelectedNilSelectorMatchesToday(t *testing.T) {
	ctx := context.Background()
	j := NewLifetimeJudge()
	for _, fail := range []map[string]bool{nil, {"g.example.com": true}, {"a.example.com": true, "e.example.com": true}} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("fail=%v/strict=%v", fail, strict), func(t *testing.T) {
				d, _ := selectWalkFixture(t, fail)
				before := captureWalkLog(t)
				wantRecs, wantComplete, wantUnreadable, wantErr := readAllRecordsJudgedLegacy(ctx, d, j, strict, nil)
				wantLog := before()
				after := captureWalkLog(t)
				recs, complete, unreadable, cov, err := ListAllRecordsSelected(ctx, d, j, strict, nil, nil)
				gotLog := after()
				if fmt.Sprint(err) != fmt.Sprint(wantErr) {
					t.Fatalf("err %v, want %v", err, wantErr)
				}
				if !reflect.DeepEqual(recs, wantRecs) || complete != wantComplete || !reflect.DeepEqual(unreadable, wantUnreadable) {
					t.Fatalf("got %v %v %v, want %v %v %v", recs, complete, unreadable, wantRecs, wantComplete, wantUnreadable)
				}
				if err == nil && (cov.Filtered() || cov.Listed != 7 || cov.Judged != 7) {
					t.Fatalf("coverage %+v", cov)
				}
				if !strict && !sameLines(gotLog, wantLog) {
					t.Fatalf("log\n%s\nwant\n%s", gotLog, wantLog)
				}
			})
		}
	}
	// The wrappers keep their answers.
	d, _ := selectWalkFixture(t, nil)
	recs, unreadable, err := ListAllRecordsStrictJudged(ctx, d, j)
	wantRecs, _, wantUnreadable, wantErr := readAllRecordsJudgedLegacy(ctx, d, j, true, nil)
	if err != wantErr || !reflect.DeepEqual(recs, wantRecs) || !reflect.DeepEqual(unreadable, wantUnreadable) {
		t.Fatalf("strict wrapper %v %v %v", recs, unreadable, err)
	}
	trecs, complete, err := ListAllRecordsTolerantJudged(ctx, d, j)
	wantRecs, wantComplete, _, _ := readAllRecordsJudgedLegacy(ctx, d, j, false, nil)
	if err != nil || complete != wantComplete || !reflect.DeepEqual(trecs, wantRecs) {
		t.Fatalf("tolerant wrapper %v %v %v", trecs, complete, err)
	}
}

func TestListAllRecordsSelectedReadsRecordBeforeSlot(t *testing.T) {
	ctx := context.Background()
	d, keys := selectWalkFixture(t, nil)
	var mu sync.Mutex
	var reads []string
	d.GetHook = func(key string) error {
		mu.Lock()
		reads = append(reads, key)
		mu.Unlock()
		return nil
	}
	known := map[string]bool{domains.OpsSqid: true, domains.Sqid(7): true}
	sel := func(listed []ListedRecord) map[string]bool {
		out := map[string]bool{}
		for _, lr := range listed {
			if lr.App == "web" || lr.Host == "a.example.com" {
				out[lr.Key] = true
			}
		}
		return out
	}
	_, _, _, cov, err := ListAllRecordsSelected(ctx, d, NewLifetimeJudge(), false, nil, sel)
	if err != nil {
		t.Fatal(err)
	}
	at := func(key string) int {
		for i, k := range reads {
			if k == key {
				return i
			}
		}
		return -1
	}
	judged := 0
	for _, key := range keys {
		_, _, host, _ := ParseRecordKey(key, known)
		rec, slot := at(key), at(HostIncarnationKey(host))
		if rec < 0 {
			t.Fatalf("%s: record never read (%v)", key, reads)
		}
		if cov.Skipped[key] {
			if slot >= 0 {
				t.Fatalf("%s: skipped but its slot was read", key)
			}
			continue
		}
		judged++
		if slot < rec {
			t.Fatalf("%s: slot read at %d, record at %d", key, slot, rec)
		}
	}
	// a, c (corrupt), e, f, g are judged; b and d are skipped.
	if judged != 5 || cov.Judged != 5 || len(cov.Skipped) != 2 || !cov.Filtered() {
		t.Fatalf("judged %d coverage %+v", judged, cov)
	}
}

func TestListAllRecordsSelectedSameGETCount(t *testing.T) {
	ctx := context.Background()
	j := NewLifetimeJudge()
	count := func(walk func(release.Store)) (records, slots int) {
		d, _ := selectWalkFixture(t, nil)
		d.Requests = &release.RequestCounter{}
		walk(d)
		return d.Requests.Get("GetObject", s3meter.ClassApps), d.Requests.Get("GetObject", s3meter.ClassSlots)
	}
	for _, strict := range []bool{false, true} {
		wr, ws := count(func(s release.Store) { readAllRecordsJudgedLegacy(ctx, s, j, strict, nil) })
		gr, gs := count(func(s release.Store) { ListAllRecordsSelected(ctx, s, j, strict, nil, nil) })
		if wr != gr || ws != gs || wr == 0 || ws == 0 {
			t.Fatalf("strict %v: records %d slots %d, today %d %d", strict, gr, gs, wr, ws)
		}
	}
}

// A nil selector reads and judges a chunk at a time, as the walk always did:
// with more than one chunk of records and a slot failing in the first, a
// strict walk stops after that chunk, making exactly the legacy walk's body
// and slot GETs (no prefetch of the later chunks); a tolerant walk reads
// every chunk, again exactly as the legacy walk.
func TestListAllRecordsSelectedNilSelectorStopsAtFailingChunk(t *testing.T) {
	ctx := context.Background()
	j := NewLifetimeJudge()
	const n = 2*readChunk + 2
	ops := domains.OpsSqid
	failing := HostIncarnationKey("h005.example.com")
	fixture := func() *release.DirStore {
		d := release.NewDirStore(t.TempDir())
		for i := 0; i < n; i++ {
			host := fmt.Sprintf("h%03d.example.com", i)
			judgePut(t, d, RecordKey(ops, "shop", host), Record{Schema: 1, Account: ops, App: "shop", Host: host, Channel: "edge", Incarnation: 1})
			judgePut(t, d, HostIncarnationKey(host), HostIncarnation{Account: ops, App: "shop", Incarnation: 1, State: SlotLive})
		}
		d.GetHook = func(key string) error {
			if key == failing {
				return os.ErrPermission
			}
			return nil
		}
		return d
	}
	// Both walks only read, so they share one store, each with a fresh
	// request counter.
	d := fixture()
	for _, strict := range []bool{true, false} {
		d.Requests = &release.RequestCounter{}
		wantRecs, wantComplete, wantUnreadable, wantErr := readAllRecordsJudgedLegacy(ctx, d, j, strict, nil)
		wr, ws := d.Requests.Get("GetObject", s3meter.ClassApps), d.Requests.Get("GetObject", s3meter.ClassSlots)
		d.Requests = &release.RequestCounter{}
		recs, complete, unreadable, cov, err := ListAllRecordsSelected(ctx, d, j, strict, nil, nil)
		gr, gs := d.Requests.Get("GetObject", s3meter.ClassApps), d.Requests.Get("GetObject", s3meter.ClassSlots)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(recs, wantRecs) || complete != wantComplete || !reflect.DeepEqual(unreadable, wantUnreadable) {
			t.Fatalf("strict %v: got %d recs %v %v %v, want %d %v %v %v", strict, len(recs), complete, unreadable, err, len(wantRecs), wantComplete, wantUnreadable, wantErr)
		}
		if gr != wr || gs != ws {
			t.Fatalf("strict %v: records %d slots %d, legacy %d %d", strict, gr, gs, wr, ws)
		}
		if cov.Listed != n || cov.Judged != n || cov.Filtered() {
			t.Fatalf("strict %v: coverage %+v", strict, cov)
		}
		// The failing slot GET is refused by the hook before the meter
		// counts it, hence one slot fewer than records.
		if strict {
			if err == nil || gr != readChunk || gs != readChunk-1 {
				t.Fatalf("strict walk: err %v, records %d slots %d, want an error after one chunk of %d", err, gr, gs, readChunk)
			}
		} else if err != nil || complete || gr != n || gs != n-1 {
			t.Fatalf("tolerant walk: err %v complete %v, records %d slots %d, want %d records", err, complete, gr, gs, n)
		}
	}
}

// captureWalkLog redirects the standard logger until the returned func is
// called, which returns what was logged.
func captureWalkLog(t *testing.T) func() string {
	t.Helper()
	var b strings.Builder
	var mu sync.Mutex
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return b.Write(p)
	}))
	log.SetFlags(0)
	return func() string {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
		mu.Lock()
		defer mu.Unlock()
		return b.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// sameLines compares two logs as multisets of lines: the walk judges a
// chunk's keys concurrently, so lines within a chunk may interleave.
func sameLines(a, b string) bool {
	count := map[string]int{}
	for _, l := range strings.Split(a, "\n") {
		count[l]++
	}
	for _, l := range strings.Split(b, "\n") {
		count[l]--
	}
	for _, n := range count {
		if n != 0 {
			return false
		}
	}
	return true
}

// readAllRecordsJudgedLegacy is readAllRecordsJudged as it was before part 4
// (judging every key through j.Observe), kept to pin that a nil selector
// changes nothing.
func readAllRecordsJudgedLegacy(ctx context.Context, s release.Store, j *LifetimeJudge, strict bool, w *WalkShare) (recs []Record, complete bool, unreadable map[string]bool, err error) {
	complete = true
	unreadable = map[string]bool{}
	known, failedAccts, err := w.accounts(ctx, s)
	if err != nil {
		return nil, false, nil, err
	}
	if readFailed := len(failedAccts) > 0; readFailed {
		if strict {
			return nil, false, nil, errors.New("provision: an account manifest could not be read cleanly — refusing to report a partial record set")
		}
		log.Printf("provision: an account manifest could not be read cleanly: that account's records are skipped")
		complete = false
	}
	keys, partial, err := w.subtree(ctx, s, known, "instances/")
	if err != nil {
		return nil, false, nil, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		if strict {
			return nil, false, nil, errors.New("provision: an app's records could not be listed — refusing to report a partial record set")
		}
		log.Printf("provision: an app's records could not be listed: they are skipped")
		complete = false
	}
	var recordKeys []string
	for _, key := range keys {
		if _, _, _, ok := ParseRecordKey(key, known); ok {
			recordKeys = append(recordKeys, key)
		}
	}
	for _, part := range chunks(recordKeys) {
		observations := make(map[string]Observation, len(part))
		var mu sync.Mutex
		forEach(part, func(key string) {
			acct, app, host, _ := ParseRecordKey(key, known)
			obs := j.Observe(ctx, s, acct, app, host)
			mu.Lock()
			observations[key] = obs
			mu.Unlock()
		})
		for _, key := range part {
			_, _, host, _ := ParseRecordKey(key, known)
			obs := observations[key]
			if obs.Verdict == LifetimeCorrupt {
				log.Printf("provision: skipping record %s: malformed: %v", key, obs.Err)
				unreadable[host] = true
				continue
			}
			if !obs.Present || obs.Verdict == LifetimeUnreadable {
				_, _, err := observationRecord(obs)
				if strict {
					return nil, false, nil, fmt.Errorf("provision: read record %s: %w", key, err)
				}
				log.Printf("provision: skipping record %s: unreadable: %v", key, err)
				complete = false
				continue
			}
			if obs.Verdict == LifetimeStale {
				continue
			}
			recs = append(recs, *obs.Rec)
		}
	}
	return recs, complete, unreadable, nil
}

// A context already done reads as it always did: the per-key Observe asked
// the store whatever the context, and a store that ignores it (DirStore)
// answered. The prefetch must not refuse first (the console's migration
// pass runs one iteration on a cancelled context in its tests).
func TestListAllRecordsSelectedCancelledContextMatchesToday(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	j := NewLifetimeJudge()
	for _, strict := range []bool{false, true} {
		d, _ := selectWalkFixture(t, nil)
		wantRecs, wantComplete, wantUnreadable, wantErr := readAllRecordsJudgedLegacy(ctx, d, j, strict, nil)
		recs, complete, unreadable, _, err := ListAllRecordsSelected(ctx, d, j, strict, nil, nil)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(recs, wantRecs) || complete != wantComplete || !reflect.DeepEqual(unreadable, wantUnreadable) {
			t.Fatalf("strict %v: got %v %v %v %v, want %v %v %v %v", strict, recs, complete, unreadable, err, wantRecs, wantComplete, wantUnreadable, wantErr)
		}
		// The account manifests' getEach already refuses under a done
		// context: the strict walk stops there, the tolerant one goes on
		// with the ops account's records.
		if !strict && len(wantRecs) == 0 {
			t.Fatal("the tolerant walk read nothing under a done context")
		}
	}
}

// TestListAllRecordsSelectedCountsFailedReads: a record the store did not
// return is counted by every tolerant walk: with no judge, judging every
// record, and judging the selected ones.
func TestListAllRecordsSelectedCountsFailedReads(t *testing.T) {
	d, sqid := shopSetup(t)
	for _, slug := range []string{"good", "lost"} {
		if err := CreateRecord(ctx, d, strictShopRecord(sqid, slug)); err != nil {
			t.Fatal(err)
		}
	}
	s := failingGets{d, RecordKey(sqid, "shop", "lost.shop.example.com")}
	everyKey := func(listed []ListedRecord) map[string]bool {
		out := map[string]bool{}
		for _, lr := range listed {
			out[lr.Key] = true
		}
		return out
	}
	for name, tc := range map[string]struct {
		j   *LifetimeJudge
		sel Selector
	}{"no judge": {}, "judge": {j: NewLifetimeJudge()}, "selected": {j: NewLifetimeJudge(), sel: everyKey}} {
		_, complete, unreadable, cov, err := ListAllRecordsSelected(ctx, s, tc.j, false, nil, tc.sel)
		if err != nil || complete || len(unreadable) != 0 || cov.Unread != 1 {
			t.Errorf("%s: complete %v, unreadable %v, unread %d, err %v; want one unread", name, complete, unreadable, cov.Unread, err)
		}
	}
}

// failingGets is a store that never returns key.
type failingGets struct {
	release.Store
	key string
}

func (s failingGets) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("the store is slow today")
	}
	return s.Store.Get(ctx, key)
}
