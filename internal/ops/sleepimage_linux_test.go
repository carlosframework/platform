package ops

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

const sleepHost = "sleep.example.com"

func sleepingFixture(t *testing.T) (*runFx, string) {
	t.Helper()
	fx := newRunFx(t)
	fx.putRecord(fxAccount, sleepHost, fxCreated, nil)
	path := provision.NestedDBPath(fx.dataDir, sleepHost)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	fx.addRoute(registry.Route{Host: sleepHost, DBPath: path, Hibernate: true, Kind: "instance", Provisioned: true, Region: fxRegion})
	dir := t.TempDir()
	src := dbdoortest.Replicate(t, dir, 2)
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	fx.replicaFor[fx.prefix(sleepHost)] = dir
	swap(t, &verifyAt, verifyDrillAt)
	return fx, path
}

func sleepNight(t *testing.T, fx *runFx, at time.Time, state string) dbverify.Verdict {
	t.Helper()
	fx.clock.Advance(at.Sub(fx.clock.Now()))
	fx.writeSelf(fxSelf, false)
	var code int
	out := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	v := fx.published(fxSelf).Hosts[sleepHost]
	local, err := fx.localCopy()
	if err != nil {
		t.Fatal(err)
	}
	fail := state == imageDiffers
	alerts, err := metrics.ReadVerify(localVerifyPath(fx.dataDir), at)
	if err != nil || alerts == nil || slices.Contains(alerts.Failed, sleepHost) != fail {
		t.Fatalf("alert input: %+v, %v", alerts, err)
	}
	if v.ImageCheck != state || (code != 0) != fail || (v.Result == dbverify.ResultFailed) != fail || (v.Reason == ReasonStale) != fail || local.Hosts[sleepHost].ImageCheck != state {
		t.Fatalf("want %s, exit %d: %+v\n%s\n%s", state, code, v, out, fx.logs)
	}
	return v
}

// A real second process commits while Litestream is closed. No upload
// occurs between the passing and failing nights.
func TestSleepingOutsideCommit(t *testing.T) {
	if os.Getenv("CARLOS_TEST_SLEEP_IMPORT") == "1" {
		db, err := sql.Open("sqlite", "file:"+sleepHost+".db?mode=rw")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO t(body) VALUES ('outside')"); err != nil {
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	fx, path := sleepingFixture(t)
	first := sleepNight(t, fx, time.Now().Add(time.Second), imageMatches)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSleepingOutsideCommit$")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{"CARLOS_TEST_SLEEP_IMPORT=1"}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	second := sleepNight(t, fx, time.Now().Add(time.Hour), imageDiffers)
	if first.TXID == 0 || second.TXID != first.TXID || second.Freshness != dbverify.FreshnessStale {
		t.Fatal("wrong position or failure")
	}
}

// F_GETLK reports conflicts with other processes only. Keep the WAL
// writer in a child, including the test that leaves a transaction open.
// The child owns all SQLite connections and the drill never takes a lock.
func TestSleepingWriterChild(t *testing.T) {
	if os.Getenv("CARLOS_SLEEP_WRITER") != "1" {
		t.Skip("child only")
	}
	db, err := sql.Open("sqlite", "file:"+sleepHost+".db?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		q := "INSERT INTO t(body) VALUES ('import')"
		switch input.Text() {
		case "commit":
		case "begin":
			q = "BEGIN IMMEDIATE; " + q
		case "rollback":
			q = "ROLLBACK"
		default:
			t.Fatal("unexpected writer command")
		}
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
		fmt.Println("ready")
	}
	if err = input.Err(); err != nil {
		t.Fatal(err)
	}
}

func liveWriter(t *testing.T, path string) func(string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSleepingWriterChild$")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{"CARLOS_SLEEP_WRITER=1"}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	ready := bufio.NewScanner(out)
	return func(action string) {
		t.Helper()
		if _, err := fmt.Fprintln(in, action); err != nil {
			t.Fatal(err)
		}
		if !ready.Scan() || ready.Text() != "ready" {
			t.Fatalf("writer: %q, %v", ready.Text(), ready.Err())
		}
	}
}

func TestSleepingRepeatedRecentDifference(t *testing.T) {
	fx, path := sleepingFixture(t)
	write := liveWriter(t, path)
	write("commit")
	now := time.Now().Add(time.Minute)
	first := sleepNight(t, fx, now, imageRecent)
	if first.ImageMismatch == "" || !first.OK() {
		t.Fatalf("missing evidence: %+v", first)
	}
	write("commit")
	tomorrow := now.Add(24 * time.Hour)
	if err := os.Chtimes(path+"-wal", tomorrow.Add(-time.Minute), tomorrow.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	second := sleepNight(t, fx, tomorrow, imageDiffers)
	if second.TXID != first.TXID || !second.MismatchSince.Equal(now) {
		t.Fatal("lost prior mismatch")
	}
}

func TestSleepingWALObservation(t *testing.T) {
	fx, path := sleepingFixture(t)
	write := liveWriter(t, path)
	write("commit")
	write("begin")
	sleepNight(t, fx, time.Now().Add(30*time.Minute), imageChanged)
	write("rollback")
	read := func() [][]byte {
		var files [][]byte
		for _, s := range []string{"", "-wal", "-shm"} {
			body, err := os.ReadFile(path + s)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, body)
		}
		return files
	}
	before := read()
	sleepNight(t, fx, time.Now().Add(time.Hour), imageDiffers)
	for i, after := range read() {
		if !bytes.Equal(before[i], after) {
			t.Fatalf("changed file %d", i)
		}
	}
}

func TestSleepingExclusions(t *testing.T) {
	fx, path := sleepingFixture(t)
	fx.holdLease(sleepHost)
	sleepNight(t, fx, time.Now().Add(time.Minute), imageAwake)
	swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
		return false, "old", time.Now(), nil
	})
	sleepNight(t, fx, time.Now().Add(2*time.Minute), imageLease)
	swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
		return false, "", time.Time{}, nil
	})
	sleepNight(t, fx, time.Now().Add(-time.Minute), imageChanged)
	if err := os.Symlink(path, path+"-wal"); err != nil {
		t.Fatal(err)
	}
	sleepNight(t, fx, time.Now().Add(time.Hour), imageUnreadable)
}

// A sparse pair isolates the comparison cost from device throughput.
// Run explicitly with -bench BenchmarkSleepingImage4GiB -benchtime=1x.
func BenchmarkSleepingImage4GiB(b *testing.B) {
	const size = 4 << 30
	dir := b.TempDir()
	live, copyPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "copy.db")
	for _, p := range []string{live, copyPath} {
		db, err := sql.Open("sqlite", p)
		if err != nil {
			b.Fatal(err)
		}
		if _, err = db.Exec("CREATE TABLE t(id INTEGER)"); err != nil {
			b.Fatal(err)
		}
		if err = db.Close(); err != nil {
			b.Fatal(err)
		}
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			b.Fatal(err)
		}
		var pages [4]byte
		binary.BigEndian.PutUint32(pages[:], size/4096)
		if _, err = f.WriteAt(pages[:], 28); err != nil {
			b.Fatal(err)
		}
		if err = f.Close(); err != nil {
			b.Fatal(err)
		}
		if err = os.Truncate(p, size); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.SetBytes(2 * size)
	b.ResetTimer()
	for range b.N {
		if got := compareSleeping(b.Context(), live, copyPath, time.Now().Add(time.Second)); got.state != imageMatches {
			b.Fatal(got)
		}
	}
}

func TestSleepingMismatchBinding(t *testing.T) {
	now := time.Now()
	v := dbverify.Verdict{Identity: dbverify.Identity{Host: sleepHost, Incarnation: "first"}, TXID: 3, Prefix: "hib/sleep", BracketOpenedAt: now}
	result := imageResult{state: imageDiffers, last: now.Add(-time.Minute), inode: 2}
	fx := newDrillFx(t)
	d := fx.drill()
	if got := d.imageVerdict(&v, drillIdentity{}, result); got != imageRecent {
		t.Fatal(got)
	}
	v.ImageCheck = imageRecent
	d.Prior = &dbverify.Record{Hosts: map[string]dbverify.Verdict{sleepHost: v}}
	for _, change := range []string{"txid", "lifetime", "prefix", "inode", "generation", "same night"} {
		next, r := v, result
		next.BracketOpenedAt = now.Add(24 * time.Hour)
		switch change {
		case "txid":
			next.TXID++
		case "lifetime":
			next.Identity.Incarnation = "second"
		case "prefix":
			next.Prefix = "elsewhere"
		case "generation":
			r.generation = "other"
		case "inode":
			r.inode++
		case "same night":
			next.BracketOpenedAt = now.Add(time.Hour)
		}
		r.last = next.BracketOpenedAt.Add(-time.Minute)
		if got := d.imageVerdict(&next, drillIdentity{}, r); got != imageRecent {
			t.Errorf("%s reused mismatch: %s", change, got)
		}
	}
}

func TestSleepingUsesOneListingAndTwoLeaseReads(t *testing.T) {
	fx, _ := sleepingFixture(t)
	var mu sync.Mutex
	lists := map[string]map[int]int{}
	opens, locks := 0, 0
	swap(t, &openReplica, func(_ context.Context, _, prefix, _ string) (dbdoor.ReplicaReader, error) {
		opens++
		return &countingReader{ReplicaClient: lsfile.NewReplicaClient(fx.replicaFor[prefix]), mu: &mu, lists: lists, prefix: prefix, t: t}, nil
	})
	swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
		locks++
		return false, "", time.Time{}, nil
	})
	sleepNight(t, fx, time.Now().Add(time.Hour), imageMatches)
	if opens != 1 || locks != 2 {
		t.Fatalf("%d resolutions, %d locks", opens, locks)
	}
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		if n := lists[fx.prefix(sleepHost)][level]; n != 1 {
			t.Errorf("level %d listed %d times", level, n)
		}
	}
}

func TestSleepingNeedsFixedHome(t *testing.T) {
	d := Drill{fixedDir: t.TempDir()}
	rt := HibernatingRoute{Host: sleepHost, Hibernate: true, DBPath: provision.NestedDBPath(d.fixedDir, sleepHost), image: imageRoute{provisioned: true}}
	id := drillIdentity{fixed: true}
	for _, c := range []struct {
		name, want string
		change     func(*HibernatingRoute)
	}{
		{"unprovisioned", imageHome, func(r *HibernatingRoute) { r.image.provisioned = false }},
		{"wrong path", imageHome, func(r *HibernatingRoute) { r.DBPath = provision.NestedDBPath(d.fixedDir, "another.example.com") }},
		{"HA", imagePlacement, func(r *HibernatingRoute) { r.HA = true }},
		{"sidecar", imagePlacement, func(r *HibernatingRoute) { r.Sidecar = true }},
		{"daily", imageClass, func(r *HibernatingRoute) { r.image.class = registry.ReplicationDaily }},
		{"unknown class", imageClass, func(r *HibernatingRoute) { r.image.class = "future" }},
		{"batched", "", func(r *HibernatingRoute) { r.image.class = registry.ReplicationBatched }},
	} {
		r := rt
		c.change(&r)
		if got := d.imageExclusion(r, id); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if d.imageExclusion(rt, drillIdentity{}) != imageHome {
		t.Fatal("unbound source admitted")
	}
}

func TestSleepingRejectsInvalidWALAndReplacedSource(t *testing.T) {
	_, path := sleepingFixture(t)
	var s imageSource
	defer s.close()
	if why := s.open(path); why != "" {
		t.Fatal(why)
	}
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(moved)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	if s.stable(path) {
		t.Fatal("replaced database accepted")
	}
	if err = os.WriteFile(path+"-wal", []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := compareSleeping(t.Context(), path, moved, time.Now().Add(time.Hour)); got.state != imageInvalid {
		t.Fatal(got)
	}
}

func TestSleepingNormalUploadDelayClearsWithoutAlarm(t *testing.T) {
	fx, path := sleepingFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO t(body) VALUES ('delayed')"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Minute)
	sleepNight(t, fx, now, imageRecent)
	// A fresh file replica is the image after the delayed upload.
	dir := t.TempDir()
	dbdoortest.Sync(t, path, dir)
	fx.replicaFor[fx.prefix(sleepHost)] = dir
	v := sleepNight(t, fx, now.Add(24*time.Hour), imageMatches)
	if v.ImageMismatch != "" || !v.MismatchSince.IsZero() {
		t.Fatalf("match retained a mismatch: %+v", v)
	}
}

func TestSleepingChangeInsideClosingBracket(t *testing.T) {
	fx, path := sleepingFixture(t)
	result := compareSleeping(t.Context(), path, path, time.Now().Add(time.Second))
	if result.state != imageMatches {
		t.Fatal(result.state)
	}
	if err := os.Truncate(path, 28); err != nil {
		t.Fatal(err)
	}
	if got := fx.drill().imageVerdict(&dbverify.Verdict{BracketOpenedAt: time.Now()}, drillIdentity{}, result); got != imageChanged {
		t.Fatalf("used a changed image: %s", got)
	}
}

// Clean stop bookkeeping is deliberately not an input. Both groups
// without a lock use real restored images, including every instance
// lacking a clean record. A stale lock is distinguishable from no lock.
func TestSleepingFourGroups(t *testing.T) {
	fx := newRunFx(t)
	dir := t.TempDir()
	data, err := os.ReadFile(dbdoortest.Replicate(t, dir, 1))
	if err != nil {
		t.Fatal(err)
	}
	fx.replica = dir
	want := make(map[string]string)
	lock := make(map[string]string)
	for _, g := range []struct {
		name, state string
		n           int
	}{
		{"clean", imageMatches, 53},
		{"no-record", imageMatches, 8},
		{"expired", imageLease, 7},
		{"awake", imageAwake, 14},
	} {
		for i := range g.n {
			host := fmt.Sprintf("%s-%02d.example.com", g.name, i)
			path := provision.NestedDBPath(fx.dataDir, host)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			fx.addRoute(registry.Route{Host: host, DBPath: path, Hibernate: true, Kind: "instance", Provisioned: true, Region: fxRegion, Replication: registry.ReplicationStream})
			fx.putRecord(fxAccount, host, fxCreated, nil)
			want[host] = g.state
			lock[fx.prefix(host)] = g.state
		}
	}
	now := time.Now().Add(time.Minute)
	fx.clock.Advance(now.Sub(fx.clock.Now()))
	fx.writeSelf(fxSelf, false)
	calls := 0
	swap(t, &lockState, func(_ context.Context, _, prefix, _ string) (bool, string, time.Time, error) {
		calls++
		switch lock[prefix] {
		case imageLease:
			return false, selfOwner(fxSelf), now.Add(-time.Hour), nil
		case imageAwake:
			return true, selfOwner(fxSelf), now.Add(time.Minute), nil
		default:
			return false, "", time.Time{}, nil
		}
	})
	var code int
	out := captureStdout(t, func() { code = fx.runner().run(t.Context()) })
	record := fx.published(fxSelf)
	if code != 0 || calls != len(want)+14+61 || len(record.Hosts) != len(want) {
		t.Fatalf("exit %d, lease reads %d, recorded %d", code, calls, len(record.Hosts))
	}
	for _, line := range []string{
		"hibernate-verify: 61 matched, 0 differed, 0 not behind by counter, 21 restored with unknown freshness (82 visited, 82 in the record)",
		"hibernate-verify: image comparison unknown for 7 (lease state unclear)",
		"hibernate-verify: image comparison unknown for 14 (instance awake or lease held)",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Fatalf("missing total %q", line)
		}
	}
	for host, state := range want {
		v := record.Hosts[host]
		if !v.OK() || v.UnverifiedRuns != 0 || v.ImageCheck != state || !strings.Contains(out, host+" ") {
			t.Fatalf("%s wanted %q, got %+v", host, state, v)
		}
		if reason := imageSkipReason(state); reason != "" && !strings.Contains(out, fmt.Sprintf("           image comparison unknown: %s\n", reason)) {
			t.Errorf("missing reason %s", reason)
		}
		if state != imageMatches && (v.Freshness != dbverify.FreshnessUnknown || !strings.Contains(out, "UNKNOWN    "+host+" ")) {
			t.Fatalf("%s missing unknown row", host)
		}
	}
}

// The planner has already picked the old image when the final upload
// releases its lease. It must not be judged against the now sleeping DB.
func TestSleepingLeaseInterleaving(t *testing.T) {
	for _, handoff := range []bool{false, true} {
		t.Run(fmt.Sprint("handoff=", handoff), func(t *testing.T) {
			fx, path := sleepingFixture(t)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if !handoff {
				writeCounterDB(t, path, 10)
			}
			listed := false
			fx.onList[fx.prefix(sleepHost)] = func() { listed = true }
			calls := 0
			swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
				calls++
				if !listed {
					return true, selfOwner(fxSelf), time.Now().Add(time.Hour), nil
				}
				if handoff {
					return true, selfOwner("box-b"), time.Now().Add(time.Hour), nil
				}
				return false, "", time.Time{}, nil
			})
			v := sleepNight(t, fx, time.Now().Add(time.Hour), imageLease)
			if !listed || calls != 2 || fx.localReads.Load() != 0 || v.Freshness != dbverify.FreshnessUnknown {
				t.Fatalf("listed %t, %d locks, %d counter reads: %+v", listed, calls, fx.localReads.Load(), v)
			}
		})
	}
}

func TestSleepingStaleLifetime(t *testing.T) {
	fx, path := sleepingFixture(t)
	_, err := provision.WriteHostIncarnation(t.Context(), fx.store, sleepHost, provision.HostIncarnation{
		Incarnation: 2, State: provision.SlotLive, Account: fxAccount, App: fxApp}, "")
	if err != nil {
		t.Fatal(err)
	}
	sleepNight(t, fx, time.Now().Add(time.Hour), imageHome)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeCounterDB(t, path, 5)
	sleepNight(t, fx, time.Now().Add(25*time.Hour), imageHome)
}

func TestSleepingTimeoutPreservesFirstNight(t *testing.T) {
	now := time.Now().UTC()
	d := newDrillFx(t).drill()
	first := dbverify.Verdict{Identity: dbverify.Identity{Host: sleepHost, Incarnation: "first"}, TXID: 3, Prefix: "hib/sleep", BracketOpenedAt: now, Result: dbverify.ResultPassed}
	r := imageResult{state: imageDiffers, last: now.Add(-time.Minute), inode: 2}
	first.ImageCheck = d.imageVerdict(&first, drillIdentity{}, r)
	d.Prior = &dbverify.Record{Hosts: map[string]dbverify.Verdict{sleepHost: first}}
	timeout := first
	timeout.BracketOpenedAt = now.Add(24 * time.Hour)
	timeout.ImageMismatch = ""
	timeout.MismatchSince = time.Time{}
	timeout.ImageCheck = d.imageVerdict(&timeout, drillIdentity{}, imageResult{state: imageLimit})
	d.Prior = dbverify.Merge(d.Prior, fxSelf, timeout.BracketOpenedAt, []string{sleepHost}, map[string]dbverify.Verdict{sleepHost: timeout})
	for _, tx := range []uint64{3, 4} {
		next := timeout
		next.BracketOpenedAt = now.Add(48 * time.Hour)
		next.TXID = tx
		r.last = next.BracketOpenedAt.Add(-time.Minute)
		got := d.imageVerdict(&next, drillIdentity{}, r)
		if (tx == 3 && got != imageDiffers) || (tx == 4 && got != imageRecent) {
			t.Errorf("position %d after timeout: %s", tx, got)
		}
	}
}

func TestSleepingAlertAndRecordCaps(t *testing.T) {
	for _, limit := range []int{dbverify.LocalMax, dbverify.RecordMax} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			fx := newRunFx(t)
			now := fx.clock.Now().UTC()
			vs, fleet := plainCapVerdicts(40, plainCapPad(t, 40, limit, now), now)
			for host, v := range vs {
				if v.OK() {
					v.ImageCheck = imageRecent
					v.ImageMismatch = strings.Repeat("a", 64)
					v.MismatchSince = now
				}
				vs[host] = v
			}
			pub := newVerifyPublisher(t.Context(), fx.store, fxSelf, nil, fleet, nil, fx.dataDir, fx.clock.Now, t.Logf)
			if !pub.publish(RunResults{Verdicts: vs}) {
				t.Fatal("publish failed")
			}
			read, err := metrics.ReadVerify(localVerifyPath(fx.dataDir), now)
			if err != nil || read == nil || !slices.Equal(read.Failed, []string{"big.example.com"}) {
				t.Errorf("missing failure in alerts: %+v %v", read, err)
			}
			body, _, err := fx.store.Get(t.Context(), dbverify.KeyFor(fxSelf))
			if err != nil || len(body) > dbverify.RecordMax {
				t.Errorf("published %d bytes: %v", len(body), err)
			}
			rec := fx.published(fxSelf)
			for h, v := range vs {
				got := rec.Hosts[h]
				if got.Result != v.Result || got.ImageMismatch != v.ImageMismatch || !got.MismatchSince.Equal(v.MismatchSince) {
					t.Fatalf("lost verdict or evidence for %s", h)
				}
			}
		})
	}
}

func TestSleepingLateLease(t *testing.T) {
	for _, different := range []bool{false, true} {
		t.Run(fmt.Sprint("different=", different), func(t *testing.T) {
			fx, path := sleepingFixture(t)
			if different {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec("INSERT INTO t(body) VALUES ('outside')"); err != nil {
					t.Fatal(err)
				}
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			listed := false
			fx.onList[fx.prefix(sleepHost)] = func() { listed = true }
			calls := 0
			swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
				calls++
				if listed {
					return true, selfOwner(fxSelf), time.Now().Add(time.Hour), nil
				}
				return false, "", time.Time{}, nil
			})
			v := sleepNight(t, fx, time.Now().Add(time.Hour), imageLease)
			if calls != 2 || v.Freshness != dbverify.FreshnessUnknown || v.ImageMismatch != "" {
				t.Fatalf("calls %d, verdict %+v", calls, v)
			}
		})
	}
}

func TestSleepingCopyBoundary(t *testing.T) {
	now := time.Now().UTC()
	d := newDrillFx(t).drill()
	id := drillIdentity{instance: &provision.Record{}}
	v := dbverify.Verdict{Identity: dbverify.Identity{Host: sleepHost, Incarnation: "one"}, Result: dbverify.ResultPassed, TXID: 3, Prefix: "hib/sleep", BracketOpenedAt: now}
	r := imageResult{state: imageDiffers, generation: "g1", last: now.Add(-time.Minute), inode: 2}
	v.ImageCheck = d.imageVerdict(&v, id, r)
	d.Prior = &dbverify.Record{Hosts: map[string]dbverify.Verdict{sleepHost: v}}
	for _, change := range []string{"rehome", "generation", "prefix", "txid"} {
		t.Run(change, func(t *testing.T) {
			next, obs := v, r
			next.BracketOpenedAt = now.Add(24 * time.Hour)
			next.ImageMismatch, next.MismatchSince = "", time.Time{}
			obs.last = next.BracketOpenedAt.Add(-time.Minute)
			copyID := drillIdentity{instance: &provision.Record{}}
			switch change {
			case "rehome":
				copyID.instance.RegionChangedAt = now
			case "generation":
				obs.generation = "g2"
			case "prefix":
				next.Prefix = "elsewhere"
			case "txid":
				next.TXID++
			}
			unknown := next
			obs.state = imageLimit
			unknown.ImageCheck = d.imageVerdict(&unknown, copyID, obs)
			merged := dbverify.Merge(d.Prior, fxSelf, next.BracketOpenedAt, []string{sleepHost}, map[string]dbverify.Verdict{sleepHost: unknown})
			if merged.Hosts[sleepHost].ImageMismatch != "" {
				t.Error("old evidence survived copy change")
			}
			obs.state = imageDiffers
			if got := d.imageVerdict(&next, copyID, obs); got != imageRecent || !next.MismatchSince.Equal(next.BracketOpenedAt) {
				t.Errorf("reused old date: %s", got)
			}
		})
	}
}

func TestSleeping6400Differences(t *testing.T) {
	now := time.Now().UTC()
	rec := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: now, Hosts: map[string]dbverify.Verdict{}}
	for i := range 6400 {
		host := fmt.Sprintf("sleeping-%04d.example.org", i)
		rec.Hosts[host] = dbverify.Verdict{Result: dbverify.ResultFailed, Reason: ReasonStale,
			Identity: dbverify.Identity{Account: fxAccount, App: fxApp, Region: fxRegion, Host: host, Incarnation: strings.Repeat("a", 64)},
			Prefix:   "instances/" + host, TXID: 12345, RestoredBytes: 268435456, Freshness: dbverify.FreshnessStale,
			FirstSeen: now, VerifiedAt: now, WrittenAt: now, LastDecidedAt: now, BracketOpenedAt: now,
			ImageCheck: imageDiffers, ImageMismatch: strings.Repeat("b", 64), MismatchSince: now}
	}
	fx := newRunFx(t)
	if err := dbverify.Publish(t.Context(), fx.store, rec); err != nil {
		t.Error(err)
	} else {
		count := 0
		got := fx.published(fxSelf)
		for _, v := range got.Hosts {
			if v.ImageMismatch != "" {
				count++
			}
		}
		if got.Failures() != 6400 || count != 512 {
			t.Errorf("failures %d, bindings %d", got.Failures(), count)
		}
	}
	if err := writeLocalVerify(fx.dataDir, rec); err != nil {
		t.Error(err)
	} else if r, err := metrics.ReadVerify(localVerifyPath(fx.dataDir), now); err != nil || len(r.Failed) != 6400 {
		t.Fatal("lost alerts")
	}
}

func TestSleepingFullSlots(t *testing.T) {
	for _, scenario := range []string{"full", "departed", "recovered"} {
		t.Run(scenario, func(t *testing.T) {
			fx, path := sleepingFixture(t)
			reg, err := registry.Open(fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			yesterday := time.Now().UTC().Add(-24 * time.Hour)
			prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: yesterday, Hosts: map[string]dbverify.Verdict{}}
			for i := range 512 {
				h := fmt.Sprintf("prior-%03d.example.com", i)
				prior.Hosts[h] = dbverify.Verdict{Result: dbverify.ResultPassed, VerifiedAt: yesterday,
					ImageCheck: imageRecent, ImageMismatch: strings.Repeat("a", 64), MismatchSince: yesterday}
				if i == 0 && scenario == "departed" {
					continue
				}
				p := provision.NestedDBPath(fx.dataDir, h)
				if err := reg.Upsert(registry.Route{Host: h, DBPath: p, Account: fxAccount, App: fxApp,
					Hibernate: true, Kind: "instance", Provisioned: true, Region: fxRegion}); err != nil {
					t.Fatal(err)
				}
				if i == 0 && scenario == "recovered" {
					fx.putRecord(fxAccount, h, fxCreated, nil)
					fx.replicaFor[fx.prefix(h)] = fx.replicaFor[fx.prefix(sleepHost)]
					if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
						t.Fatal(err)
					}
					body, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, body, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := dbverify.Publish(t.Context(), fx.store, prior); err != nil {
				t.Fatal(err)
			}
			liveWriter(t, path)("commit")
			r := fx.runner()
			r.Max = 1 // The new host is visited before any recovery can free a slot.
			if scenario == "recovered" {
				r.Max = 2
			}
			now := time.Now().Add(time.Hour)
			fx.clock.Advance(now.Sub(fx.clock.Now()))
			fx.writeSelf(fxSelf, false)
			var code int
			out := captureStdout(t, func() { code = r.run(t.Context()) })
			got := fx.published(fxSelf)
			v := got.Hosts[sleepHost]
			if code != 1 || v.Result != dbverify.ResultFailed || v.Reason != ReasonStale || v.ImageCheck != imageDiffers {
				t.Errorf("exit %d, image %q, result %q, reason %q\n%s", code, v.ImageCheck, v.Result, v.Reason, out)
			}
			if alerts, err := metrics.ReadVerify(localVerifyPath(fx.dataDir), now); err != nil || alerts == nil || !slices.Contains(alerts.Failed, sleepHost) {
				t.Errorf("missing local alert for new mismatch: %v", err)
			}
			old, present := got.Hosts["prior-000.example.com"]
			if (scenario == "departed" && present) || (scenario == "recovered" && old.ImageCheck != imageMatches) {
				t.Errorf("expected %s host, present %t, image %q", scenario, present, old.ImageCheck)
			}
			n := 0
			for _, row := range got.Hosts {
				if row.ImageMismatch != "" {
					n++
				}
			}
			if n != 512 || (v.ImageMismatch != "") != (scenario != "full") {
				t.Errorf("saved %d observations, new host saved %t", n, v.ImageMismatch != "")
			}
		})
	}
}

func TestSleepingEvidenceLimitedByBytes(t *testing.T) {
	now := time.Now().UTC()
	rec := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: now, Hosts: map[string]dbverify.Verdict{}}
	for i := range 10 {
		rec.Hosts[fmt.Sprint(i)] = dbverify.Verdict{Result: dbverify.ResultFailed, Reason: ReasonStale, FirstSeen: now}
	}
	base, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for h, v := range rec.Hosts {
		v.ImageMismatch, v.MismatchSince = strings.Repeat("a", 64), now
		rec.Hosts[h] = v
	}
	limit := len(base) + 150
	raw, err := dbverify.MarshalFitted(rec, limit)
	if err != nil || len(raw) > limit {
		t.Fatalf("fitting: %d bytes, %v", len(raw), err)
	}
	var fit dbverify.Record
	if err = json.Unmarshal(raw, &fit); err != nil {
		t.Fatal(err)
	}
	if fit.Failures() != 10 || len(dbverify.ImageSlots(&fit)) != 1 || len(dbverify.ImageSlots(rec)) != 10 {
		t.Fatal("lost failures, exceeded budget or mutated source")
	}
}
