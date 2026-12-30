package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// rootReplica adapts a test's prefix-only replica opener to dbReplica:
// every prefix resolves to its root generation, as a host without
// head.json does, whatever generation or time the caller asks for. The
// client answers the leftover rail's generations probe from its own
// directory (a file replica: any g-* entry beside its levels), or with
// none for a two-method fake.
func rootReplica(open func(context.Context, string) (replicaReader, error)) func(context.Context, string, string, time.Time) (lease.Resolved, error) {
	return func(ctx context.Context, prefix, _ string, _ time.Time) (lease.Resolved, error) {
		rd, err := open(ctx, prefix)
		if err != nil {
			return lease.Resolved{}, err
		}
		if c, ok := rd.(*lsfile.ReplicaClient); ok {
			return lease.Resolved{Generation: replicagen.Root, Client: fileProbe{c}}, nil
		}
		if c, ok := rd.(litestream.ReplicaClient); ok {
			return lease.Resolved{Generation: replicagen.Root, Client: c}, nil
		}
		return lease.Resolved{Generation: replicagen.Root, Client: readerClient{rd}}, nil
	}
}

// fileProbe is a file replica that answers the generations probe from
// its directory.
type fileProbe struct{ *lsfile.ReplicaClient }

// holdsOfflineReplica lists the directory that stands for the bucket, which
// is two above the replica's own (instances/<host>), as the production probe
// lists the bucket.
func (p fileProbe) holdsOfflineReplica(ctx context.Context, host, own string) (bool, error) {
	return holdsOfflineReplica(ctx, release.NewDirStore(filepath.Dir(filepath.Dir(p.Path()))), host, own)
}

func (p fileProbe) holdsGenerations(context.Context) (bool, error) {
	entries, err := os.ReadDir(p.Path())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "g-") {
			return true, nil
		}
	}
	return false, err
}

func (readerClient) holdsGenerations(context.Context) (bool, error) { return false, nil }

func (readerClient) holdsOfflineReplica(context.Context, string, string) (bool, error) {
	return false, nil
}

// readerClient is a test's two-method replica as the litestream client a
// resolution carries. The door only reads.
type readerClient struct{ replicaReader }

func (readerClient) Type() string                    { return "test" }
func (readerClient) Init(context.Context) error      { return nil }
func (readerClient) SetLogger(*slog.Logger)          {}
func (readerClient) DeleteAll(context.Context) error { return lease.ErrReadOnlyReplica }
func (readerClient) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	return lease.ErrReadOnlyReplica
}
func (readerClient) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, lease.ErrReadOnlyReplica
}

// ---- the bound door (spec 2026-11-12 §6.1, §6.2; generations Task 8) ----

var (
	genA = replicagen.Name(1)
	genB = replicagen.Name(2)
	// genT0 and genT1 are when g-1 and g-2 became current.
	genT0 = time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	genT1 = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
)

// wantNeedsNewerCLI is the approved 409 (copy review, ruling B), verbatim.
const wantNeedsNewerCLI = "This version of carlos cannot safely read %s's data. Run carlos update, then run carlos db pull or carlos db query again."

// genBucket is a data bucket behind leasetest's S3, reached the way
// production reaches it (CARLOS_S3_ENDPOINT), with every request logged,
// and the server's dbReplica on the production reader over it.
type genBucket struct {
	m    *leasetest.VersionedBucket
	mu   sync.Mutex
	reqs []string // "METHOD key", or "GET ?max-keys=<n>&prefix=<p>" for a listing
}

func useGenBucket(t *testing.T, s *Server) *genBucket {
	t.Helper()
	b := &genBucket{m: leasetest.NewVersionedBucket()}
	b.m.AddBucket("data-test")
	handler, _ := leasetest.NewS3Server(b.m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/data-test"), "/")
		if key == "" {
			key = "?max-keys=" + r.URL.Query().Get("max-keys") + "&prefix=" + r.URL.Query().Get("prefix")
		}
		b.mu.Lock()
		b.reqs = append(b.reqs, r.Method+" "+key)
		b.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	s.cfg.HibernateBucket = "data-test"
	s.cfg.HibernateRegion = "us-east-1"
	s.cfg.HibernatePrefix = "instances"
	s.dbReplica = s.cachedReadReplica
	return b
}

// replica writes a real litestream replica of batches*10 rows into host's
// generation gen, and returns the file replica it was copied from.
func (b *genBucket) replica(t *testing.T, host, gen string, batches int) *lsfile.ReplicaClient {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, batches)
	if _, err := b.m.PutFileReplica("data-test", replicagen.Prefix("instances/"+host, gen), dir); err != nil {
		t.Fatal(err)
	}
	return lsfile.NewReplicaClient(dir)
}

func (b *genBucket) head(t *testing.T, host, gen string, at time.Time, history ...lease.HeadHistory) {
	t.Helper()
	if history == nil {
		history = []lease.HeadHistory{}
	}
	h := lease.Head{V: lease.HeadVersion, Generation: gen, History: history,
		CreatedBy: lease.HeadCreator{LockGeneration: 1, Box: "box-a", IID: "i-0abc", Lifetime: "l-1", At: at}}
	body, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	b.m.Put("data-test", "instances/"+host+"/head.json", body)
}

// count is how many logged requests match.
func (b *genBucket) count(match func(string) bool) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, r := range b.reqs {
		if match(r) {
			n++
		}
	}
	return n
}

func (b *genBucket) all() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.reqs...)
}

func isHeadRead(r string) bool {
	return strings.HasPrefix(r, "GET ") && strings.HasSuffix(r, "/head.json")
}

// isLTXRead is a GET of an LTX file: a replica read.
func isLTXRead(r string) bool { return strings.HasPrefix(r, "GET ") && strings.HasSuffix(r, ".ltx") }

func newestTXID(t *testing.T, rd replicaReader) uint64 {
	t.Helper()
	p, err := dbdoor.PlanFrom(context.Background(), rd, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return p.TXID
}

func genFile(t *testing.T, c *lsfile.ReplicaClient) (*ltx.FileInfo, []byte) {
	t.Helper()
	f := listFiles(t, c, 0)[0]
	body, err := os.ReadFile(c.LTXFilePath(0, f.MinTXID, f.MaxTXID))
	if err != nil {
		t.Fatal(err)
	}
	return f, body
}

// genDoor is the db door over a genBucket: dbTestHost's record, a member.
func genDoor(t *testing.T) (*dbFx, *genBucket) {
	t.Helper()
	fx := dbFixture(t)
	return fx, useGenBucket(t, fx.srv)
}

func (fx *dbFx) list(t *testing.T, host string, level int, query string) (int, string) {
	t.Helper()
	return getRaw(t, fx.url(dbdoor.ListPath("bab", "titogo", host, level)+query), fx.member)
}

// get is a download as the CLI sends it, with its Range header.
func (fx *dbFx) get(t *testing.T, level int, lo, hi ltx.TXID, query string) (int, string) {
	t.Helper()
	u := fx.url(dbdoor.GetPath("bab", "titogo", dbTestHost, level, uint64(lo), uint64(hi)) + query)
	status, _, out := rawReqHeader(t, http.MethodGet, u, fx.member, "", map[string]string{"Range": dbdoor.RangeHeader(0, 0)})
	return status, out
}

func genBody(t *testing.T, out string) dbdoor.GenerationBody {
	t.Helper()
	var b dbdoor.GenerationBody
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("body %q: %v", out, err)
	}
	return b
}

func q(gen string) string { return "?" + dbdoor.GenParam + "=" + url.QueryEscape(gen) }

// The point of binding: a GET carrying g-1 reads g-1 after head has moved
// to g-2, whose same-named L0 file holds other bytes, and reads no head. Only
// the first read of a generation the console has no client for reads it, once.
func TestDoorGetStaysOnTheBoundGeneration(t *testing.T) {
	fx, b := genDoor(t)
	one := b.replica(t, dbTestHost, genA, 2)
	b.head(t, dbTestHost, genA, genT0)
	status, out := fx.list(t, dbTestHost, 0, "")
	if status != http.StatusConflict || genBody(t, out).Generation != genA {
		t.Fatalf("unbound list = %d %s, want 409 naming %s", status, out, genA)
	}
	status, out = fx.list(t, dbTestHost, 0, q(genA))
	var list dbdoor.ListResponse
	if status != http.StatusOK || json.Unmarshal([]byte(out), &list) != nil || list.Generation != genA || len(list.Files) == 0 {
		t.Fatalf("bound list = %d %s, want 200 naming %s with g-1's files", status, out, genA)
	}
	f, want := genFile(t, one)
	b.m.Put("data-test", fmt.Sprintf("%s0000/%s", replicagen.Prefix("instances/"+dbTestHost, genB), ltx.FormatFilename(f.MinTXID, f.MaxTXID)), []byte("g-2's other bytes"))
	b.head(t, dbTestHost, genB, genT1, lease.HeadHistory{Generation: genA, CreatedAt: genT0, EndedAt: genT1})
	heads := b.count(isHeadRead)
	if status, got := fx.get(t, 0, f.MinTXID, f.MaxTXID, q(genA)); status != http.StatusPartialContent || got != string(want) {
		t.Fatalf("GET bound to g-1 after the switch = %d, %d bytes; want 206 and g-1's %d bytes", status, len(got), len(want))
	}
	if n := b.count(isHeadRead) - heads; n != 0 {
		t.Fatalf("a GET bound to the generation listed read head.json %d times, want none", n)
	}
	for range 2 {
		if status, got := fx.get(t, 0, f.MinTXID, f.MaxTXID, q(genB)); status != http.StatusPartialContent || got != "g-2's other bytes" {
			t.Fatalf("GET bound to g-2 = %d %q, want g-2's bytes", status, got)
		}
	}
	if n := b.count(isHeadRead) - heads; n != 1 {
		t.Fatalf("two GETs bound to a generation not read before read head.json %d times, want once", n)
	}
}

// Ruling B (Astra plan R1 finding 6): an old CLI's exact requests
// (dbdoor/client.go: GET <ListTail>, then GET <GetTail> with Range, no
// generation) across a head switch are refused, never mixed: the listing
// answered from the root, the download after head.json appeared is a 409
// with the approved sentence, and no replica file is read for it.
func TestDoorOldCLIAcrossHeadSwitchIsRefusedNeverMixed(t *testing.T) {
	fx, b := genDoor(t)
	root := b.replica(t, dbTestHost, replicagen.Root, 2)
	for _, level := range []int{9, 0} {
		if status, out := fx.list(t, dbTestHost, level, ""); status != http.StatusOK {
			t.Fatalf("old CLI list %d before the switch = %d %s, want 200", level, status, out)
		}
	}
	f, _ := genFile(t, root)
	b.replica(t, dbTestHost, genA, 3)
	b.head(t, dbTestHost, genA, genT0, lease.HeadHistory{Generation: replicagen.Root, EndedAt: genT0})
	reads := b.count(isLTXRead)
	want := fmt.Sprintf(wantNeedsNewerCLI, dbTestHost)
	if status, out := fx.get(t, 0, f.MinTXID, f.MaxTXID, ""); status != http.StatusConflict || errorText(out) != want {
		t.Fatalf("old CLI GET after the switch = %d %s, want 409 %q", status, out, want)
	}
	if status, out := fx.list(t, dbTestHost, 9, ""); status != http.StatusConflict || errorText(out) != want {
		t.Fatalf("old CLI list after the switch = %d %s, want 409 %q", status, out, want)
	}
	if n := b.count(isLTXRead) - reads; n != 0 {
		t.Fatalf("the refused requests read %d replica files, want none", n)
	}
}

// A root-layout host keeps today's unbound protocol for old and new
// CLIs; its listing names "@root", and a GET bound to it reads the root.
func TestDoorRootLayoutKeepsTheUnboundProtocol(t *testing.T) {
	fx, b := genDoor(t)
	root := b.replica(t, dbTestHost, replicagen.Root, 2)
	status, out := fx.list(t, dbTestHost, 0, "")
	var list dbdoor.ListResponse
	if status != http.StatusOK || json.Unmarshal([]byte(out), &list) != nil || list.Generation != replicagen.Root || len(list.Files) == 0 {
		t.Fatalf("unbound list of a root host = %d %s, want 200 naming @root", status, out)
	}
	f, want := genFile(t, root)
	for _, query := range []string{"", q(replicagen.Root)} {
		if status, got := fx.get(t, 0, f.MinTXID, f.MaxTXID, query); status != http.StatusPartialContent || got != string(want) {
			t.Fatalf("GET%s = %d, %d bytes; want 206 and the root's %d bytes", query, status, len(got), len(want))
		}
	}
}

// The CLI and the console together: a restore through the door binds g-1
// on its first listing and stays on it after head moves to g-2.
func TestDoorCLIRestoreStaysOnTheBoundGeneration(t *testing.T) {
	fx, b := genDoor(t)
	one := b.replica(t, dbTestHost, genA, 3)
	b.replica(t, dbTestHost, genB, 5)
	b.head(t, dbTestHost, genA, genT0)
	c, tails := doorClient(t, fx, func(i int, _ string) {
		if i == 1 { // the first bound listing: head moves on
			b.head(t, dbTestHost, genB, genT1, lease.HeadHistory{Generation: genA, CreatedAt: genT0, EndedAt: genT1})
		}
	})
	got, err := dbdoor.RestoreTo(context.Background(), c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	if want := newestTXID(t, one); got.TXID != want {
		t.Fatalf("restored to txid %d, want g-1's %d", got.TXID, want)
	}
	for _, tail := range tails()[1:] {
		if !strings.Contains(tail, q(genA)[1:]) {
			t.Errorf("request %s is not bound to %s", tail, genA)
		}
	}
}

// doorClient is the CLI's client over fx's door, as the member, with
// after called (serially) once each request has been answered.
func doorClient(t *testing.T, fx *dbFx, after func(i int, tail string)) (*dbdoor.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var tails []string
	c := dbdoor.NewClient(func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fx.url(dbdoor.Base("bab", "titogo", dbTestHost)+tail), nil)
		if err != nil {
			return nil, err
		}
		for k, vs := range h {
			req.Header[k] = vs
		}
		req.Header.Set("Authorization", "Bearer "+fx.member)
		res, err := http.DefaultClient.Do(req)
		mu.Lock()
		defer mu.Unlock()
		tails = append(tails, tail)
		if after != nil {
			after(len(tails)-1, tail)
		}
		return res, err
	})
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tails...)
	}
}

func hasCheck(tail string) bool { return strings.Contains(tail, dbdoor.CheckParam+"=1") }

// Astra Task 8 R1 (request accounting), through the production door and
// reader: a restore of a generation with no snapshot costs two head.json
// reads (the first listing's resolution, and the empty bound snapshot
// level's retirement check); bound levels 1 to 8, empty, cost none; a
// bound GET of a missing file costs one; a bound GET of a present one none.
func TestDoorRequestBudgetThroughTheProductionDoor(t *testing.T) {
	fx, b := genDoor(t)
	one := b.replica(t, dbTestHost, genA, 3)
	b.head(t, dbTestHost, genA, genT0)
	c, tails := doorClient(t, fx, nil)
	got, err := dbdoor.RestoreTo(context.Background(), c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(got.Dir)
	files := len(listFiles(t, one, 0))
	if n := b.count(isHeadRead); n != 2 {
		t.Errorf("a bound restore read head.json %d times, want 2", n)
	}
	if n := b.count(isLTXRead); n != files {
		t.Errorf("%d LTX reads, want one per file (%d)", n, files)
	}
	// One unbound listing (409), ten bound ones, one GET per file; no check.
	if all := tails(); len(all) != 1+10+files {
		t.Errorf("door requests %q, want %d", all, 1+10+files)
	}
	for _, tail := range tails() {
		if hasCheck(tail) {
			t.Errorf("a restore that planned checked its binding: %s", tail)
		}
	}
	heads := b.count(isHeadRead)
	if status, out := fx.get(t, 0, 900, 901, q(genA)); status != http.StatusNotFound {
		t.Fatalf("missing bound GET = %d %s, want 404", status, out)
	}
	if n := b.count(isHeadRead) - heads; n != 1 {
		t.Errorf("a missing bound GET read head.json %d times, want 1", n)
	}
	f, _ := genFile(t, one)
	heads = b.count(isHeadRead)
	if status, _ := fx.get(t, 0, f.MinTXID, f.MaxTXID, q(genA)); status != http.StatusPartialContent {
		t.Fatalf("bound GET = %d", status)
	}
	if n := b.count(isHeadRead) - heads; n != 0 {
		t.Errorf("a bound GET read head.json %d times, want none", n)
	}
}

// Astra Task 8 R1 (P2), through the production door: g-1's first file goes
// with its retirement, which comes after its last level, the empty snapshot
// level, was listed (head names g-2 alone), so no listing or GET is
// answered 410. The client checks its binding (check=1), is told gone,
// and restarts once onto g-2. Head reads: the resolution and the empty
// snapshot check on each attempt, plus the one check: five.
func TestDoorPartialRetirementRestartsThroughTheProductionDoor(t *testing.T) {
	fx, b := genDoor(t)
	b.replica(t, dbTestHost, genA, 3)
	two := b.replica(t, dbTestHost, genB, 5)
	b.head(t, dbTestHost, genA, genT0)
	b.m.BareDelete("data-test", fmt.Sprintf("%s0000/%s", replicagen.Prefix("instances/"+dbTestHost, genA), ltx.FormatFilename(1, 1)))
	c, tails := doorClient(t, fx, func(i int, _ string) {
		if i == 1+litestream.SnapshotLevel { // the refused unbound listing, then every level
			b.head(t, dbTestHost, genB, genT1)
		}
	})
	got, err := dbdoor.RestoreTo(context.Background(), c, t.TempDir())
	if err != nil {
		t.Fatalf("restore across a partial retirement = %v, want one restart onto g-2", err)
	}
	defer os.RemoveAll(got.Dir)
	if want := newestTXID(t, two); got.TXID != want {
		t.Fatalf("restored to txid %d, want g-2's %d", got.TXID, want)
	}
	checks := 0
	for _, tail := range tails() {
		if hasCheck(tail) {
			checks++
		}
	}
	if checks != 1 {
		t.Errorf("%d binding checks in %q, want one", checks, tails())
	}
	if n := b.count(isHeadRead); n != 5 {
		t.Errorf("head.json read %d times, want 5", n)
	}
}

// A retirement check that cannot read head.json is a 502, never "not
// gone": on check=1, an empty bound snapshot level and a missing bound
// GET. A live generation's check=1 is its ordinary listing.
func TestDoorGenerationCheckNeverReadsUncertaintyAsLive(t *testing.T) {
	fx, b := genDoor(t)
	b.replica(t, dbTestHost, genA, 2)
	b.head(t, dbTestHost, genA, genT0)
	if status, out := fx.list(t, dbTestHost, 0, q(genA)+"&check=1"); status != http.StatusOK || !strings.Contains(out, `"generation":"`+genA+`"`) {
		t.Fatalf("live check = %d %s, want the listing", status, out)
	}
	b.m.Put("data-test", "instances/"+dbTestHost+"/head.json", []byte("{"))
	for name, do := range map[string]func() (int, string){
		"check":          func() (int, string) { return fx.list(t, dbTestHost, 0, q(genA)+"&check=1") },
		"empty snapshot": func() (int, string) { return fx.list(t, dbTestHost, dbdoor.MaxLevel, q(genA)) },
		"missing GET":    func() (int, string) { return fx.get(t, 0, 900, 901, q(genA)) },
	} {
		if status, out := do(); status != http.StatusBadGateway {
			t.Errorf("%s with an unreadable head.json = %d %s, want 502", name, status, out)
		}
	}
}

// §6.2: an unbound as-of listing binds the generation current at at: a
// history entry, the current one, or none (410, naming the oldest time).
// A root host answers its root at any time.
func TestDoorListAtPicksHistoryGeneration(t *testing.T) {
	fx, b := genDoor(t)
	b.replica(t, dbTestHost, genA, 2)
	b.head(t, dbTestHost, genB, genT1, lease.HeadHistory{Generation: genA, CreatedAt: genT0, EndedAt: genT1})
	at := func(ts time.Time) string {
		return "?" + dbdoor.AtParam + "=" + url.QueryEscape(ts.Format(time.RFC3339))
	}
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{genT0.Add(24 * time.Hour), genA},
		{genT1.Add(time.Hour), genB},
	} {
		status, out := fx.list(t, dbTestHost, 0, at(c.at))
		if status != http.StatusConflict || genBody(t, out).Generation != c.want {
			t.Fatalf("list at %s = %d %s, want 409 naming %s", c.at, status, out, c.want)
		}
	}
	status, out := fx.list(t, dbTestHost, 0, at(genT0.Add(-time.Hour)))
	if body := genBody(t, out); status != http.StatusGone || body.Oldest == nil || !body.Oldest.Equal(genT0) {
		t.Fatalf("list before every generation = %d %s, want 410 naming %s", status, out, genT0)
	}
	status, out = fx.list(t, dbTestHost, 0, q(genA))
	if status != http.StatusOK || !strings.Contains(out, `"generation":"`+genA+`"`) {
		t.Fatalf("bound history list = %d %s, want 200 on %s", status, out, genA)
	}
	const rootHost = "root.go.tito.io"
	putDBRecord(t, fx.consoleFixture, provision.Record{Host: rootHost})
	b.replica(t, rootHost, replicagen.Root, 1)
	if status, out := fx.list(t, rootHost, 0, at(genT0)); status != http.StatusOK || !strings.Contains(out, `"generation":"@root"`) {
		t.Fatalf("root host at a time = %d %s, want 200 naming @root", status, out)
	}
}

// gen is checked strictly (replicagen.Valid) before anything is read, and
// at must be RFC 3339.
func TestDoorRejectsInvalidGenName(t *testing.T) {
	fx, b := genDoor(t)
	for _, query := range []string{q("../x"), q("g-42"), q(""), q("@root/"), q("g-00000000000000000001/../x"), "?at=yesterday", "?check=1", q(genA) + "&check=2"} {
		if status, out := fx.list(t, dbTestHost, 0, query); status != http.StatusBadRequest {
			t.Errorf("list%s = %d %s, want 400", query, status, out)
		}
		if strings.HasPrefix(query, "?gen") && !strings.Contains(query, "check") {
			if status, out := fx.get(t, 0, 1, 1, query); status != http.StatusBadRequest {
				t.Errorf("GET%s = %d %s, want 400", query, status, out)
			}
		}
	}
	if reqs := b.all(); len(reqs) != 0 {
		t.Fatalf("invalid requests reached the bucket: %q", reqs)
	}
}

// The one restart's trigger: a bound read of a generation neither head
// nor its history names (retired) is 410 generation_gone, on the
// snapshot listing and on a download. A live generation's empty level
// and missing file keep their ordinary answers.
func TestDoorBoundGenerationGoneIs410(t *testing.T) {
	fx, b := genDoor(t)
	two := b.replica(t, dbTestHost, genB, 2)
	b.head(t, dbTestHost, genB, genT1)
	f, _ := genFile(t, two)
	for _, level := range []int{dbdoor.MaxLevel, 0} {
		status, out := fx.list(t, dbTestHost, level, q(genA))
		if status != http.StatusGone || genBody(t, out).GenerationGone != genA {
			t.Errorf("list %d bound to retired g-1 = %d %s, want 410 generation_gone", level, status, out)
		}
	}
	if status, out := fx.get(t, 0, f.MinTXID, f.MaxTXID, q(genA)); status != http.StatusGone || genBody(t, out).GenerationGone != genA {
		t.Errorf("GET bound to retired g-1 = %d %s, want 410 generation_gone", status, out)
	}
	if status, out := fx.list(t, dbTestHost, dbdoor.MaxLevel, q(genB)); status != http.StatusOK || !strings.Contains(out, `"files":[]`) {
		t.Errorf("live g-2's empty snapshot level = %d %s, want 200 and an empty list", status, out)
	}
	if status, out := fx.get(t, 0, 900, 901, q(genB)); status != http.StatusNotFound {
		t.Errorf("live g-2's missing file = %d %s, want 404", status, out)
	}
}

// The cache keys on prefix and generation: an unbound resolution reads
// head.json every time (it is how a read learns the generation) and
// shares the generation's one client; a bound one reads no head.
func TestCachedReadReplicaKeysByGeneration(t *testing.T) {
	s := &Server{}
	b := useGenBucket(t, s)
	const host = "a.example.com"
	prefix := "instances/" + host
	b.replica(t, host, replicagen.Root, 1)
	ctx := context.Background()
	r1, err := s.cachedReadReplica(ctx, prefix, "", time.Time{})
	if err != nil || r1.Generation != replicagen.Root || r1.HeadFound {
		t.Fatalf("unbound root = %+v, %v", r1, err)
	}
	r2, _ := s.cachedReadReplica(ctx, prefix, "", time.Time{})
	rb, _ := s.cachedReadReplica(ctx, prefix, replicagen.Root, time.Time{})
	if r2.Client != r1.Client || rb.Client != r1.Client {
		t.Fatal("one generation built two clients")
	}
	if n := b.count(isHeadRead); n != 2 {
		t.Fatalf("%d head reads, want one per unbound resolution (2)", n)
	}
	b.replica(t, host, genA, 2)
	b.head(t, host, genA, genT0, lease.HeadHistory{Generation: replicagen.Root, EndedAt: genT0})
	r3, err := s.cachedReadReplica(ctx, prefix, "", time.Time{})
	if err != nil || r3.Generation != genA || !r3.HeadFound || r3.Client == r1.Client {
		t.Fatalf("unbound after the switch = %+v, %v; want g-1 on its own client", r3, err)
	}
	r4, _ := s.cachedReadReplica(ctx, prefix, genA, time.Time{})
	again, _ := s.cachedReadReplica(ctx, prefix, replicagen.Root, time.Time{})
	if r4.Client != r3.Client || again.Client != r1.Client {
		t.Fatal("a bound resolution did not reuse its generation's client")
	}
	if n := b.count(isHeadRead); n != 3 {
		t.Fatalf("%d head reads, want 3: bound resolutions read none", n)
	}
	if _, err := s.cachedReadReplica(ctx, prefix, "../x", time.Time{}); err == nil {
		t.Fatal("bound to ../x: want a refusal")
	}
}

// A bound listing on a console that has no client for the generation, one that
// just started or dropped its cache, still knows when the generation became
// current: its copy is dated before that, not by the second it was copied in.
func TestABoundReadKnowsItsGenerationWithoutTheCache(t *testing.T) {
	s := &Server{}
	b := useGenBucket(t, s)
	const host = "a.example.com"
	prefix := "instances/" + host
	b.replica(t, host, genA, 2)
	began := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC) // before the bucket's clock
	body, err := json.Marshal(lease.Head{V: lease.HeadVersion, Generation: genA, StartTXID: 1,
		CreatedBy: lease.HeadCreator{LockGeneration: 1, At: began}, History: []lease.HeadHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	b.m.Put("data-test", prefix+"/head.json", body)
	ctx := context.Background()
	bound, err := s.cachedReadReplica(ctx, prefix, genA, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	copies := 0
	for level := 0; level <= dbdoor.MaxLevel; level++ {
		itr, err := bound.Client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		for itr.Next() {
			if f := itr.Item(); f.MaxTXID == 1 {
				copies++
				if !f.CreatedAt.Before(began) {
					t.Errorf("the copied file at level %d is dated %s, not before the generation, %s", level, f.CreatedAt, began)
				}
			}
		}
		if err := itr.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if copies == 0 {
		t.Fatal("fixture: no copied file")
	}
	// A generation head.json doesn't name still binds, but its client, which
	// knows none of its times, is not kept for when head.json does.
	early, err := s.cachedReadReplica(ctx, prefix, genB, time.Time{})
	if err != nil || early.Generation != genB {
		t.Fatalf("a generation head.json doesn't name: %+v, %v", early, err)
	}
	b.head(t, host, genB, genT1, lease.HeadHistory{Generation: genA, CreatedAt: began, EndedAt: genT1})
	if r, err := s.cachedReadReplica(ctx, prefix, "", time.Time{}); err != nil || r.Generation != genB || r.Client == early.Client {
		t.Fatalf("resolved %+v, %v; want genB on a client of its own", r, err)
	}
}

// Backups read the generation head.json names, not the root.
func TestBackupsResolveHead(t *testing.T) {
	s := &Server{}
	b := useGenBucket(t, s)
	const host = "shop.example.com"
	root := b.replica(t, host, replicagen.Root, 2)
	two := b.replica(t, host, genB, 4)
	b.head(t, host, genB, genT1, lease.HeadHistory{Generation: replicagen.Root, EndedAt: genT1})
	v, _ := s.readBackups(context.Background(), provision.Record{Host: host})
	want := newestTXID(t, two)
	if want == newestTXID(t, root) {
		t.Fatal("fixture: the root and g-2 end at the same txid")
	}
	if v.CopiedTo == nil || v.CopiedTo.Transaction != want {
		t.Fatalf("backups = %+v, want g-2's position %d", v, want)
	}
}

// A --from copy restores the generation head.json names.
func TestSeedFromResolvesHead(t *testing.T) {
	f := newFromFixture(t, 2)
	b := useGenBucket(t, f.fx.srv)
	f.fx.srv.cfg.Region = ""
	root := b.replica(t, fromSource, replicagen.Root, 2)
	two := b.replica(t, fromSource, genB, 4)
	b.head(t, fromSource, genB, genT1, lease.HeadHistory{Generation: replicagen.Root, EndedAt: genT1})
	want := newestTXID(t, two)
	if want == newestTXID(t, root) {
		t.Fatal("fixture: the root and g-2 end at the same txid")
	}
	rec := f.copy(t, fromBody)
	requireReady(t, rec)
	if rec.Seed.TXID != strconv.FormatUint(want, 10) {
		t.Fatalf("copied at txid %s, want g-2's %d", rec.Seed.TXID, want)
	}
}

// The leftover rail sees a generations host: head.json alone, or an
// abandoned g-*/ prefix no head names, is replica data.
func TestCreateLeftoversSeesGenerations(t *testing.T) {
	s := &Server{} // no SeedData: the probe uses the replica's own bucket
	b := useGenBucket(t, s)
	b.head(t, "head.example.com", genA, genT0)
	b.m.Put("data-test", replicagen.Prefix("instances/abandoned.example.com", genB)+"0000/"+ltx.FormatFilename(1, 1), []byte("ltx"))
	b.m.Put("data-test", "instances/files.example.com/files/0/manifest.json", []byte("{}"))
	for host, want := range map[string]bool{
		"empty.example.com":     false,
		"head.example.com":      true,
		"abandoned.example.com": true,
		"files.example.com":     false,
	} {
		held, err := s.hostHoldsReplicaData(context.Background(), host)
		if err != nil || held != want {
			t.Errorf("%s holds replica data = %v, %v; want %v", host, held, err, want)
		}
	}
	// The probe is one LIST of <loc>/g-, capped at one key.
	if n := b.count(func(r string) bool { return strings.HasSuffix(r, "/g-") }); n != 3 {
		t.Errorf("%d generations probes, want one for each host the levels did not settle (3)", n)
	}
	for _, r := range b.all() {
		if strings.HasSuffix(r, "/g-") && !strings.Contains(r, "max-keys=1") {
			t.Errorf("generations probe %q is not capped at one key", r)
		}
	}
	// A probe that cannot run fails closed.
	b.m.FailOn = func(op, key string) error {
		if op == "list" && strings.HasSuffix(key, "/g-") {
			return errors.New("bucket unavailable")
		}
		return nil
	}
	if held, err := s.hostHoldsReplicaData(context.Background(), "empty.example.com"); err == nil {
		t.Fatalf("failed probe = %v, nil; want an error (the rail refuses)", held)
	}
}

// Astra Task 8 R1 (P1): with the data bucket configured and no SeedData
// store at all, a create of a host holding only an abandoned generation
// is refused before anything is written.
func TestCreateDoorRefusesAnAbandonedGenerationWithoutSeedData(t *testing.T) {
	for _, d := range leftoverDoors {
		t.Run(d.name, func(t *testing.T) {
			fx := leftoverFixture(t, "code-left-gen-"+d.name)
			b := useGenBucket(t, fx.srv)
			fx.srv.cfg.SeedData = nil
			prefix := strings.TrimSuffix(activator.HibernatePrefix("instances", d.host), "/")
			b.m.Put("data-test", replicagen.Prefix(prefix, genB)+"0000/"+ltx.FormatFilename(1, 1), []byte("ltx"))
			status, _, out := rawReq(t, http.MethodPost, d.url(fx.consoleFixture), fx.token, d.body)
			if status != http.StatusConflict || !strings.Contains(out, "still holds data from a deleted") {
				t.Fatalf("create over an abandoned generation = %d %s, want the 409", status, out)
			}
			if d.exists(t, fx.consoleFixture) {
				t.Fatal("the refused create wrote a record")
			}
			if n := b.count(func(r string) bool { return !strings.HasPrefix(r, "GET ") }); n != 0 {
				t.Fatalf("the refused create wrote to the data bucket: %q", b.all())
			}
		})
	}
}
