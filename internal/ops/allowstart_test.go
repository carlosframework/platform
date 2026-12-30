package ops

import (
	"bytes"
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
)

const (
	four   = hgLoc + "/0000/0000000000000004-0000000000000004.ltx"
	five   = hgLoc + "/0000/0000000000000005-0000000000000005.ltx"
	snap5  = hgLoc + "/0009/0000000000000001-0000000000000005.ltx"
	snap7  = hgLoc + "/0009/0000000000000001-0000000000000007.ltx"
	lockAt = hgLoc + "/lock.json"
)

var nine = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) // when PutRefusedBackup's snapshot was made

type allowRun struct {
	t    *testing.T
	m    *leasetest.VersionedBucket
	free uint64
	root bool
	// changes: a test changes the bucket while the command runs
	changes bool
	check   func(context.Context, string) error
}

// run runs the command, which must leave the bucket as it is whatever it is
// asked.
func (r *allowRun) run(args ...string) (int, string) {
	r.t.Helper()
	return r.runWith(r.t.Context(), args...)
}

func (r *allowRun) runWith(ctx context.Context, args ...string) (int, string) {
	r.t.Helper()
	before := r.m.Snapshot()
	var out bytes.Buffer
	code := allowStart{Root: r.root, Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1", Prefix: "hib"}, Out: &out, Err: &out,
		Free: func(string) (uint64, error) { return r.free, nil }, Check: r.check}.run(ctx, append([]string{hgHost}, args...))
	if !r.changes && r.m.Snapshot() != before {
		r.t.Errorf("it changed the bucket:\n%s", out.String())
	}
	return code, out.String()
}

// look makes the databases in dir, and gives the codes it prints.
func (r *allowRun) look() (dir string, codes []string, exit int, said string) {
	r.t.Helper()
	dir = filepath.Join(r.t.TempDir(), "look")
	exit, said = r.run("--dir", dir)
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		r.t.Fatalf("%v %v\n%s", st, err, said)
	}
	for _, m := range regexp.MustCompile("code of that database: (.*)").FindAllStringSubmatch(said, -1) {
		codes = append(codes, m[1])
	}
	return dir, codes, exit, said
}

func (r *allowRun) start() (string, error) {
	r.t.Helper()
	db := filepath.Join(r.t.TempDir(), "o.db")
	ok, err := lease.Restore(r.t.Context(), db, rsBucket, hgLoc, "us-east-1")
	if err == nil && !ok {
		r.t.Fatal("nothing restored")
	}
	return db, err
}

// putMarker leaves the instance's lock as an HA release leaves it.
func (r *allowRun) putMarker(m hafresh.Marker) {
	r.t.Helper()
	m.V, m.Box, m.IID = 1, "a", "i-a"
	body, err := hafresh.MarkerBody(7, m)
	if err != nil {
		r.t.Fatal(err)
	}
	r.m.Put(rsBucket, lockAt, body)
}

func newAllowRun(t *testing.T, oneBox bool) *allowRun {
	r := &allowRun{t: t, m: serveBucket(t), free: 1 << 40, check: lease.CheckDBContext}
	leasetest.PutRefusedBackup(t, r.m, rsBucket, hgLoc, oneBox)
	if !oneBox { // the next box's rows are others
		r.m.Put(rsBucket, four, leasetest.LTX(t, 4, 4, nine.Add(time.Hour), "theirs"))
		r.m.Put(rsBucket, five, leasetest.LTX(t, 5, 5, nine.Add(61*time.Minute), "theirs"))
	}
	return r
}

func valuesIn(t *testing.T, path string) (v string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRowContext(t.Context(), "SELECT group_concat(v) FROM t").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// What two people read: both databases with their codes, the snapshot by its
// name in the folder, who holds the lock, and never that it is safe.
func TestAllowStartShows(t *testing.T) {
	for _, oneBox := range []bool{true, false} {
		r := newAllowRun(t, oneBox)
		dir, codes, exit, said := r.look()
		if exit != 1 || len(codes) != 2 || (codes[0] == codes[1]) != oneBox {
			t.Fatalf("one box %v: exit %d, codes %v\n%s", oneBox, exit, codes, said)
		}
		newest, without := valuesIn(t, filepath.Join(dir, "newest.db")), valuesIn(t, filepath.Join(dir, "without-the-snapshot.db"))
		if newest != "kept" || (without == "kept") != oneBox {
			t.Errorf("one box %v: %s, and without the snapshot %s", oneBox, newest, without)
		}
		for _, want := range []string{"nobody holds its lock\n", "that snapshot in the backup's folder: " + strings.TrimPrefix(snap5, hgLoc+"/") + "\n", "None of this says that it is safe", "leave out 2 files"} {
			if !strings.Contains(said, want) {
				t.Errorf("it doesn't say %q:\n%s", want, said)
			}
		}
		if strings.Contains(said, "STOP") {
			t.Errorf("it says stop:\n%s", said)
		}
	}
}

// Where taking the snapshot out would lose something, or give nothing to start
// from, it says stop.
func TestAllowStartSaysStop(t *testing.T) {
	const ahead, nothing = "Uploads are missing", "there is no database to start from without the snapshot"
	for name, tc := range map[string]struct {
		put  func(r *allowRun)
		says []string
		not  string
	}{
		"a snapshot goes further than the uploads": {func(r *allowRun) {
			r.m.Put(rsBucket, snap7, leasetest.LTX(r.t, 1, 7, nine.Add(time.Minute), "newest"))
			r.m.Put(rsBucket, four, leasetest.LTX(r.t, 4, 4, nine.Add(time.Hour), "other"))
		}, []string{ahead, "a start would use the snapshot 0000000000000001-0000000000000007", "the first start in storage generations would use the snapshot 0000000000000001-0000000000000005"}, nothing},
		"only the first start in generations is refused": {func(r *allowRun) {
			r.m.Put(rsBucket, snap7, leasetest.LTX(r.t, 1, 7, nine.Add(3*time.Hour), "newest"))
		}, []string{ahead, "the first start in storage generations would use the snapshot 0000000000000001-0000000000000005"}, "\na start would use"},
		"a merged file goes further": {func(r *allowRun) {
			r.m.Put(rsBucket, hgLoc+"/0001/0000000000000004-0000000000000006.ltx", leasetest.LTX(r.t, 4, 6, nine.Add(time.Hour), "merged"))
		}, []string{ahead}, nothing},
		"the files before it were cleaned up": {func(r *allowRun) {
			r.m.BareDelete(rsBucket, hgLoc+"/0000/0000000000000001-0000000000000001.ltx")
		}, []string{nothing}, ahead},
		"the snapshot before it is refused too": {func(r *allowRun) {
			r.m.Put(rsBucket, hgLoc+"/0009/0000000000000001-0000000000000003.ltx", leasetest.LTX(r.t, 1, 3, nine, "older"))
			r.m.Put(rsBucket, hgLoc+"/0000/0000000000000002-0000000000000002.ltx", leasetest.LTX(r.t, 2, 2, nine.Add(time.Hour), "two"))
		}, []string{nothing, "that start would be refused as well"}, ahead},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAllowRun(t, true)
			tc.put(r)
			_, _, exit, said := r.look()
			for _, want := range tc.says {
				if !strings.Contains(said, want) {
					t.Errorf("it doesn't say %q:\n%s", want, said)
				}
			}
			if exit != 1 || strings.Contains(said, tc.not) {
				t.Errorf("exit %d, and it may not say %q:\n%s", exit, tc.not, said)
			}
		})
	}
}

func TestAllowStartSaysWhoHoldsTheLock(t *testing.T) {
	held := func(for_ time.Duration, more string) func(r *allowRun) {
		return func(r *allowRun) {
			r.m.Put(rsBucket, lockAt, []byte(`{"generation":3,"expires_at":"`+time.Now().Add(for_).UTC().Format(time.RFC3339)+`","owner":"box/v1;ref=a;iid=i-a;pid=9"`+more+`}`))
		}
	}
	for want, put := range map[string]func(r *allowRun){
		"box/v1;ref=a;iid=i-a;pid=9 holds its lock until ":                        held(time.Hour, ""),
		"box/v1;ref=a;iid=i-a;pid=9 held its lock until ":                         held(-time.Hour, ""),
		"a newer release wrote its lock, ":                                        held(-time.Hour, `,"carlos_new":1`),
		"nobody holds its lock. Box a let go of it at 2026-12-01T09:00:00Z":       func(r *allowRun) { r.putMarker(hafresh.Marker{Settled: true, At: nine}) },
		"box a let go of its lock, and a write of its own can still arrive until": func(r *allowRun) { r.putMarker(hafresh.Marker{At: time.Now()}) },
	} {
		r := newAllowRun(t, true)
		put(r)
		if exit, said := r.run(); exit != 1 || !strings.Contains(said, "\n"+want) {
			t.Errorf("exit %d, and it doesn't say %q:\n%s", exit, want, said)
		}
	}
	r := newAllowRun(t, true)
	r.m.Put(rsBucket, lockAt, []byte("no lock"))
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "its lock can't be read") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

func TestAllowStartRefusesWhatIsAskedWrongly(t *testing.T) {
	r := newAllowRun(t, true)
	for want, args := range map[string][]string{"one host at a time": {"two.example.com"}, "not defined: -store": {"--store", "c0de"}} {
		if exit, said := r.run(args...); exit != 2 || !strings.Contains(said, want) {
			t.Errorf("%v: exit %d\n%s", args, exit, said)
		}
	}
	r.root = true
	if exit, said := r.run(); exit != 1 || !strings.Contains(said, "refusing to run as root") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

func TestAllowStartNeedsRoom(t *testing.T) {
	r := newAllowRun(t, true)
	r.free = 10
	dir := filepath.Join(t.TempDir(), "d")
	exit, said := r.run("--dir", dir)
	if _, err := os.Stat(dir); exit != 1 || !strings.Contains(said, "there are 10 free") || !os.IsNotExist(err) {
		t.Errorf("exit %d, %v\n%s", exit, err, said)
	}
}

func TestAllowStartOfABackupThatGivesNothing(t *testing.T) {
	r := newAllowRun(t, true)
	for _, n := range []string{"/0000/0000000000000001-0000000000000001.ltx", "/0009/0000000000000001-0000000000000005.ltx"} {
		r.m.BareDelete(rsBucket, hgLoc+n)
	}
	if exit, said := r.run(); exit != 1 || strings.Contains(said, "nothing to allow.") || !strings.Contains(said, "gives no database at all") {
		t.Errorf("exit %d\n%s", exit, said)
	}
}

// serveBucket is an S3 store that this test's commands reach as production's do.
func serveBucket(t *testing.T) *leasetest.VersionedBucket {
	t.Helper()
	m := leasetest.NewVersionedBucket()
	m.AddBucket(rsBucket)
	serve(t, m)
	return m
}

func serve(t *testing.T, m *leasetest.VersionedBucket) {
	t.Helper()
	handler, _ := leasetest.NewS3Server(m)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONFIG_FILE": filepath.Join(t.TempDir(), "absent"), "AWS_SHARED_CREDENTIALS_FILE": filepath.Join(t.TempDir(), "absent"), "CARLOS_S3_ENDPOINT": srv.URL} {
		t.Setenv(k, v)
	}
}
