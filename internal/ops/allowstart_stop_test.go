package ops

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/leasetest"
)

// quietRun is a backup that no start of is refused.
func quietRun(t *testing.T) *allowRun {
	t.Helper()
	r := newAllowRun(t, true)
	r.m.BareDelete(rsBucket, snap5)
	if exit, said := r.run(); exit != 0 || !strings.Contains(said, "There is nothing to allow") || strings.Contains(said, "STOP") {
		t.Fatalf("exit %d\n%s", exit, said)
	}
	return r
}

// Uploads can be missing where no start is refused, and it says so there too: a
// merged file holds what the newest upload did, or the last clean stop was
// further on.
func TestAllowStartSaysStopWhereNothingIsRefused(t *testing.T) {
	r := quietRun(t)
	r.m.Put(rsBucket, hgLoc+"/0001/0000000000000004-0000000000000005.ltx", leasetest.LTX(t, 4, 5, nine.Add(time.Hour), "merged"))
	r.m.BareDelete(rsBucket, five)
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "There is nothing to allow") || !strings.Contains(said, "STOP: 0000000000000004-0000000000000005 (level 1") {
		t.Errorf("a merged file goes further: exit %d\n%s", exit, said)
	}
	for _, m := range []hafresh.Marker{{Clean: true, TXID: 9, At: nine}, {Settled: true, MinTXID: 9, At: nine}} {
		for _, start := range []func() *allowRun{func() *allowRun { return quietRun(t) }, func() *allowRun { return newAllowRun(t, true) }} {
			r := start()
			r.putMarker(m)
			if exit, said := r.run(); exit != 1 || !strings.Contains(said, "STOP: its last clean stop was at 0000000000000009, and the newest upload is 0000000000000005.") {
				t.Errorf("%+v: exit %d\n%s", m, exit, said)
			}
		}
	}
	r = quietRun(t)
	r.putMarker(hafresh.Marker{Clean: true, TXID: 5, At: nine})
	if exit, said := r.run(); exit != 0 || strings.Contains(said, "STOP") {
		t.Errorf("a clean stop that the uploads reach: exit %d\n%s", exit, said)
	}
}

// Whether the copy aside is whole is asked here: two listings that find nothing
// are the same.
func TestAllowStartComparesTheCopy(t *testing.T) {
	const aside, six = "set-aside/shop-1", "/0000/0000000000000006-0000000000000006.ltx"
	fifth := strings.TrimPrefix(five, hgLoc)
	for name, tc := range map[string]struct {
		copied string
		put    func(r *allowRun)
		says   string
	}{
		"whole":             {aside, nil, "the copy is whole: "},
		"by its address":    {"s3://" + rsBucket + "/" + aside + "/", nil, "the copy is whole: "},
		"a mistyped name":   {aside + "x", nil, "STOP: the copy isn't whole: s3://" + rsBucket + "/" + aside + "x/ lacks "},
		"no name":           {"set-aside/", nil, "STOP: the copy wasn't checked: the copy has to be a folder under"},
		"the backup itself": {hgLoc, nil, "STOP: the copy wasn't checked: the copy has to be a folder under"},
		"an older one's":    {aside, func(r *allowRun) { r.m.Put(rsBucket, aside+six, []byte("x")) }, aside + " holds 1 more that the backup doesn't have now"},
		"without the lock":  {aside, func(r *allowRun) { r.putMarker(hafresh.Marker{Settled: true, At: nine}) }, "lock.json for one. A running instance may have uploaded since"},
		"a file is missing": {aside, func(r *allowRun) { r.m.BareDelete(rsBucket, aside+fifth) }, "lacks 1 of the backup's "},
		"a file is cut":     {aside, func(r *allowRun) { r.m.Put(rsBucket, aside+fifth, []byte("x")) }, "lacks 1 of the backup's "},
		"one came since":    {aside, func(r *allowRun) { r.m.Put(rsBucket, hgLoc+six, leasetest.LTX(r.t, 6, 6, nine, "late")) }, "lacks 1 of the backup's "},
		"the lock goes on": {aside, func(r *allowRun) {
			r.putMarker(hafresh.Marker{Settled: true, At: nine})
			r.m.Put(rsBucket, aside+"/lock.json", []byte("as it was"))
		}, "the copy is whole: "},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAllowRun(t, true)
			r.m.Put(rsBucket, hgLoc+"/files/0/objects/0000000000000001-e3b0c442", nil) // an app's own file can be empty
			all, err := r.m.ListVersions(t.Context(), rsBucket, hgLoc+"/")
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range all {
				body, _ := r.m.Current(rsBucket, v.Key)
				r.m.Put(rsBucket, aside+strings.TrimPrefix(v.Key, hgLoc), body)
			}
			if tc.put != nil {
				tc.put(r)
			}
			if exit, said := r.run("--copy", tc.copied); exit != 1 || !strings.Contains(said, tc.says) || strings.Contains(said, "is whole") == strings.Contains(said, "STOP") {
				t.Errorf("exit %d, want %q:\n%s", exit, tc.says, said)
			}
		})
	}
}

// A damaged database has a code like any other, and every start refuses it.
func TestAllowStartSaysThatADatabaseIsDamaged(t *testing.T) {
	r := newAllowRun(t, true)
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 2, MinTXID: 5, MaxTXID: 5,
		Timestamp: nine.Add(time.Hour).UnixMilli(), WALOffset: 32, WALSize: 5000, WALSalt1: 100, WALSalt2: 7}); err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodePage(ltx.PageHeader{Pgno: 2}, bytes.Repeat([]byte{0xff}, 4096)); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	r.m.Put(rsBucket, five, buf.Bytes())
	if _, codes, exit, said := r.look(); exit != 1 || len(codes) != 2 || strings.Count(said, "STOP: that database is damaged, and no start would use it") != 1 {
		t.Errorf("exit %d, codes %v\n%s", exit, codes, said)
	}
}

// A check that couldn't run says nothing about the database, and an engineer
// must not take its code for an answer.
func TestAllowStartSaysThatADatabaseWasNotChecked(t *testing.T) {
	r := newAllowRun(t, true)
	n := 0
	r.check = func(context.Context, string) error {
		if n++; n == 1 {
			return nil
		}
		return errors.New("disk I/O error")
	}
	if _, codes, exit, said := r.look(); exit != 1 || len(codes) != 2 || !strings.Contains(said, "STOP: that database couldn't be checked: disk I/O error") || strings.Contains(said, "can't be made") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// A file that can't be read just now says nothing about what the backup holds.
func TestAllowStartTellsAStoreThatFailsFromABackupThatGivesNothing(t *testing.T) {
	r := newAllowRun(t, true)
	dir := filepath.Join(t.TempDir(), "look")
	r.m.FailOn = func(op, key string) error {
		if _, err := os.Stat(filepath.Join(dir, "newest.db")); op == "get" && key == four && err == nil {
			return errors.New("offline")
		}
		return nil
	}
	exit, said := r.run("--dir", dir)
	if exit != 1 || !strings.Contains(said, "STOP: the newest without that snapshot or a later one couldn't be made: ") || strings.Contains(said, "there is no database to start from") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// between serves the bucket, and runs do once, before the first request that has
// what in its address.
func (r *allowRun) between(what string, do func()) {
	r.when(func(u string) bool { return strings.Contains(u, what) }, do)
}

// secondListing runs do once the backup was listed, before anything else.
func (r *allowRun) secondListing(do func()) { r.when(afterTheFirstListing(), do) }

func afterTheFirstListing() func(u string) bool {
	var listed atomic.Bool
	return func(u string) bool {
		if strings.Contains(u, "prefix="+hgLoc+"/0009") {
			listed.Store(true)
			return false
		}
		return listed.Load()
	}
}

func (r *allowRun) when(is func(u string) bool, do func()) {
	r.asked(is, func(*http.Request) { do() })
}

// cutOff stops the command at the first request that is. That request is never
// answered: an answer already on its way can reach the command first. A command
// that waits for it all the same fails the test.
func (r *allowRun) cutOff(is func(u string) bool, stop func()) {
	r.asked(is, func(q *http.Request) {
		stop()
		select {
		case <-q.Context().Done():
		case <-time.After(30 * time.Second):
			r.t.Errorf("30 s after it was stopped, the command still waits for %s", q.URL)
		}
	})
}

func (r *allowRun) asked(is func(u string) bool, do func(*http.Request)) {
	h, _ := leasetest.NewS3Server(r.m)
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if u, _ := url.QueryUnescape(q.URL.String()); is(u) {
			once.Do(func() { do(q) })
		}
		h.ServeHTTP(w, q)
	}))
	r.t.Cleanup(srv.Close)
	r.t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
}

// An instance that runs goes on uploading, merging and stopping while the
// command reads. Nothing is missing then.
func TestAllowStartAtARunningInstance(t *testing.T) {
	six := func(r *allowRun) {
		r.m.Put(rsBucket, hgLoc+"/0000/0000000000000006-0000000000000006.ltx", leasetest.LTX(r.t, 6, 6, nine.Add(time.Hour), "six"))
	}
	for name, tc := range map[string]struct {
		before string
		do     func(r *allowRun)
	}{
		"a merge": {hgLoc + "/0001", func(r *allowRun) {
			r.m.Put(rsBucket, hgLoc+"/0001/0000000000000004-0000000000000006.ltx", leasetest.LTX(r.t, 4, 6, nine.Add(time.Hour), "merged"))
		}},
		"a clean stop": {"lock.json", func(r *allowRun) { r.putMarker(hafresh.Marker{Clean: true, TXID: 6, At: nine}) }},
	} {
		r := quietRun(t)
		r.changes = true
		r.between(tc.before, func() { six(r); tc.do(r) })
		if exit, said := r.run(); exit != 0 || strings.Contains(said, "STOP") {
			t.Errorf("%s: exit %d\n%s", name, exit, said)
		}
	}
}

// A backup that can't be judged, or gives no database, still says where it is,
// so that it can be copied, and what is known to be missing.
func TestAllowStartWhereNoStartCanUseTheBackup(t *testing.T) {
	first, third := hgLoc+"/0000/0000000000000001-0000000000000001.ltx", hgLoc+"/0000/0000000000000003-0000000000000003.ltx"
	for name, tc := range map[string]struct {
		put  func(r *allowRun)
		says string
	}{
		"a file that can't be read": {func(r *allowRun) { r.m.Put(rsBucket, five, bytes.Repeat([]byte("x"), 4000)) }, "a file is not a readable backup file"},
		"no first file":             {func(r *allowRun) { r.m.BareDelete(rsBucket, snap5); r.m.BareDelete(rsBucket, first) }, "it gives no database at all"},
		"a gap":                     {func(r *allowRun) { r.m.BareDelete(rsBucket, snap5); r.m.BareDelete(rsBucket, third) }, "it gives no database at all"},
	} {
		sh := newShell(newAllowRun(t, true))
		tc.put(sh.r)
		sh.r.putMarker(hafresh.Marker{Clean: true, TXID: 9, At: nine})
		said := sh.copyAside(hgHost)
		for _, want := range []string{"nobody holds its lock", "the copy is whole: ", "STOP: its last clean stop was at 0000000000000009", "STOP: this backup gives no database, or can't be judged: ", tc.says, "Call the platform's engineers"} {
			if !strings.Contains(said, want) {
				t.Errorf("%s: it doesn't say %q:\n%s", name, want, said)
			}
		}
	}
}

// What is known to be missing is said before anything that can fail.
func TestAllowStartSaysStopBeforeItMakesADatabase(t *testing.T) {
	r := newAllowRun(t, true)
	r.putMarker(hafresh.Marker{Clean: true, TXID: 9, At: nine})
	r.free = 1
	if exit, said := r.run("--dir", filepath.Join(t.TempDir(), "look")); exit != 1 || !strings.Contains(said, "STOP: its last clean stop was at") || !strings.Contains(said, "free") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// A listing that fails says nothing about the copy.
func TestAllowStartSaysThatACopyWasNotChecked(t *testing.T) {
	r := newAllowRun(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	r.cutOff(func(u string) bool { return strings.Contains(u, "set-aside") }, cancel)
	if exit, said := r.runWith(ctx, "--copy", "set-aside/shop-1"); exit != 1 || !strings.Contains(said, "STOP: the copy wasn't checked") || strings.Contains(said, "copy the whole backup again") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// Nobody can say who holds a lock that can't be read, and that is a failure also
// where no start is refused.
func TestAllowStartSaysStopAtALockThatCantBeRead(t *testing.T) {
	r := quietRun(t)
	r.m.Put(rsBucket, lockAt, []byte("no lock"))
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "STOP: its lock can't be read") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// The start that was refused wrote over the last clean stop: that nothing is
// known to be missing isn't that nothing is.
func TestAllowStartSaysThatTheLastCleanStopIsNotKnown(t *testing.T) {
	const unknown = "its lock doesn't say where its last clean stop was"
	for m, want := range map[hafresh.Marker]bool{{Settled: true, At: nine}: true, {At: nine}: true, {Clean: true, TXID: 5, At: nine}: false} {
		r := newAllowRun(t, true)
		r.putMarker(m)
		if _, said := r.run(); strings.Contains(said, unknown) != want {
			t.Errorf("%+v: want %v\n%s", m, want, said)
		}
	}
	if _, said := newAllowRun(t, true).run(); strings.Contains(said, unknown) {
		t.Errorf("an instance that isn't high availability keeps no such number:\n%s", said)
	}
}

// A box that died, or couldn't let go, leaves a lock that says nothing of the
// clean stop before it.
func TestAllowStartSaysSoOfALockThatWasNeverLetGo(t *testing.T) {
	for owner, want := range map[string]bool{"box/v1;ref=a;iid=i-a;pid=1;ha=1": true, "box/v1;ref=a;iid=i-a;pid=1;boot=b": false} {
		r := newAllowRun(t, true)
		r.m.Put(rsBucket, lockAt, []byte(`{"generation":7,"expires_at":"2026-12-01T09:00:00Z","owner":"`+owner+`"}`))
		if _, said := r.run(); strings.Contains(said, "its lock doesn't say where its last clean stop was") != want || !strings.Contains(said, "never let go of it") {
			t.Errorf("%s: want %v\n%s", owner, want, said)
		}
	}
}

// Both listings have a snapshot that goes further than the uploads, another one
// each time: something is missing in both.
func TestAllowStartAsksTheSecondListingForItself(t *testing.T) {
	r := quietRun(t)
	r.changes = true
	put := func(at string, min, max uint64) {
		r.m.Put(rsBucket, hgLoc+at, leasetest.LTX(t, ltx.TXID(min), ltx.TXID(max), nine.Add(2*time.Hour), "more"))
	}
	put("/0009/0000000000000001-0000000000000007.ltx", 1, 7)
	r.secondListing(func() {
		put("/0000/0000000000000006-0000000000000006.ltx", 6, 6)
		put("/0000/0000000000000007-0000000000000007.ltx", 7, 7)
		put("/0009/0000000000000001-0000000000000009.ltx", 1, 9)
	})
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "STOP: 0000000000000001-0000000000000009") || !strings.Contains(said, "the newest upload, 0000000000000007.") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// A file that is gone in the second listing was there: what it told of is
// missing all the more.
func TestAllowStartRemembersAFileThatWentAway(t *testing.T) {
	r := quietRun(t)
	r.changes = true
	const seventh = hgLoc + "/0009/0000000000000001-0000000000000007.ltx"
	r.m.Put(rsBucket, seventh, leasetest.LTX(t, 1, 7, nine.Add(2*time.Hour), "more"))
	r.secondListing(func() { r.m.BareDelete(rsBucket, seventh) })
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "STOP: 0000000000000001-0000000000000007") || !strings.Contains(said, "the newest upload, 0000000000000005.") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// Where a lock is, the name was right.
func TestAllowStartOfABackupWithOnlyALock(t *testing.T) {
	for lock, want := range map[string]string{
		"": "Is that its name?",
		`{"generation":7,"expires_at":"2026-12-01T09:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=1;ha=1"}`: "never let go of it",
		"no lock": "STOP: its lock can't be read",
	} {
		r := newAllowRun(t, true)
		all, err := r.m.ListVersions(t.Context(), rsBucket, hgLoc+"/")
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range all {
			r.m.BareDelete(rsBucket, v.Key)
		}
		if lock != "" {
			r.m.Put(rsBucket, lockAt, []byte(lock))
		}
		if exit, said := r.run(); exit != 1 || !strings.Contains(said, want) || strings.Contains(said, "STOP: there is no backup file there") != (lock != "") || strings.Contains(said, "Is that its name?") != (lock == "") {
			t.Errorf("%q: exit %d, want %q\n%s", lock, exit, want, said)
		}
	}
}

// What is known is said, whatever else fails.
func TestAllowStartSaysWhatItKnowsWhenAnotherAnswerFails(t *testing.T) {
	r := quietRun(t) // no plan, and a merged file that goes further
	r.changes = true
	r.m.BareDelete(rsBucket, hgLoc+"/0000/0000000000000001-0000000000000001.ltx")
	r.m.Put(rsBucket, hgLoc+"/0001/0000000000000004-0000000000000009.ltx", leasetest.LTX(t, 4, 9, nine, "merged"))
	ctx, cancel := context.WithCancel(t.Context())
	r.cutOff(afterTheFirstListing(), cancel)
	if exit, said := r.runWith(ctx); exit != 1 || !strings.Contains(said, "it gives no database at all") || !strings.Contains(said, "STOP: it couldn't be asked whether uploads are missing") {
		t.Errorf("the second listing fails: exit %d\n%s", exit, said)
	}

	r = newAllowRun(t, true)
	all, err := r.m.ListVersions(t.Context(), rsBucket, hgLoc+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range all {
		r.m.BareDelete(rsBucket, v.Key)
	}
	r.putMarker(hafresh.Marker{Clean: true, TXID: 9, At: nine})
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "its last clean stop was at 0000000000000009\nSTOP: there is no backup file there, only a lock.") {
		t.Errorf("no file is left: exit %d\n%s", exit, said)
	}
}

// The copy has to hold every file the answers are about, also one that the
// backup has lost since; and a lock with something in it.
func TestAllowStartComparesTheCopyWithWhatItRead(t *testing.T) {
	const aside = "set-aside/shop-1"
	for name, tc := range map[string]struct {
		copied string
		lost   func(key string) bool // from the backup, after it was read
		skip   string                // never copied
	}{
		"cleaned up since":        {aside, func(key string) bool { return key == five }, five},
		"the whole backup is off": {aside + "x", func(string) bool { return true }, ""},
		"an empty lock":           {aside, func(string) bool { return false }, lockAt},
	} {
		r := newAllowRun(t, true)
		r.changes = true
		r.putMarker(hafresh.Marker{Clean: true, TXID: 5, At: nine})
		all, err := r.m.ListVersions(t.Context(), rsBucket, hgLoc+"/")
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range all {
			if body, _ := r.m.Current(rsBucket, v.Key); v.Key != tc.skip {
				r.m.Put(rsBucket, aside+strings.TrimPrefix(v.Key, hgLoc), body)
			}
		}
		if tc.skip == lockAt {
			r.m.Put(rsBucket, aside+"/lock.json", nil)
		}
		r.when(func(u string) bool { return strings.HasSuffix(u, "prefix="+hgLoc+"/") }, func() {
			for _, v := range all {
				if tc.lost(v.Key) {
					r.m.BareDelete(rsBucket, v.Key)
				}
			}
		})
		if exit, said := r.run("--copy", tc.copied); exit != 1 || !strings.Contains(said, "STOP: the copy isn't whole") {
			t.Errorf("%s: exit %d\n%s", name, exit, said)
		}
	}
}

// A file that the backup lost since it was read is one the copy holds more.
func TestAllowStartCountsWhatTheBackupLostSince(t *testing.T) {
	const aside = "set-aside/shop-1"
	r := newAllowRun(t, true)
	r.changes = true
	all, err := r.m.ListVersions(t.Context(), rsBucket, hgLoc+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range all {
		body, _ := r.m.Current(rsBucket, v.Key)
		r.m.Put(rsBucket, aside+strings.TrimPrefix(v.Key, hgLoc), body)
	}
	r.when(func(u string) bool { return strings.HasSuffix(u, "prefix="+hgLoc+"/") }, func() { r.m.BareDelete(rsBucket, five) })
	if _, said := r.run("--copy", aside); !strings.Contains(said, "the copy is whole: ") || !strings.Contains(said, aside+" holds 1 more that the backup doesn't have now") {
		t.Error(said)
	}
}

// An empty or cut backup file has lost what was in it, whoever would use it, and
// a copy of it can be whole.
func TestAllowStartStopsAtAShortBackupFile(t *testing.T) {
	for _, body := range []string{"", "cut", strings.Repeat("x", 115)} { // one short of a header and a trailer
		for _, name := range []string{
			"/0000/0000000000000006-0000000000000006.ltx", // the next upload
			"/0000/0000000000000005-0000000000000005.ltx", // the last one, that goes with it
			"/0009/0000000000000001-0000000000000009.ltx", // a snapshot
			"/0001/0000000000000002-0000000000000003.ltx", // a merged one
		} {
			r := quietRun(t)
			r.m.Put(rsBucket, hgLoc+name, []byte(body))
			exit, said := r.run()
			if exit != 1 || !strings.Contains(said, "STOP: this backup gives no database, or can't be judged: ") || !strings.Contains(said, "is too short to be a backup file") || !strings.Contains(said, callThem) || strings.Contains(said, "nothing to allow") {
				t.Errorf("%s, %d bytes: exit %d\n%s", name, len(body), exit, said)
			}
		}
	}
}

// The same for one no start would read: an old upload under a later snapshot.
func TestAllowStartStopsAtAShortFileNoStartReads(t *testing.T) {
	for _, size := range []int{0, 115} {
		r := newAllowRun(t, true)
		r.m.BareDelete(rsBucket, snap5)
		r.m.Put(rsBucket, hgLoc+"/0009/0000000000000001-0000000000000005.ltx", leasetest.LTX(t, 1, 5, nine.Add(3*time.Hour), "later"))
		unused := hgLoc + "/0000/0000000000000003-0000000000000003.ltx"
		whole := leasetest.LTX(t, 3, 3, nine.Add(time.Hour), "an old one")
		r.m.Put(rsBucket, unused, whole)
		if exit, said := r.run(); exit != 0 || !strings.Contains(said, "nothing to allow") {
			t.Fatalf("whole: exit %d\n%s", exit, said)
		}
		r.m.Put(rsBucket, unused, whole[:size])
		if exit, said := r.run(); exit != 1 || !strings.Contains(said, "STOP: this backup gives no database, or can't be judged: ") || !strings.Contains(said, "0000000000000003-0000000000000003") {
			t.Errorf("%d bytes: exit %d\n%s", size, exit, said)
		}
		// Cut further on, it has its header, and no start would find out.
		r.m.Put(rsBucket, unused, whole[:len(whole)*2/3])
		for _, dir := range []bool{false, true} {
			var args []string
			want := "It compared names, numbers and sizes, and didn't check what is inside the files."
			if dir {
				args, want = []string{"--dir", filepath.Join(t.TempDir(), "look")}, "The others were compared by name, number and size only."
			}
			if exit, said := r.run(args...); exit != 0 || !strings.Contains(said, "nothing to allow.\n") || !strings.Contains(said, want) {
				t.Errorf("cut, --dir %v: exit %d\n%s", dir, exit, said)
			}
		}
	}
}

// A file cut further on has its header. Only what makes the database reads the
// rest, so without that the answer says what it is worth, and with it a file that
// can't be read is a STOP and never "nothing to allow".
func TestAllowStartSaysWhatItDidNotCheck(t *testing.T) {
	const unread = "didn't check what is inside the files"
	r := quietRun(t)
	whole := leasetest.LTX(t, 6, 6, nine.Add(2*time.Hour), "more")
	r.m.Put(rsBucket, hgLoc+"/0000/0000000000000006-0000000000000006.ltx", whole[:len(whole)*2/3])
	if exit, said := r.run(); exit != 0 || !strings.Contains(said, "nothing to allow.\nIt compared names, numbers and sizes, and "+unread) {
		t.Errorf("exit %d\n%s", exit, said)
	}
	if exit, said := r.run("--dir", filepath.Join(t.TempDir(), "look")); exit != 1 || !strings.Contains(said, "STOP: what a start would use couldn't be made: ") || !strings.Contains(said, callThem) || strings.Contains(said, "nothing to allow") || strings.Contains(said, "It read the files") {
		t.Errorf("with --dir: exit %d\n%s", exit, said)
	}
	// Its header is no header: the room it needs can't be told either.
	r.m.Put(rsBucket, hgLoc+"/0000/0000000000000006-0000000000000006.ltx", []byte(strings.Repeat("x", 300)))
	if exit, said := r.run("--dir", filepath.Join(t.TempDir(), "look")); exit != 1 || !strings.Contains(said, "STOP: this backup gives no database, or can't be judged: ") || !strings.Contains(said, callThem) || strings.Contains(said, "nothing to allow") {
		t.Errorf("no header, with --dir: exit %d\n%s", exit, said)
	}
	refused := newAllowRun(t, true)
	if exit, said := refused.run(); exit != 1 || !strings.Contains(said, unread) {
		t.Errorf("a refused start: exit %d\n%s", exit, said)
	}
	if exit, said := refused.run("--dir", filepath.Join(t.TempDir(), "look")); exit != 1 || !strings.Contains(said, "The others were compared by name, number and size only.") {
		t.Errorf("a refused start with --dir: exit %d\n%s", exit, said)
	}
}

// A backup in storage generations: no start is refused for hidden files there,
// so there is nothing to look at, and it isn't said that all is well.
func TestAllowStartOfStorageGenerations(t *testing.T) {
	newHGFixture(t)
	var out bytes.Buffer
	exit := allowStart{Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1", Prefix: "hib"}, Out: &out, Err: &out}.run(t.Context(), []string{hgHost})
	if said := out.String(); exit != 1 || !strings.Contains(said, "in storage generations, where no start is refused for this. carlos db pull and a restore to an earlier moment can be: ") || !strings.Contains(said, "call the platform's engineers") || strings.Contains(said, "nothing to allow") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}
