package console

// The leftover-replica rail on the two create doors (discussion #199). A
// deleted instance or sidecar leaves its replica at instances/<host> and any
// move staging at moves/<host>/, and both are keyed by HOST alone, so the next
// record created on that host would inherit the old database on its first
// wake or through `carlos db pull`. Until the full fix lands, both doors
// refuse a create on a host whose replica or staging prefix in this
// console's data bucket still holds an LTX file. These tests use real
// litestream replicas on disk behind the db door's replica seam, so "holds an
// LTX file" means exactly what the activator would restore from.

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

type leftoverFx struct {
	*consoleFixture
	token string
	root  string        // the fake data bucket: one file replica per prefix
	opens *atomic.Int32 // how many times a door reached for a replica client
}

// leftoverFixture is a console in region ie with a data bucket configured,
// and titogo enabled for both instances and sidecars in ie. Neither manifest
// names a pool: a pooled record's data is on the pool box, which the rail
// skips (TestCreateSkipsTheCheckForPooledRecords).
func leftoverFixture(t *testing.T, code string) *leftoverFx {
	t.Helper()
	fx, token := instanceFixture(t, code)
	im := titoManifest()
	im.Pool = ""
	enableInstances(t, fx, "titogo", im)
	sm := titoSidecarManifest()
	sm.Pool = ""
	enableSidecars(t, fx, "titogo", sm)
	root := t.TempDir()
	fx.srv.cfg.HibernateBucket = "data-test"
	fx.srv.cfg.HibernatePrefix = "instances"
	fx.srv.cfg.Region = "ie"
	fx.srv.cfg.SeedData = release.NewDirStore(root)
	opens := new(atomic.Int32)
	fx.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		opens.Add(1)
		return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
	})
	return &leftoverFx{consoleFixture: fx, token: token, root: root, opens: opens}
}

// leaveReplica writes a real litestream replica where a deleted record's
// activator left it.
func (fx *leftoverFx) leaveReplica(t *testing.T, host string) {
	t.Helper()
	dbdoortest.Replicate(t, filepath.Join(fx.root, activator.HibernatePrefix("instances", host)), 1)
}

// leaveStaging writes one where an abandoned move staged it.
func (fx *leftoverFx) leaveStaging(t *testing.T, host string) {
	t.Helper()
	dbdoortest.Replicate(t, filepath.Join(fx.root, activator.MovesPrefix(host)), 1)
}

// createDoor is one of the two doors, reduced to what the matrix needs.
type createDoor struct {
	name   string
	url    func(fx *consoleFixture) string
	body   string // a create the door accepts on a clean host, in region ie
	host   string // the host that create claims
	exists func(t *testing.T, fx *consoleFixture) bool
}

var leftoverDoors = []createDoor{
	{
		name: "instance",
		url:  func(fx *consoleFixture) string { return instancesURL(fx, "bab", "titogo") },
		body: `{"host":"acme.go.tito.io","region":"ie"}`,
		host: "acme.go.tito.io",
		exists: func(t *testing.T, fx *consoleFixture) bool {
			t.Helper()
			_, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return err == nil
		},
	},
	{
		name: "sidecar",
		url:  func(fx *consoleFixture) string { return sidecarsURL(fx, "bab", "titogo") },
		body: `{"name":"bot","region":"ie"}`,
		host: botHost,
		exists: func(t *testing.T, fx *consoleFixture) bool {
			t.Helper()
			_, err := provision.GetSidecarRecord(context.Background(), fx.rel, "bab", "titogo", "bot")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return err == nil
		},
	},
}

// A host whose replica prefix still holds LTX files is refused with 409,
// and the refusal writes no record.
func TestCreateRefusesLeftoverReplica(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-rep-"+d.name)
			fx.leaveReplica(t, d.host)
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, "still holds data from a deleted") {
				t.Fatalf("create = %d %s, want the leftover-data 409", status, out)
			}
			if d.exists(t, fx.consoleFixture) {
				t.Fatal("a refused create wrote a record anyway")
			}
		})
	}
}

// Published files count too, with no replica beside them, at both doors. A
// listing that fails refuses with 503. Another host's files do not count.
func TestCreateRefusesLeftoverFiles(t *testing.T) {
	for _, d := range leftoverDoors {
		for name, c := range map[string]struct {
			key    string
			broken bool
			none   bool
			want   int
		}{
			"the current files": {key: "instances/" + d.host + "/files/0/app.env", want: http.StatusConflict},
			"an old generation": {key: "instances/" + d.host + "/files/g-1/manifest.json", want: http.StatusConflict},
			"another host's":    {key: "instances/" + d.host + ".example/files/0/app.env", want: http.StatusCreated},
			"unreadable":        {broken: true, want: http.StatusServiceUnavailable},
			"no client":         {none: true, want: http.StatusServiceUnavailable},
		} {
			t.Run(d.name+"/"+name, func(t *testing.T) {
				fx := leftoverFixture(t, "code-left-files-"+d.name)
				data := release.NewDirStore(fx.root)
				fx.srv.cfg.SeedData = data
				if c.broken {
					fx.srv.cfg.SeedData = noPageStore{data}
				} else if c.none {
					fx.srv.cfg.SeedData = nil
				} else if _, err := data.Put(context.Background(), c.key, []byte("x"), ""); err != nil {
					t.Fatal(err)
				}
				status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
				if status != c.want {
					t.Fatalf("create = %d %s, want %d", status, out, c.want)
				}
				if status == http.StatusConflict && !strings.Contains(out, "still holds data from a deleted") {
					t.Fatalf("create = %s, want the leftover-data sentence", out)
				}
				if got := d.exists(t, fx.consoleFixture); got != (c.want == http.StatusCreated) {
					t.Fatalf("record written = %v after %d", got, status)
				}
			})
		}
	}
}

// locksFromSeedData has s read hosts' locks from its data store, for a data
// bucket that is a directory.
func locksFromSeedData(s *Server) {
	s.hostLock = func(ctx context.Context, prefix string) (hafresh.View, error) {
		raw, etag, err := s.cfg.SeedData.Get(ctx, prefix+"/lock.json")
		if errors.Is(err, os.ErrNotExist) {
			return hafresh.View{Absent: true}, nil
		}
		if err != nil {
			return hafresh.View{}, err
		}
		return hafresh.DecodeLock(raw, etag)
	}
}

// A copy is let through on the store's own word that there is no lock, and
// on nothing else: not on a 404 from something that isn't the store. The
// lock is read by the console's production reader, over HTTP.
func TestACopyNeedsTheStoresWordThatThereIsNoLock(t *testing.T) {
	const host = "copy.shop.example.com"
	for name, c := range map[string]struct {
		status   int
		body     string
		admitted bool
	}{
		"no such key":           {404, `<Error><Code>NoSuchKey</Code></Error>`, true},
		"a 404 that isn't S3's": {404, `<html>not found</html>`, false},
		"a 404 with no body":    {404, "", false},
		"not found, but no key": {404, `<Error><Code>NotFound</Code></Error>`, false},
		"access denied":         {403, `<Error><Code>AccessDenied</Code></Error>`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFromFixture(t, 1)
			var mu sync.Mutex
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			t.Cleanup(srv.Close)
			t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
			t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
			t.Setenv("AWS_SESSION_TOKEN", "")
			t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
			t.Setenv("AWS_PROFILE", "")
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
			f.fx.srv.cfg.HibernateRegion = "us-east-1"
			f.fx.srv.hostLock = f.fx.srv.readHostLock

			code, out := f.create(t, `{"host":"`+host+`","from":{"host":"`+fromSource+`"}}`)
			mu.Lock()
			defer mu.Unlock()
			if want := "GET /data-test/instances/" + host + "/lock.json"; !slices.Contains(asked, want) {
				t.Fatalf("asked the store %q, want %q among them", asked, want)
			}
			if c.admitted {
				if code >= 300 {
					t.Fatalf("copy = %d %v, want it started", code, out)
				}
				return
			}
			if code != http.StatusServiceUnavailable {
				t.Fatalf("copy = %d %v, want 503", code, out)
			}
			f.requireNoRecord(t, host)
		})
	}
}

// NewServer is what a console runs with: its lock reader is the strict one.
func TestTheConsoleReadsLocksStrictly(t *testing.T) {
	fx := roleFixture(t)
	if got, want := reflect.ValueOf(fx.srv.hostLock).Pointer(), reflect.ValueOf(fx.srv.readHostLock).Pointer(); got != want {
		t.Fatal("a new console doesn't read locks with readHostLock")
	}
}

// noPageStore is a data store with no page listing.
type noPageStore struct{ release.Store }

// A box never places a seed under a high availability lock, so a copy is
// refused over one. An ordinary lock is taken once it expires, and a create
// that brings no data can run as high availability.
func TestCopyRefusesAnHALock(t *testing.T) {
	const host = "copy.shop.example.com"
	marker, err := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		lock   string
		seeded bool
		held   bool
		broken bool
	}{
		"a release marker":         {lock: string(marker), seeded: true, held: true},
		"a later release's lock":   {lock: `{"generation":3,"owner":"x","expires_at":"2026-01-01T00:00:00Z","carlos_new":1}`, seeded: true, held: true},
		"an ordinary lock":         {lock: `{"generation":3,"owner":"x","expires_at":"2026-01-01T00:00:00Z"}`, seeded: true},
		"no lock":                  {seeded: true},
		"not a lock":               {lock: "x", seeded: true, broken: true},
		"a marker, but not a copy": {lock: string(marker)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFromFixture(t, 0)
			if c.lock != "" {
				if _, err := f.data.Put(context.Background(), "instances/"+host+"/lock.json", []byte(c.lock), ""); err != nil {
					t.Fatal(err)
				}
			}
			held, err := f.fx.srv.hostHoldsFiles(context.Background(), host, c.seeded)
			if held != c.held || (err != nil) != c.broken {
				t.Fatalf("held %v, %v; want held %v, an error %v", held, err, c.held, c.broken)
			}
		})
	}
	f := newFromFixture(t, 1)
	if _, err := f.data.Put(context.Background(), "instances/"+host+"/lock.json", marker, ""); err != nil {
		t.Fatal(err)
	}
	code, out := f.create(t, `{"host":"`+host+`","from":{"host":"`+fromSource+`"}}`)
	if code != http.StatusConflict {
		t.Fatalf("copy over a high availability lock = %d %v, want 409", code, out)
	}
	f.requireNoRecord(t, host)
}

// With the hostname history off nothing at the box checks an import's
// hostname, so the door does.
func TestImportRefusesLeftoverFilesWithoutTheHistory(t *testing.T) {
	const host = "in.shop.example.com"
	f := newImportFixture(t)
	if f.fx.srv.hostsActive() {
		t.Fatal("the fixture's history is on")
	}
	if _, err := f.data.Put(context.Background(), "instances/"+host+"/files/0/app.env", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	if code, out := beginImport(t, f, host, strings.Repeat("a", 64), 4096); code != http.StatusConflict {
		t.Fatalf("import over leftover files = %d %v, want 409", code, out)
	}
	f.requireNoRecord(t, host)
}

// Files refuse a create only. A move or a placement of an instance that is
// already there finds its own files, and must not be stopped by them.
func TestOwnFilesNeverRefuseAMove(t *testing.T) {
	fx := leftoverFixture(t, "code-left-files-move")
	data := release.NewDirStore(fx.root)
	fx.srv.cfg.SeedData = data
	if _, err := data.Put(context.Background(), "instances/shop.example.com/files/0/app.env", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	for files, want := range map[bool]transferVerdict{true: transferHeld, false: transferAdmitted} {
		got := fx.srv.dataTransferVerdict(context.Background(), dataTransfer{logTag: "test", files: files, to: "ie",
			recs: []transferRec{{"shop.example.com", ""}}})
		if got.verdict != want {
			t.Errorf("files %v: verdict %v, want %v", files, got.verdict, want)
		}
	}
}

// Move staging counts too: a host whose only leftover is an abandoned
// moves/<host>/ is refused the same way, because a landing promotes that
// staging into the instance's prefix.
func TestCreateRefusesLeftoverMoveStaging(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-mov-"+d.name)
			fx.leaveStaging(t, d.host)
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, "still holds data from a deleted") {
				t.Fatalf("create = %d %s, want the leftover-data 409", status, out)
			}
			if d.exists(t, fx.consoleFixture) {
				t.Fatal("a refused create wrote a record anyway")
			}
		})
	}
}

// leaveOffline writes a replica where an offline move that never finished
// staged it.
func (fx *leftoverFx) leaveOffline(t *testing.T, host string) {
	t.Helper()
	dbdoortest.Replicate(t, filepath.Join(fx.root, moves.OfflineReplicaPrefix(host, "mv_x")), 1)
}

// An offline move stages under its own id, where the levels under
// moves/<host>/ never look. Its replica refuses a create of that name; the
// archive an abort may keep beside it, and another host's replica, do not.
func TestACreateRefusesAnOfflineMovesLeftovers(t *testing.T) {
	for _, d := range leftoverDoors {
		for _, c := range []struct {
			name  string
			leave func(t *testing.T, fx *leftoverFx)
			want  int
		}{
			{"a staged replica", func(t *testing.T, fx *leftoverFx) { fx.leaveOffline(t, d.host) }, http.StatusConflict},
			{"a kept archive", func(t *testing.T, fx *leftoverFx) {
				writeTestFile(t, filepath.Join(fx.root, moves.OfflineArchivePrefix(d.host, "mv_x"), "files.sealed"))
			}, http.StatusCreated},
			{"another host's staged replica", func(t *testing.T, fx *leftoverFx) { fx.leaveOffline(t, "other.go.tito.io") }, http.StatusCreated},
		} {
			t.Run(d.name+"/"+c.name, func(t *testing.T) {
				fx := leftoverFixture(t, "code-left-offline-"+d.name)
				c.leave(t, fx)
				status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
				if status != c.want || (c.want == http.StatusConflict && !strings.Contains(out, "still holds data from a deleted")) {
					t.Fatalf("create = %d %s, want %d", status, out, c.want)
				}
				if d.exists(t, fx.consoleFixture) != (c.want == http.StatusCreated) {
					t.Fatal("the record does not match the answer")
				}
			})
		}
	}
}

// The listing is paged and bounded, stops at the first replica key, and never
// reads an error or a key outside the prefix as "nothing there".
func TestHoldsOfflineReplicaPages(t *testing.T) {
	const host = "app.example.com"
	prefix := moves.OfflineHostPrefix(host)
	fill := func(n int) []string {
		var keys []string
		for i := range n {
			keys = append(keys, fmt.Sprintf("%smv_a/files-%04d", prefix, i))
		}
		return keys
	}
	replica := prefix + "mv_b/replica/0000/x.ltx"
	// More of the move's own replica than a page holds, and one after it.
	var own []string
	for i := range 3 * offlineStagingPage {
		own = append(own, fmt.Sprintf("%smv_b/replica/0000/%04d.ltx", prefix, i))
	}
	other := prefix + "mv_c/replica/0000/x.ltx"
	broken := func(n int) func(string, []string) ([]string, error) {
		return func(after string, page []string) ([]string, error) {
			if after == fill(n)[n-1] {
				return nil, errors.New("no")
			}
			return page, nil
		}
	}
	for _, c := range []struct {
		name  string
		keys  []string
		short int    // the most keys the first page holds
		own   string // the staged move whose replica does not count
		page  func(after string, page []string) ([]string, error)
		want  bool
		pages int
		fails bool
	}{
		{name: "nothing", pages: 1},
		{name: "an archive only", keys: fill(4), pages: 2},
		{name: "the replica on the second page", keys: append(fill(offlineStagingPage), replica), want: true, pages: 2},
		{name: "a full page and no more", keys: fill(offlineStagingPage), pages: 2},
		{name: "a short page and then the replica", keys: append(fill(9), replica), short: 3, want: true, pages: 2},
		{name: "a short page and then an error", keys: append(fill(9), replica), short: 3, page: broken(3), pages: 2, fails: true},
		{name: "a page that starts over", keys: fill(4), page: func(string, []string) ([]string, error) { return fill(4), nil }, pages: 2, fails: true},
		{name: "a listing that fails", page: func(string, []string) ([]string, error) { return nil, errors.New("no") }, pages: 1, fails: true},
		{name: "a key outside the prefix", keys: []string{"moves/@offline/app.example.co/mv_b/replica/x"}, pages: 1, fails: true},
		{name: "the move's own replica", keys: append(fill(4), replica), own: "mv_b", pages: 2},
		{name: "another move's on a later page", keys: append(append(fill(4), own...), other), own: "mv_b", want: true, pages: 2},
		{name: "another move's before its own", keys: append([]string{prefix + "mv_a/replica/0000/x.ltx"}, own...), own: "mv_b", want: true, pages: 1},
		{name: "an id its own is the start of", keys: append(own, prefix+"mv_bb/replica/0000/x.ltx"), own: "mv_b", want: true, pages: 2},
		{name: "another move's, and then an error", keys: append(own, other), own: "mv_b", page: func(after string, page []string) ([]string, error) {
			if after != "" {
				return nil, errors.New("no")
			}
			return page, nil
		}, pages: 2, fails: true},
		{name: "an id that is not one", own: "../x", fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &pageFake{keys: c.keys, short: c.short, page: c.page}
			held, err := holdsOfflineReplica(context.Background(), f, host, c.own)
			if held != c.want || (err != nil) != c.fails || f.calls != c.pages {
				t.Fatalf("held %v, %v after %d pages; want %v, fails %v, %d pages", held, err, f.calls, c.want, c.fails, c.pages)
			}
		})
	}
	if _, err := holdsOfflineReplica(context.Background(), &pageFake{}, "not a host", ""); err == nil {
		t.Fatal("a name with no prefix was answered")
	}
}

type pageFake struct {
	keys  []string
	short int
	page  func(after string, page []string) ([]string, error)
	calls int
}

func (f *pageFake) ListPage(_ context.Context, _, after string, limit int) ([]string, error) {
	if f.calls++; f.calls > 5 {
		return nil, errors.New("asked without end")
	}
	if after == "" && f.short > 0 {
		limit = f.short
	}
	var out []string
	for _, k := range f.keys {
		if k > after && len(out) < limit {
			out = append(out, k)
		}
	}
	if f.page != nil {
		return f.page(after, out)
	}
	return out, nil
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A clean host is created as before, and the check really looked: both
// prefixes were opened.
func TestCreateAllowsACleanHost(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-clean-"+d.name)
			// Another host's leftovers are not this host's business.
			fx.leaveReplica(t, "other.go.tito.io")
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201", status, out)
			}
			if !d.exists(t, fx.consoleFixture) {
				t.Fatal("the create answered 201 and wrote no record")
			}
			if n := fx.opens.Load(); n != 2 {
				t.Fatalf("replica clients opened = %d, want 2 (the replica prefix and the staging prefix)", n)
			}
		})
	}
}

// A record homed in another region keeps its data in that region's bucket,
// which this console cannot read, so it cannot prove the host free of a
// deleted record's replica. Until the hostname history is active the create
// is refused (H3-M6), leftover or not, without reaching for a replica
// client and without writing a record. (It answered 201 unchecked before.)
// createleftovers_h3m6_test.go has the active history, fleets and retries.
func TestCreateRefusesAnotherRegionUntilTheHistoryIsActive(t *testing.T) {
	for _, d := range leftoverDoors {
		for _, leftover := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/leftover=%v", d.name, leftover), func(t *testing.T) {
				fx := leftoverFixture(t, "code-left-region-"+d.name)
				fx.srv.cfg.Region = "uk"
				if leftover {
					fx.leaveReplica(t, d.host)
				}
				status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
				if status != http.StatusConflict || !strings.Contains(out, "can't be created in ie: this console can't check ie") {
					t.Fatalf("create = %d %s, want the out-of-sight 409", status, out)
				}
				if d.exists(t, fx.consoleFixture) {
					t.Fatal("a refused create wrote a record anyway")
				}
				if n := fx.opens.Load(); n != 0 {
					t.Fatalf("replica clients opened = %d for an out-of-region record, want 0", n)
				}
			})
		}
	}
}

// A console with no data bucket creates as it always did, and never reaches
// for a replica client.
func TestCreateSkipsTheCheckWithNoDataBucket(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-nobucket-"+d.name)
			fx.srv.cfg.HibernateBucket = ""
			fx.leaveReplica(t, d.host)
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201 (unchecked)", status, out)
			}
			if n := fx.opens.Load(); n != 0 {
				t.Fatalf("replica clients opened = %d with no bucket, want 0", n)
			}
		})
	}
}

// failingReplica fails every listing, with a message carrying a bucket name
// the way a real S3 error does.
type failingReplica struct{}

func (failingReplica) LTXFiles(context.Context, int, ltx.TXID, bool) (ltx.FileIterator, error) {
	return nil, errors.New("list secret-bucket: connection reset")
}

func (failingReplica) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

// erroringIterator fails on the first Next, the way the S3 client surfaces
// a paging error.
type erroringIterator struct{}

func (erroringIterator) Close() error        { return nil }
func (erroringIterator) Next() bool          { return false }
func (erroringIterator) Err() error          { return errors.New("page secret-bucket: timeout") }
func (erroringIterator) Item() *ltx.FileInfo { return nil }

type pagingFailReplica struct{ failingReplica }

func (pagingFailReplica) LTXFiles(context.Context, int, ltx.TXID, bool) (ltx.FileIterator, error) {
	return erroringIterator{}, nil
}

// A check that cannot complete refuses with 503: never create on
// uncertainty. The store's own error, which names the bucket, stays in the
// log.
func TestCreateRefusesWhenTheCheckFails(t *testing.T) {
	seams := map[string]func(context.Context, string) (replicaReader, error){
		"client": func(context.Context, string) (replicaReader, error) {
			return nil, errors.New("resolve region for secret-bucket: no credentials")
		},
		"listing": func(context.Context, string) (replicaReader, error) { return failingReplica{}, nil },
		"paging":  func(context.Context, string) (replicaReader, error) { return pagingFailReplica{}, nil },
	}
	for _, d := range leftoverDoors {
		for seam, open := range seams {
			t.Run(d.name+"/"+seam, func(t *testing.T) {
				fx := leftoverFixture(t, "code-left-fail-"+d.name+"-"+seam)
				fx.srv.dbReplica = rootReplica(open)
				status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
				if status != http.StatusServiceUnavailable || !strings.Contains(out, "could not check whether") {
					t.Fatalf("create = %d %s, want the 503 that refuses on uncertainty", status, out)
				}
				if strings.Contains(out, "secret-bucket") || strings.Contains(out, "data-test") {
					t.Fatalf("the refusal leaked a bucket name: %s", out)
				}
				if d.exists(t, fx.consoleFixture) {
					t.Fatal("a create that could not be checked wrote a record anyway")
				}
			})
		}
	}
}

// Every existing validation answers first: a create the door would refuse
// anyway never reaches for the bucket, and keeps its own answer.
func TestCreateValidatesBeforeTheCheck(t *testing.T) {
	// consoleRegion is the region the rail would check, so a check run
	// too early would reach for the bucket rather than skip.
	cases := []struct{ door, url, body, consoleRegion string }{
		{"instance", "instances", `{"host":"acme.elsewhere.io","region":"ie"}`, "ie"},
		{"instance", "instances", `{"host":"acme.go.tito.io","region":"mars"}`, "mars"},
		{"sidecar", "sidecars", `{"name":"../bot","region":"ie"}`, "ie"},
		{"sidecar", "sidecars", `{"name":"bot","region":"mars"}`, "mars"},
	}
	for _, c := range cases {
		t.Run(c.door+" "+c.body, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-order")
			fx.srv.cfg.Region = c.consoleRegion
			fx.srv.dbReplica = rootReplica(func(context.Context, string) (replicaReader, error) {
				fx.opens.Add(1)
				return failingReplica{}, nil
			})
			u := fx.ts.URL + "/api/cli/apps/bab/titogo/" + c.url
			status, _, out := rawReq(t, http.MethodPost, u, fx.token, c.body)
			if status != http.StatusBadRequest {
				t.Fatalf("create = %d %s, want the door's own 400", status, out)
			}
			if n := fx.opens.Load(); n != 0 {
				t.Fatalf("an invalid create reached for the bucket %d time(s)", n)
			}
		})
	}
}

// Paths that create no record are untouched: deleting a record whose host
// holds a replica (the ordinary case) never consults the rail.
func TestDeleteNeverConsultsTheLeftoverCheck(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-del-"+d.name)
			if status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body); status != http.StatusCreated {
				t.Fatalf("create = %d %s", status, out)
			}
			fx.leaveReplica(t, d.host)
			fx.opens.Store(0)
			target := d.url(fx.consoleFixture) + "/" + d.host
			if d.name == "sidecar" {
				target = d.url(fx.consoleFixture) + "/bot"
			}
			if status, _, out := rawReq(t, http.MethodDelete, target, fx.token, ""); status >= 300 {
				t.Fatalf("delete = %d %s, want success", status, out)
			}
			if n := fx.opens.Load(); n != 0 {
				t.Fatalf("a delete reached for the bucket %d time(s)", n)
			}
		})
	}
}

// The residency rules the rail applies are resolveReplica's: in-region
// only, a pooled record's data is on the pool box, and a fleet placement is
// never this console's to read, whatever its own region string says.
func TestLeftoverCheckResidency(t *testing.T) {
	s := &Server{}
	s.cfg.HibernateBucket = "data-test"
	s.cfg.Region = "fleet/acme"
	for _, c := range []struct {
		region, pool, console string
		bucket                string
		want                  bool
	}{
		{"", "", "", "data-test", true},
		{"ie", "", "ie", "data-test", true},
		{"uk", "", "ie", "data-test", false},
		{"", "", "ie", "data-test", false},
		{"fleet/acme", "", "fleet/acme", "data-test", false},
		{"ie", "", "ie", "", false},
		{"ie", "tito", "ie", "data-test", false},
		{"", "tito", "", "data-test", false},
	} {
		s.cfg.Region, s.cfg.HibernateBucket = c.console, c.bucket
		if got := s.leftoverCheckApplies(c.region, c.pool); got != c.want {
			t.Errorf("record %q pool %q on console %q (bucket %q) = %v, want %v", c.region, c.pool, c.console, c.bucket, got, c.want)
		}
	}
}

// ---- review round 1 (Astra, 6cc86d34) -----------------------------------------

// fakeDataBucket is a ListObjectsV2 endpoint with real S3 prefix semantics,
// for the PRODUCTION replica client (lease.ResolveReplica through
// cachedReadReplica), which reads head.json first and finds none. The file replica the other tests use joins paths with
// filepath.Join, which forgives a doubled slash that S3 does not; this is
// where the exact keys the box writes, and the exact prefixes the console
// lists, meet.
type fakeDataBucket struct {
	mu       sync.Mutex
	keys     []string
	prefixes []string
	short    int // the most keys a bounded listing answers with; 0 is what it asks for
}

func (b *fakeDataBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/head.json") {
		// The replica resolver's one read: no host here has head.json.
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>no such key</Message></Error>`)
		return
	}
	if r.Method != http.MethodGet || q.Get("list-type") != "2" {
		http.Error(w, "the leftover check only lists", http.StatusMethodNotAllowed)
		return
	}
	prefix := q.Get("prefix")
	b.mu.Lock()
	b.prefixes = append(b.prefixes, prefix)
	var keys []string
	for _, k := range b.keys {
		if strings.HasPrefix(k, prefix) && k > q.Get("start-after") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	truncated := false
	if q.Get("max-keys") != "" && b.short > 0 && len(keys) > b.short {
		keys, truncated = keys[:b.short], true
	}
	b.mu.Unlock()
	type obj struct {
		Key          string
		Size         int64
		LastModified string
	}
	type result struct {
		XMLName     xml.Name `xml:"ListBucketResult"`
		Name        string
		Prefix      string
		KeyCount    int
		IsTruncated bool
		Contents    []obj
	}
	res := result{Name: "data-test", Prefix: prefix, KeyCount: len(keys), IsTruncated: truncated}
	for _, k := range keys {
		res.Contents = append(res.Contents, obj{Key: k, Size: 100, LastModified: "2026-10-01T00:00:00Z"})
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(res)
}

func (b *fakeDataBucket) listed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.prefixes...)
}

// ltxKey is the key litestream's S3 client writes one LTX file under:
// <path>/<level as %04x>/<filename>.
func ltxKey(prefix string, level int) string {
	return fmt.Sprintf("%s/%04x/%s", strings.TrimSuffix(prefix, "/"), level, ltx.FormatFilename(1, 1))
}

// useFakeDataBucket points s at a fake S3 endpoint holding keys, through the
// production replica client.
func useFakeDataBucket(t *testing.T, s *Server, keys ...string) *fakeDataBucket {
	t.Helper()
	b := &fakeDataBucket{keys: keys}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	s.cfg.HibernateBucket = "data-test"
	s.cfg.HibernateRegion = "us-east-1"
	s.cfg.HibernatePrefix = "instances"
	s.dbReplica = s.cachedReadReplica
	return b
}

// The production client is asked for exactly the prefixes the box writes:
// instances/<host>/<level>/ and moves/<host>/<level>/, levels 0 to 9, with
// one slash between each segment. A doubled slash lists nothing on S3.
func TestLeftoverCheckListsTheExactS3Prefixes(t *testing.T) {
	s := &Server{}
	b := useFakeDataBucket(t, s)
	held, err := s.hostHoldsReplicaData(context.Background(), "app.example.com")
	if err != nil || held {
		t.Fatalf("empty bucket = %v, %v; want false, nil", held, err)
	}
	var want []string
	for _, root := range []string{"instances/app.example.com", "moves/app.example.com"} {
		for level := 0; level <= 9; level++ {
			want = append(want, fmt.Sprintf("%s/%04x/", root, level))
		}
	}
	// Then the one bounded probe for an abandoned generation, on the
	// replica's own bucket.
	want = append(want, "instances/app.example.com/g-")
	// Then what offline moves left, whatever their id.
	want = append(want, "moves/@offline/app.example.com/")
	if got := b.listed(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("listed prefixes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Data at any level counts, the snapshot level included, in either prefix;
// and a host is never answered with another host's data, even one its name
// is a string prefix of.
func TestLeftoverCheckThroughTheS3Client(t *testing.T) {
	const host = "app.example.co"
	for _, c := range []struct {
		name string
		keys []string
		want bool
	}{
		{"replica at L0", []string{ltxKey("instances/"+host, 0)}, true},
		{"snapshot only (L9)", []string{ltxKey("instances/"+host, 9)}, true},
		{"move staging at L0", []string{ltxKey(activator.MovesPrefix(host), 0)}, true},
		{"move staging snapshot only (L9)", []string{ltxKey(activator.MovesPrefix(host), 9)}, true},
		{"an offline move's staged replica", []string{ltxKey(moves.OfflineReplicaPrefix(host, "mv_x"), 0)}, true},
		{"an offline move's archive", []string{moves.OfflineArchivePrefix(host, "mv_x") + "files.sealed"}, false},
		{"only a longer host's data", []string{
			ltxKey("instances/app.example.com", 0), ltxKey("instances/app.example.com", 9),
			ltxKey(activator.MovesPrefix("app.example.com"), 0), ltxKey(moves.OfflineReplicaPrefix("app.example.com", "mv_x"), 0),
		}, false},
		{"a lock file and nothing else", []string{"instances/" + host + "/lock.json"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{}
			useFakeDataBucket(t, s, c.keys...)
			held, err := s.hostHoldsReplicaData(context.Background(), host)
			if err != nil || held != c.want {
				t.Fatalf("hostHoldsReplicaData = %v, %v; want %v, nil", held, err, c.want)
			}
		})
	}
}

// S3 may answer a bounded listing with fewer keys than it asked for and more
// to come. The replica behind such a page is still found.
func TestAShortPageDoesNotHideAStagedReplica(t *testing.T) {
	const host = "app.example.com"
	s := &Server{}
	b := useFakeDataBucket(t, s,
		moves.OfflineArchivePrefix(host, "mv_a")+"env.sealed", moves.OfflineArchivePrefix(host, "mv_a")+"files.sealed",
		ltxKey(moves.OfflineReplicaPrefix(host, "mv_b"), 0))
	b.short = 1
	if held, err := s.hostHoldsReplicaData(context.Background(), host); err != nil || !held {
		t.Fatalf("hostHoldsReplicaData = %v, %v; want true, nil", held, err)
	}
}

// End to end through the production client: move staging the box wrote at
// moves/<host>/0000/ refuses both doors.
func TestCreateRefusesMoveStagingThroughTheS3Client(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-s3-"+d.name)
			useFakeDataBucket(t, fx.srv, ltxKey(activator.MovesPrefix(d.host), 0))
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, "still holds data from a deleted") {
				t.Fatalf("create = %d %s, want the leftover-data 409", status, out)
			}
			if d.exists(t, fx.consoleFixture) {
				t.Fatal("a refused create wrote a record anyway")
			}
		})
	}
}

// writeDeadlineStore records the deadline of the context the record write
// ran under, and can fail reads of that record.
type writeDeadlineStore struct {
	release.Store
	key      string
	failGet  bool
	mu       sync.Mutex
	deadline time.Time
	puts     int
}

func (s *writeDeadlineStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.failGet && key == s.key {
		return nil, "", errors.New("get secret-bucket: connection reset")
	}
	return s.Store.Get(ctx, key)
}

func (s *writeDeadlineStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key {
		s.mu.Lock()
		s.deadline, _ = ctx.Deadline()
		s.puts++
		s.mu.Unlock()
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// recordKey is the bucket key a door's create writes.
func (d createDoor) recordKey() string {
	if d.name == "sidecar" {
		return provision.SidecarRecordKey("bab", "titogo", "bot")
	}
	return provision.RecordKey("bab", "titogo", d.host)
}

// slowReplica delays every listing, and remembers when the last one ended.
type slowReplica struct {
	replicaReader
	delay time.Duration
	last  *atomic.Int64
}

func (r slowReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	time.Sleep(r.delay)
	itr, err := r.replicaReader.LTXFiles(ctx, level, seek, useMetadata)
	r.last.Store(time.Now().UnixNano())
	return itr, err
}

// The record write gets a full budget of its own AFTER the check, rather
// than whatever the request's original deadline has left once validation and
// twenty listings have spent it.
func TestCreateWritesUnderAFreshDeadlineAfterTheCheck(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-deadline-"+d.name)
			last := new(atomic.Int64)
			fx.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
				return slowReplica{lsfile.NewReplicaClient(filepath.Join(fx.root, prefix)), 5 * time.Millisecond, last}, nil
			})
			st := &writeDeadlineStore{Store: fx.srv.cfg.Releases, key: d.recordKey()}
			fx.srv.cfg.Releases = st
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201", status, out)
			}
			checked := time.Unix(0, last.Load())
			if st.deadline.IsZero() {
				t.Fatal("the record write ran with no deadline")
			}
			if floor := checked.Add(instanceStoreTimeout); st.deadline.Before(floor) {
				t.Fatalf("record write deadline %s is %s short of a fresh budget after the check ended",
					st.deadline.Format(time.RFC3339Nano), floor.Sub(st.deadline))
			}
		})
	}
}

// A retried create whose first attempt landed (a lost response) gets the
// ordinary duplicate answer, unchanged, even though the live record's own
// replica now fills the prefix, and even when the bucket cannot be listed.
func TestCreateRetryOfAnExistingRecordIsTheOrdinaryDuplicate(t *testing.T) {
	dup := map[string]string{"instance": "instance acme.go.tito.io already exists", "sidecar": "sidecar bot already exists"}
	for _, d := range leftoverDoors {
		for _, seam := range []string{"replica", "failing listing"} {
			t.Run(d.name+"/"+seam, func(t *testing.T) {
				fx := leftoverFixture(t, "code-left-retry-"+d.name)
				if status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body); status != http.StatusCreated {
					t.Fatalf("first create = %d %s", status, out)
				}
				if seam == "replica" {
					fx.leaveReplica(t, d.host)
				} else {
					fx.srv.dbReplica = rootReplica(func(context.Context, string) (replicaReader, error) { return failingReplica{}, nil })
				}
				before, _, err := fx.rel.Get(context.Background(), d.recordKey())
				if err != nil {
					t.Fatal(err)
				}
				status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
				if status != http.StatusConflict || !strings.Contains(out, dup[d.name]) {
					t.Fatalf("retry = %d %s, want the ordinary 409 %q", status, out, dup[d.name])
				}
				after, _, err := fx.rel.Get(context.Background(), d.recordKey())
				if err != nil || string(after) != string(before) {
					t.Fatalf("the retry changed the stored record (err %v)", err)
				}
			})
		}
	}
}

// A record read that fails is not "absent": the create is refused with the
// door's own failure, and nothing is written.
func TestCreateFailsClosedWhenTheRecordReadFails(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-getfail-"+d.name)
			st := &writeDeadlineStore{Store: fx.srv.cfg.Releases, key: d.recordKey(), failGet: true}
			fx.srv.cfg.Releases = st
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusBadGateway || strings.Contains(out, "secret-bucket") {
				t.Fatalf("create = %d %s, want the door's own 502 with no bucket name", status, out)
			}
			if st.puts != 0 {
				t.Fatalf("a create whose record read failed wrote the record %d time(s)", st.puts)
			}
		})
	}
}

// A pooled record's data lives on the pool's own box, not in this bucket
// (resolveReplica's rule), so the rail does not look, and leftovers here do
// not refuse it.
func TestCreateSkipsTheCheckForPooledRecords(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-pool-"+d.name)
			enableInstances(t, fx.consoleFixture, "titogo", titoManifest())
			enableSidecars(t, fx.consoleFixture, "titogo", titoSidecarManifest())
			fx.leaveReplica(t, d.host)
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusCreated {
				t.Fatalf("pooled create = %d %s, want 201 (unchecked)", status, out)
			}
			if n := fx.opens.Load(); n != 0 {
				t.Fatalf("replica clients opened = %d for a pooled record, want 0", n)
			}
		})
	}
}
