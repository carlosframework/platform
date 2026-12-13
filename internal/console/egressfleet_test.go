package console

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// putEdgesAddrs writes control/edges/<box>.json as a box publishes it, with
// addrs as given; nil leaves the field out (an older box).
func putEdgesAddrs(t *testing.T, s release.Store, box string, addrs []string) {
	t.Helper()
	f := map[string]any{"v": 1, "box": box, "eip": "192.0.2.1", "hosts": map[string]any{}}
	if addrs != nil {
		f["addrs"] = addrs
	}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, s, edgesfile.Key(box), body)
}

// edgesCountingStore counts the requests the grant check makes under
// control/edges/ and status/, forwards ETagLister as the production stores
// answer it, and (failing set) refuses every one of them.
type edgesCountingStore struct {
	release.Store
	mu        sync.Mutex
	failing   bool
	lists     map[string]int // by prefix
	listETags map[string]int
	gets      map[string]int // by key
}

func newEdgesCountingStore(s release.Store) *edgesCountingStore {
	return &edgesCountingStore{Store: s, lists: map[string]int{}, listETags: map[string]int{}, gets: map[string]int{}}
}

func watchedKey(key string) bool {
	return strings.HasPrefix(key, edgesfile.Prefix) || strings.HasPrefix(key, "status/") || strings.HasPrefix(key, "fleets/")
}

func (c *edgesCountingStore) fail(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failing = on
}

func (c *edgesCountingStore) count(m map[string]int, key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !watchedKey(key) {
		return false
	}
	m[key]++
	return c.failing
}

func (c *edgesCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	if c.count(c.lists, prefix) {
		return nil, errors.New("list refused")
	}
	return c.Store.List(ctx, prefix)
}

func (c *edgesCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if c.count(c.listETags, prefix) {
		return nil, errors.New("list refused")
	}
	l, ok := c.Store.(release.ETagLister)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	return l.ListETags(ctx, prefix)
}

func (c *edgesCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if c.count(c.gets, key) {
		return nil, "", errors.New("get refused")
	}
	return c.Store.Get(ctx, key)
}

// requests is every counted request, then the counts are zeroed.
func (c *edgesCountingStore) requests() (lists, listETags, gets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lists, listETags, gets = countSum(c.lists), countSum(c.listETags), countSum(c.gets)
	c.lists, c.listETags, c.gets = map[string]int{}, map[string]int{}, map[string]int{}
	return lists, listETags, gets
}

func countSum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// edgesGets is the Gets of edges files alone, then all counts are kept.
func (c *edgesCountingStore) edgesGets() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.gets {
		if strings.HasPrefix(k, edgesfile.Prefix) {
			n += v
		}
	}
	return n
}

// grantServer is a bare console over a fresh bucket (no registry, so no
// fleets): enough for egressGrantCheck, which reads only the store.
func grantServer(t *testing.T) (*Server, *edgesCountingStore) {
	t.Helper()
	cs := newEdgesCountingStore(release.NewDirStore(t.TempDir()))
	return &Server{cfg: Config{Releases: cs}, policyLog: func(string, ...any) {}}, cs
}

// addrs is single addresses as the full-length prefixes grantAdded gives.
func addrs(t *testing.T, ss ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		a := netip.MustParseAddr(s)
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out
}

// An added address any edges file lists is refused, naming the box,
// whatever the file's age: a retired box's retained file, whose status
// snapshot has long gone stale, still excludes its addresses.
func TestEgressGrantRefusesAFleetAddress(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	now := time.Now()
	putEdgesAddrs(t, cs, "annie", []string{"10.0.1.5", "fd00:5::/64"})
	setBoxSnapshot(t, cs, "annie", now)
	putEdgesAddrs(t, cs, "olive", []string{"10.0.5.20"})
	setBoxSnapshot(t, cs, "olive", now.Add(-24*time.Hour))
	if !status.BoxStale(status.Box{GeneratedAt: now.Add(-24 * time.Hour)}, now, status.SnapshotPeriod) {
		t.Fatal("olive's snapshot is not stale; the fixture tests nothing")
	}

	for _, c := range []struct {
		add  []string
		want string
	}{
		{[]string{"10.0.5.20"}, "10.0.5.20 is an address of box olive. an egress allow cannot open a box of this fleet"},
		{[]string{"10.0.9.9", "10.0.1.5"}, "10.0.1.5 is an address of box annie. an egress allow cannot open a box of this fleet"},
		{[]string{"fd00:5::20"}, "fd00:5::20 is an address of box annie. an egress allow cannot open a box of this fleet"},
	} {
		nc, ref := s.egressGrantCheck(context.Background(), addrs(t, c.add...))
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != c.want {
			t.Errorf("grant %v = %v %+v, want 409 %q", c.add, nc, ref, c.want)
		}
	}
	nc, ref := s.egressGrantCheck(context.Background(), addrs(t, "10.0.5.21"))
	if ref != nil || nc == nil || len(nc) != 0 {
		t.Fatalf("an address no box lists = %#v %+v, want [] and no refusal", nc, ref)
	}
}

// Any listed file that cannot be read refuses the grant (503, naming the
// file's box), and so does a failed listing: the check does not pass what
// it could not see.
func TestEgressGrantRefusesWhileAFileIsUnreadable(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	putEdgesAddrs(t, cs, "annie", []string{"10.0.1.5"})
	putFixtureObject(t, cs, edgesfile.Key("betty"), []byte(`{"v":1,"box":"betty",`))
	nc, ref := s.egressGrantCheck(context.Background(), addrs(t, "10.0.5.20"))
	if want := "box betty's address list could not be read. try again in a minute"; ref == nil ||
		ref.Status != http.StatusServiceUnavailable || ref.Msg != want {
		t.Fatalf("an unreadable file = %v %+v, want 503 %q", nc, ref, want)
	}

	cs.fail(true)
	nc, ref = s.egressGrantCheck(context.Background(), addrs(t, "10.0.5.20"))
	if want := "the fleet's address lists could not be read. try again in a minute"; ref == nil ||
		ref.Status != http.StatusServiceUnavailable || ref.Msg != want {
		t.Fatalf("a failed listing = %v %+v, want 503 %q", nc, ref, want)
	}
}

// A box whose file has no addrs (an older box, or null) has addresses the
// check cannot see: the grant is refused until it is upgraded.
func TestEgressGrantRefusesAnOlderBox(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	putEdgesAddrs(t, cs, "annie", []string{"10.0.1.5"})
	putEdgesAddrs(t, cs, "betty", nil)
	nc, ref := s.egressGrantCheck(context.Background(), addrs(t, "10.0.5.20"))
	if want := "box betty does not publish its addresses yet. upgrade it before granting an egress allow"; ref == nil ||
		ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("an older box = %v %+v, want 409 %q", nc, ref, want)
	}
}

// Boxes that publish no edges file at all (bucketless fleet boxes) cannot
// be checked: the grant goes through and names them. A stale box is not
// named, nor is a box with a file (with or without addresses of its own).
func TestEgressGrantNamesBoxesNotChecked(t *testing.T) {
	t.Parallel()
	fx := newConsoleFixture(t)
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxSnapshot(t, fx.rel, "annie", now)
	putEdgesAddrs(t, fx.rel, "dora", []string{})
	setBoxSnapshot(t, fx.rel, "dora", now)
	setBoxSnapshot(t, fx.rel, "bert", now)                    // no edges file: not checked
	setBoxSnapshot(t, fx.rel, "cleo", now.Add(-24*time.Hour)) // stale, no file: not named
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "fx", Account: fx.sqid, Bucket: "fx-data"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	setBoxSnapshot(t, release.NewPrefixStore(fx.rel, "fleets/fx/"), "bx-1", now) // a fleet box: no edges file

	nc, ref := fx.srv.egressGrantCheck(context.Background(), addrs(t, "10.0.5.20"))
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if want := []string{"bert", "bx-1"}; !slices.Equal(nc, want) {
		t.Fatalf("not checked = %v, want %v", nc, want)
	}
}

// Only the addresses a grant adds are checked (Review Focus 4). An allowed
// address a box has since taken does not block an unrelated addition, and
// a revoke or a no-op re-send reads nothing at all, so a store outage never
// holds one up (ruling C5). A second grant over an unchanged edges prefix
// costs one listing and no Gets of edges files (the request budget).
func TestEgressGrantChecksOnlyAddedAddresses(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	putEdgesAddrs(t, cs, "annie", []string{"10.0.5.20"})
	putEdgesAddrs(t, cs, "betty", []string{"10.0.1.6"})
	cs.requests() // the fixture's own writes
	ctx := context.Background()

	nc, st, msg := s.checkEgressGrant(ctx, nil, "shop", "", allowOf("10.0.5.20"), allowOf("10.0.5.20", "10.0.5.21"))
	if st != 0 || nc == nil || len(nc) != 0 {
		t.Fatalf("adding 10.0.5.21 beside a held 10.0.5.20 = %v %d %q, want [] 0", nc, st, msg)
	}
	if got := cs.edgesGets(); got != 2 {
		t.Fatalf("the first grant read %d edges files, want 2", got)
	}
	cs.requests()
	if _, st, msg := s.checkEgressGrant(ctx, nil, "shop", "", allowOf(), allowOf("10.0.5.22")); st != 0 {
		t.Fatalf("a second grant = %d %q", st, msg)
	}
	if got := cs.edgesGets(); got != 0 {
		t.Fatalf("a second grant over unchanged edges files read %d of them again", got)
	}
	if cs.listETags[edgesfile.Prefix] != 1 || cs.lists[edgesfile.Prefix] != 0 {
		t.Fatalf("a second grant listed edges %d times with ETags and %d without, want 1 and 0",
			cs.listETags[edgesfile.Prefix], cs.lists[edgesfile.Prefix])
	}
	if _, st, _ := s.checkEgressGrant(ctx, nil, "shop", "", allowOf("10.0.5.20"), allowOf("10.0.5.20", "10.0.1.6")); st != http.StatusConflict {
		t.Fatalf("adding betty's address = %d, want 409", st)
	}

	cs.fail(true)
	cs.requests()
	for _, c := range []struct{ old, next []string }{
		{[]string{"10.0.5.20", "10.0.5.21"}, []string{"10.0.5.21"}}, // a revoke
		{[]string{"10.0.5.20"}, []string{}},                         // revoke everything
		{[]string{"10.0.5.20"}, []string{"10.0.5.20"}},              // the same list again
		{nil, []string{}},
	} {
		nc, st, msg := s.checkEgressGrant(ctx, nil, "shop", "", allowOf(c.old...), allowOf(c.next...))
		if st != 0 || nc == nil || len(nc) != 0 {
			t.Errorf("%v -> %v with the store down = %v %d %q, want [] 0", c.old, c.next, nc, st, msg)
		}
	}
	if l, le, g := cs.requests(); l+le+g != 0 {
		t.Fatalf("a revoke made %d lists, %d ETag lists and %d gets, want none", l, le, g)
	}
}

// The door's reply names the boxes it could not check, in the JSON a CLI
// reads.
func TestPolicyDoorReplyCarriesNotChecked(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-not-checked")
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxSnapshot(t, fx.rel, "annie", now)
	setBoxSnapshot(t, fx.rel, "bert", now)
	st, _, out := policyReq(t, fx.consoleFixture, http.MethodPut, "shop", fx.owner, `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if st != http.StatusOK || !strings.Contains(out, `"not_checked":["bert"]`) {
		t.Fatalf("PUT = %d %s, want 200 with not_checked [bert]", st, out)
	}
}

// Through the door, with control/edges/ and the status snapshots down: a
// revoke goes through and reads neither (ruling C5). A size change reads
// them for the size check (plan 3 Task 9): standard still goes through,
// large is refused with 503. Only an egress addition is refused.
func TestPolicyDoorRevokeGoesThroughAnEdgesOutage(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-revoke-outage")
	first := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20","10.0.5.21"]}`, policyCreate)
	cs := newEdgesCountingStore(fx.srv.cfg.Releases)
	fx.srv.cfg.Releases = cs
	cs.fail(true)

	revoked := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.21"]}`, policyIfMatch(first.ETag))
	if !slices.Equal(revoked.Policy.EgressAllow, []string{"10.0.5.21"}) || revoked.NotChecked == nil || len(revoked.NotChecked) != 0 {
		t.Fatalf("revoke reply %+v", revoked)
	}
	if l, le, g := cs.requests(); l+le+g != 0 {
		t.Fatalf("a revoke made %d lists, %d ETag lists and %d gets of edges or status, want none", l, le, g)
	}
	if st, _, out := fx.put(t, "shop", `{"default_size":"large"}`, policyIfMatch(revoked.ETag)); st != http.StatusServiceUnavailable {
		t.Fatalf("large with edges and status down = %d %s, want 503", st, out)
	}
	sized := fx.mustPut(t, "shop", `{"default_size":"standard"}`, policyIfMatch(revoked.ETag))
	if st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.21","10.0.5.22"]}`, policyIfMatch(sized.ETag)); st != http.StatusServiceUnavailable {
		t.Fatalf("an addition with edges down = %d %s, want 503", st, out)
	}
}

// A refused check writes nothing: no audit event, no policy object, no row,
// no serial bump.
func TestPolicyDoorWritesNothingWhenTheCheckRefuses(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-check-refuses")
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.5.20"})
	before := fx.serial(t)
	st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"],"default_size":"large"}`, policyCreate)
	if want := "10.0.5.20 is an address of box annie. an egress allow cannot open a box of this fleet"; st != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("PUT = %d %s, want 409 %q", st, out, want)
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("a refused grant recorded events: %+v", evs)
	}
	if row := fx.row(t, "shop"); row.Revision != 0 {
		t.Fatalf("a refused grant recorded a row: %+v", row)
	}
	if got := fx.serial(t); got != before {
		t.Fatalf("serial %d, want %d", got, before)
	}
}

// ---- the fleet-address report (Task 10) ----------------------------------

// reportCountingStore is the fixture's bucket as a DirStore with the change
// index on, counting every request by operation and key. Embedding the
// concrete store forwards ETagLister and ConditionalGetter as the S3 store
// answers them.
type reportCountingStore struct {
	*release.DirStore
	mu        sync.Mutex
	calls     map[string]int // "<op> <key or prefix>"
	failIndex bool           // every read of the change index fails
	failGet   string         // a Get of this key fails
}

func (c *reportCountingStore) indexDown(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failIndex = on
}

func (c *reportCountingStore) note(op, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[op+" "+key]++
}

func (c *reportCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.note("List", prefix)
	return c.DirStore.List(ctx, prefix)
}

func (c *reportCountingStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	c.note("List", prefix)
	return c.DirStore.ListPage(ctx, prefix, after, limit)
}

func (c *reportCountingStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	c.note("List", prefix)
	return c.DirStore.ListMod(ctx, prefix)
}

func (c *reportCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.note("List", prefix)
	return c.DirStore.ListDirs(ctx, prefix)
}

func (c *reportCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.note("ListETags", prefix)
	return c.DirStore.ListETags(ctx, prefix)
}

func (c *reportCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.note("Get", key)
	c.mu.Lock()
	fail := key == c.failGet
	c.mu.Unlock()
	if fail {
		return nil, "", errors.New("get refused")
	}
	return c.DirStore.Get(ctx, key)
}

func (c *reportCountingStore) failGetOf(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failGet = key
}

func (c *reportCountingStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	c.note("Get", key)
	c.mu.Lock()
	down := c.failIndex && key == release.ChangeIndexKey
	c.mu.Unlock()
	if down {
		return nil, "", false, errors.New("index unreachable")
	}
	return c.DirStore.GetIfChanged(ctx, key, etag)
}

// taken is the requests counted since the last call, then zeroed:
// total, and op -> count under each of prefixes.
func (c *reportCountingStore) taken(prefixes ...string) (total int, under map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	under = map[string]int{}
	for k, n := range c.calls {
		total += n
		op, key, _ := strings.Cut(k, " ")
		for _, p := range prefixes {
			if strings.HasPrefix(key, p) {
				under[op+" "+p] += n
			}
		}
	}
	c.calls = map[string]int{}
	return total, under
}

// reportFx is the policy fixture over a reportCountingStore, with the
// report's clock and page sink in the test's hands.
type reportFx struct {
	*policyFx
	cs *reportCountingStore

	mu    sync.Mutex
	now   time.Time
	pages []string // subject + "\n" + body, of each send that succeeded
	fail  int      // the next fail sends fail
}

func newReportFx(t *testing.T, code string) *reportFx {
	t.Helper()
	pfx := newPolicyFx(t, code)
	d, ok := pfx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T", pfx.rel)
	}
	ds := release.NewDirStore(d.root)
	ds.EnableChangeIndex()
	fx := &reportFx{policyFx: pfx, cs: &reportCountingStore{DirStore: ds}, now: time.Now()}
	fx.rel, fx.srv.cfg.Releases = fx.cs, fx.cs
	fx.srv.egressReport.now = fx.clock
	fx.srv.egressReport.page = func(ctx context.Context, level, subject, body string) error {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		if level != alerting.LevelWarning {
			t.Errorf("page level %q, want %q", level, alerting.LevelWarning)
		}
		if fx.fail > 0 {
			fx.fail--
			return errors.New("sink down")
		}
		fx.pages = append(fx.pages, subject+"\n"+body)
		return nil
	}
	return fx
}

func (fx *reportFx) clock() time.Time {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.now
}

// tick is one egressReportTick of StartEgressReport's loop on the fake
// clock: the due check, then the pass when due. It reports whether a pass
// ran.
func (fx *reportFx) tick(t *testing.T) bool {
	t.Helper()
	fx.mu.Lock()
	fx.now = fx.now.Add(egressReportTick)
	now := fx.now
	fx.mu.Unlock()
	if due, _ := fx.srv.egressReportDue(now); !due {
		return false
	}
	if err := fx.srv.egressReportPass(context.Background()); err != nil {
		t.Fatalf("pass: %v", err)
	}
	return true
}

// With no allow, a due tick is Idle and says so; with one live allow it
// is due and the pass runs (O1.4).
func TestEgressReportIdleIsRecorded(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-idle")
	fx.srv.jobs = newJobRegistry(nil)
	now := fx.clock().Add(egressReportTick)
	if due, idle := fx.srv.egressReportDue(now); due || !idle {
		t.Fatalf("no allows: due %v idle %v, want false true", due, idle)
	}
	if fx.srv.egressReportStep(context.Background(), now) {
		t.Fatal("a pass ran with no allow")
	}
	st, ok := jobStatusOf(fx.srv, "StartEgressReport")
	if !ok || st.Skip != JobSkipIdle || st.SkipNote != jobNoteEgressIdle || st.LastChecked.IsZero() {
		t.Fatalf("job = %+v (present %v), want Idle with its note", st, ok)
	}
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if due, idle := fx.srv.egressReportDue(now); !due || idle {
		t.Fatalf("one allow: due %v idle %v, want true false", due, idle)
	}
	if !fx.srv.egressReportStep(context.Background(), now) {
		t.Fatal("the pass did not run with a live allow")
	}
	if st, _ := jobStatusOf(fx.srv, "StartEgressReport"); st.Skip != JobSkipNone || st.LastRan.IsZero() {
		t.Fatalf("after the run: %+v, want Skip cleared and LastRan set", st)
	}
}

// ticks runs n ticks and counts the passes.
func (fx *reportFx) ticks(t *testing.T, n int) int {
	t.Helper()
	passes := 0
	for range n {
		if fx.tick(t) {
			passes++
		}
	}
	return passes
}

func (fx *reportFx) sent() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return slices.Clone(fx.pages)
}

// policyObject is the bytes and ETag of app's policy object in the bucket.
func (fx *reportFx) policyObject(t *testing.T, app string) (string, string) {
	t.Helper()
	body, etag, err := fx.cs.DirStore.Get(context.Background(), apppolicy.Key(fx.sqid, app))
	if err != nil {
		t.Fatal(err)
	}
	return string(body), etag
}

const (
	reportDay        = int(24 * time.Hour / egressReportTick)   // 2880 ticks
	reportBackstopTo = int(33 * time.Minute / egressReportTick) // the backstop's latest
)

// An allowed address that a box later publishes is reported: one alert per
// app and address however many passes find it (until egressAlertEvery has
// passed), egressConflicts names its box, and the allow stays as it was:
// the policy object and the console's row are untouched (ruling 8).
func TestEgressReportAlertsOnceAndKeepsTheAllow(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-once")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20","10.0.5.21"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	if got := fx.srv.egressConflicts(); got != nil {
		t.Fatalf("conflicts before any pass = %v, want nil", got)
	}
	if !fx.tick(t) {
		t.Fatal("the first tick with a live allow ran no pass")
	}
	if got := fx.srv.egressConflicts(); got == nil || len(got) != 0 || len(fx.sent()) != 0 {
		t.Fatalf("a pass with no box holding an allowed address = %v, pages %q", got, fx.sent())
	}

	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.9.9", "10.0.5.20/32"})
	body, etag := fx.policyObject(t, "shop")
	before := fx.row(t, "shop")
	if n := fx.ticks(t, reportBackstopTo); n != 1 {
		t.Fatalf("the backstop ran %d passes in 33 minutes, want 1", n)
	}
	want := "Egress allow 10.0.5.20 is now a fleet box's address.\n" +
		"App shop in account id " + fx.sqid + " may reach 10.0.5.20, and box betty now holds that address. " +
		"The allow is still in force. Set the whole list again without that address by running carlos apps set shop --egress-allow, or move the address off the box."
	if got := fx.sent(); len(got) != 1 || got[0] != want {
		t.Fatalf("pages = %q, want one: %q", got, want)
	}
	if got := fx.srv.egressConflicts(); !maps.Equal(got, map[string]string{"10.0.5.20": "betty"}) {
		t.Fatalf("conflicts = %v, want 10.0.5.20 on betty", got)
	}

	if n := fx.ticks(t, reportBackstopTo); n != 1 {
		t.Fatalf("the second backstop ran %d passes, want 1", n)
	}
	if got := fx.sent(); len(got) != 1 {
		t.Fatalf("a second pass paged again: %q", got)
	}
	if got := fx.srv.egressConflicts(); !maps.Equal(got, map[string]string{"10.0.5.20": "betty"}) {
		t.Fatalf("conflicts after the second pass = %v", got)
	}
	if b, e := fx.policyObject(t, "shop"); b != body || e != etag {
		t.Fatal("the report changed the policy object")
	}
	if after := fx.row(t, "shop"); after.Revision != before.Revision || after.SyncedETag != before.SyncedETag {
		t.Fatalf("the report changed the row: %+v -> %+v", before, after)
	}
	if g := fx.get(t, "shop"); !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20", "10.0.5.21"}) {
		t.Fatalf("the allow is now %v", g.Policy.EgressAllow)
	}

	// A day on, the same finding pages once more.
	fx.ticks(t, reportDay)
	if got := fx.sent(); len(got) != 2 || got[1] != want {
		t.Fatalf("a day later, pages = %q, want the alert once more", got)
	}

	// The box gives the address up: the next pass clears the finding.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.9.9"})
	fx.ticks(t, reportBackstopTo)
	if got := fx.srv.egressConflicts(); got == nil || len(got) != 0 {
		t.Fatalf("conflicts after betty gave the address up = %v, want empty", got)
	}
}

// A send that fails gives its slot back: the next pass sends it again, and
// once one has gone through the next pass is quiet.
func TestEgressReportRetriesAFailedSend(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-retry")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	fx.mu.Lock()
	fx.fail = 1
	fx.mu.Unlock()
	if !fx.tick(t) {
		t.Fatal("no first pass")
	}
	if got := fx.sent(); len(got) != 0 {
		t.Fatalf("pages after a failed send = %q", got)
	}
	if got := fx.srv.egressConflicts(); got["10.0.5.20"] != "betty" {
		t.Fatalf("a failed send hid the finding: %v", got)
	}
	fx.ticks(t, reportBackstopTo)
	if got := fx.sent(); len(got) != 1 {
		t.Fatalf("pages after the next pass = %q, want the alert sent", got)
	}
	fx.ticks(t, reportBackstopTo)
	if got := fx.sent(); len(got) != 1 {
		t.Fatalf("pages after a third pass = %q, want no repeat", got)
	}
}

// With the record view armed, a write under control/edges/ runs a pass on
// the first tick after the view's own refresh (the run sweep's) observes
// it; the report never polls the index itself, and with the generation
// unchanged a tick runs nothing.
func TestEgressReportRunsOnEdgesGeneration(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-gen")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	v := armRecordView(t, fx.srv, fx.cs)
	if !fx.tick(t) {
		t.Fatal("no first pass")
	}
	if fx.tick(t) {
		t.Fatal("a tick with the edges generation unchanged ran a pass")
	}

	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	fx.cs.taken()
	if fx.tick(t) {
		t.Fatal("a pass ran before anything polled the index")
	}
	if total, under := fx.cs.taken(release.ChangeIndexKey); total != 0 || under["Get "+release.ChangeIndexKey] != 0 {
		t.Fatalf("the due check made %d requests (%v): the report polled the index itself", total, under)
	}
	if err := v.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !fx.tick(t) {
		t.Fatal("the tick after the view observed an edges write ran no pass")
	}
	if got := fx.srv.egressConflicts(); got["10.0.5.20"] != "betty" || len(fx.sent()) != 1 {
		t.Fatalf("the generation pass = %v, pages %q", got, fx.sent())
	}
	if fx.tick(t) {
		t.Fatal("a second tick on the same generation ran a pass")
	}
}

// A pass that ran while the watch could not vouch marked no generation, so
// the watch's recovery is due: an edges write made in between is read on
// the first tick after it, not at the backstop.
func TestEgressReportRunsWhenTheWatchRecovers(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-recover")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	v := armRecordView(t, fx.srv, fx.cs)
	fx.cs.indexDown(true)
	_ = v.Refresh(context.Background()) // the poll fails: the watch cannot vouch
	if v.Watch().Usable() {
		t.Fatal("the watch is still usable; the fixture tests nothing")
	}
	if !fx.tick(t) {
		t.Fatal("no first pass")
	}
	if fx.tick(t) {
		t.Fatal("a tick with the watch still unusable ran a pass")
	}

	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	fx.cs.indexDown(false)
	if err := v.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !fx.tick(t) {
		t.Fatal("the tick after the watch recovered ran no pass")
	}
	if got := fx.srv.egressConflicts(); got["10.0.5.20"] != "betty" || len(fx.sent()) != 1 {
		t.Fatalf("the recovery pass = %v, pages %q", got, fx.sent())
	}
	if fx.tick(t) {
		t.Fatal("a second tick on the recovered generation ran a pass")
	}
}

// A policy row that does not open (here: the console's key has changed
// since it was signed) is not checked, and the pass says so, on the
// schedule, with no request of the bucket.
func TestEgressReportLogsRowsThatDoNotOpen(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-unopened")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	_, other, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Key = other
	fx.cs.taken()
	if !fx.tick(t) {
		t.Fatal("no pass with a row that does not open")
	}
	fx.logs.has(t, "console: egress report: not checked, the recorded policy does not open: "+fx.sqid+"/shop")
	passes := fx.ticks(t, reportDay)
	if passes < 43 || passes > 48 {
		t.Fatalf("%d diagnostic passes in a day, want the backstop's 43 to 48", passes)
	}
	if total, under := fx.cs.taken(); total != 0 {
		t.Fatalf("diagnostic passes made %d requests: %v", total, under)
	}
	if got := fx.srv.egressConflicts(); got == nil || len(got) != 0 || len(fx.sent()) != 0 {
		t.Fatalf("conflicts %v, pages %q", got, fx.sent())
	}
}

// The report is read-only and runs on every console (ruling C6): a console
// that is not the policy writer, and whose writer lease would be refused,
// still reports, and asks for no lease to do it.
func TestEgressReportRunsWithoutTheWriterLease(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-lease")
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate) // sole: no bucket yet
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	f := &fakePolicyLeaser{err: errors.New("acquire lease: held by another console")}
	fx.srv.cfg.Bucket = "deploy"
	fx.srv.cfg.PolicyLease = f.leaser
	if fx.srv.policyHeld() {
		t.Fatal("the console still holds the writer lease; the fixture tests nothing")
	}
	if !fx.tick(t) {
		t.Fatal("a console that is not the writer ran no pass")
	}
	if got := fx.srv.egressConflicts(); got["10.0.5.20"] != "betty" || len(fx.sent()) != 1 {
		t.Fatalf("the non-writer's pass = %v, pages %q", got, fx.sent())
	}
	if n := f.callCount(); n != 0 {
		t.Fatalf("the report asked for the writer lease %d times, want none", n)
	}
}

// With no allow in any row (no rows, then a policy that sets only a size)
// no pass runs and nothing is requested, all day.
func TestEgressReportIsQuietWithNoAllows(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-quiet")
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	fx.cs.taken()
	if n := fx.ticks(t, 120); n != 0 {
		t.Fatalf("with no policy rows, %d passes ran", n)
	}
	fx.mustPut(t, "shop", `{"default_size":"large"}`, policyCreate)
	fx.cs.taken()
	if n := fx.ticks(t, reportDay); n != 0 {
		t.Fatalf("with no allow, %d passes ran in a day", n)
	}
	if total, under := fx.cs.taken(); total != 0 {
		t.Fatalf("with no allow, the report made %d requests: %v", total, under)
	}
	if got := fx.srv.egressConflicts(); got != nil || len(fx.sent()) != 0 {
		t.Fatalf("conflicts %v, pages %q", got, fx.sent())
	}
}

// Revoking every allow clears the last pass's findings on the next pass,
// which then requests nothing.
func TestEgressReportClearsWhenTheAllowsGo(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-clear")
	first := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	fx.tick(t)
	if got := fx.srv.egressConflicts(); got["10.0.5.20"] != "betty" {
		t.Fatalf("conflicts = %v", got)
	}
	fx.mustPut(t, "shop", `{"egress_allow":[]}`, policyIfMatch(first.ETag))
	fx.cs.taken()
	if n := fx.ticks(t, reportBackstopTo); n != 1 {
		t.Fatalf("%d passes after the allows went, want 1 to clear the findings", n)
	}
	if got := fx.srv.egressConflicts(); got == nil || len(got) != 0 {
		t.Fatalf("conflicts after the allows went = %v, want empty", got)
	}
	if total, under := fx.cs.taken(); total != 0 {
		t.Fatalf("the clearing pass made %d requests: %v", total, under)
	}
	if n := fx.ticks(t, reportDay); n != 0 {
		t.Fatalf("%d passes ran with nothing to report", n)
	}
}

// Without a deployment bucket the report does not start.
func TestEgressReportNeedsABucket(t *testing.T) {
	t.Parallel()
	s := &Server{policyLog: func(string, ...any) {}}
	done := make(chan struct{})
	go func() { s.StartEgressReport(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StartEgressReport with no bucket did not return")
	}
}

// The §3a console budget for the report, pinned (ruling 11). Fails on any increase.
func TestEgressReportKeepsTheRequestBudget(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-budget")
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.1.6"})
	putEdgesAddrs(t, fx.cs, "cleo", []string{"10.0.1.7", "fd00:5::/64"})
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	fx.mustPut(t, "shop-b", `{"egress_allow":["10.0.5.21"]}`, policyCreate)
	v := armRecordView(t, fx.srv, fx.cs)
	if !fx.tick(t) {
		t.Fatal("no first pass")
	}
	fx.cs.taken()

	// One day, 30 s ticks, nothing written.
	passes := fx.ticks(t, reportDay)
	total, under := fx.cs.taken(edgesfile.Prefix, apppolicy.Prefix)
	if passes < 43 || passes > 48 {
		t.Fatalf("%d passes in a day, want the backstop's 43 to 48", passes)
	}
	if n := under["ListETags "+edgesfile.Prefix]; n > 48 || n != passes {
		t.Fatalf("%d ETag listings of %s in a day over %d passes, want one a pass and at most 48", n, edgesfile.Prefix, passes)
	}
	if n := under["Get "+edgesfile.Prefix]; n != 0 {
		t.Fatalf("%d Gets of unchanged edges files in a day, want 0", n)
	}
	if n := under["List "+apppolicy.Prefix] + under["ListETags "+apppolicy.Prefix] + under["Get "+apppolicy.Prefix]; n != 0 {
		t.Fatalf("%d requests under %s in a day, want 0", n, apppolicy.Prefix)
	}
	if extra := total - under["ListETags "+edgesfile.Prefix]; extra != 0 {
		t.Fatalf("the report made %d requests in a day beyond its ETag listings (a List, an index poll, ...)", extra)
	}

	// One edges file rewritten: the view's refresh observes the bump, and
	// the next tick runs a pass that reads just that file.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.1.6", "10.0.1.8"})
	if err := v.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fx.cs.taken()
	if !fx.tick(t) {
		t.Fatal("the tick after an edges write ran no pass")
	}
	total, under = fx.cs.taken(edgesfile.Prefix)
	if under["ListETags "+edgesfile.Prefix] != 1 || under["Get "+edgesfile.Prefix] != 1 || total != 2 {
		t.Fatalf("the pass after one edges write made %d requests (%v), want 1 ETag listing and 1 Get", total, under)
	}
}

// TestEgressReportKeepsAConflictItCannotRead is final review F4: an
// established finding survives a pass that cannot read the box's whole
// address list (its changed file's Get fails; it republishes with no
// addrs; another file is unreadable after the box's went), with no new
// alert, and is cleared only once a pass establishes the end: the box's
// file read without the address, or gone from a listing with nothing
// unreadable, or the address no longer allowed.
func TestEgressReportKeepsAConflictItCannotRead(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-keep")
	first := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20","10.0.5.21"]}`, policyCreate)
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	held := map[string]string{"10.0.5.20": "betty"}
	pass := func(step string, want map[string]string) {
		t.Helper()
		if n := fx.ticks(t, reportBackstopTo); n != 1 {
			t.Fatalf("%s: %d passes, want 1", step, n)
		}
		if got := fx.srv.egressConflicts(); !maps.Equal(got, want) {
			t.Fatalf("%s: conflicts = %v, want %v", step, got, want)
		}
	}
	if !fx.tick(t) {
		t.Fatal("no first pass")
	}
	if got := fx.srv.egressConflicts(); !maps.Equal(got, held) || len(fx.sent()) != 1 {
		t.Fatalf("established: conflicts %v, pages %q", got, fx.sent())
	}

	// betty's file changes and cannot be fetched: kept.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.9.9"})
	fx.cs.failGetOf(edgesfile.Key("betty"))
	pass("betty's changed file unreadable", held)
	fx.cs.failGetOf("")

	// betty republishes with no address list: kept.
	putEdgesAddrs(t, fx.cs, "betty", nil)
	pass("betty publishes addrs null", held)
	if got := fx.sent(); len(got) != 1 {
		t.Fatalf("a kept finding paged again: %q", got)
	}

	// betty's file read in full, without the address: cleared.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.9.9"})
	pass("betty read without it", map[string]string{})

	// Again; then betty's file goes while annie's cannot be read: kept,
	// since the unreadable file might be betty's.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	pass("betty holds it again", held)
	if err := fx.cs.DirStore.Delete(context.Background(), edgesfile.Key("betty")); err != nil {
		t.Fatal(err)
	}
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.6"})
	fx.cs.failGetOf(edgesfile.Key("annie"))
	pass("betty's file gone, annie's unreadable", held)
	fx.cs.failGetOf("")

	// Every listed file read and betty's not among them: cleared.
	pass("betty's file gone, every file read", map[string]string{})

	// A kept finding goes with its allow.
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20"})
	pass("betty back", held)
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.5.20", "10.0.9.9"})
	fx.cs.failGetOf(edgesfile.Key("betty"))
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.21"]}`, policyIfMatch(first.ETag))
	pass("the allow narrowed while betty is unreadable", map[string]string{})
}

func prefixes(t *testing.T, ss ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		if !strings.Contains(s, "/") {
			a := netip.MustParseAddr(s)
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// setBoxRelease writes a fresh heartbeat for label naming release rel ("" for
// a heartbeat that names none).
func setBoxRelease(t *testing.T, s release.Store, label, rel string, at time.Time) {
	t.Helper()
	if err := status.WriteBox(context.Background(), s, status.Box{Label: label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: rel}}); err != nil {
		t.Fatalf("snapshot %s: %v", label, err)
	}
}

// A range that holds a published box address is refused (409), naming the
// box and the address; a range that holds none goes through. Decision 8.
func TestEgressGrantRefusesARangeHoldingAFleetAddress(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	now := time.Now()
	putEdgesAddrs(t, cs, "annie", []string{"10.0.64.7", "fd00:5::/64"})
	setBoxRelease(t, cs, "annie", "v0.43.0", now)
	for _, c := range []struct {
		add  string
		want string
	}{
		{"10.0.64.0/20", "10.0.64.0/20 overlaps 10.0.64.7, an address or range held by box annie. an egress allow cannot open a box of this fleet"},
		{"fd00:5::/48", "fd00:5::/48 overlaps fd00:5::/64, an address or range held by box annie. an egress allow cannot open a box of this fleet"},
	} {
		nc, ref := s.egressGrantCheck(context.Background(), prefixes(t, c.add))
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != c.want {
			t.Errorf("grant %s = %v %+v, want 409 %q", c.add, nc, ref, c.want)
		}
	}
	nc, ref := s.egressGrantCheck(context.Background(), prefixes(t, "10.0.80.0/20", "fd00:6::/48"))
	if ref != nil || nc == nil || len(nc) != 0 {
		t.Fatalf("ranges no box address is in = %#v %+v, want [] and no refusal", nc, ref)
	}
}

// Through the door: a range is added only while every fresh box runs
// EgressPrefixFloor or later (decision 9). A single address is never held
// up by the floor, nor is a revoke of a range.
func TestPolicyDoorRangeNeedsTheFloorOnEveryBox(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-range-floor")
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxRelease(t, fx.rel, "annie", "v0.43.0", now)
	putEdgesAddrs(t, fx.rel, "betty", []string{"10.0.1.6"})
	setBoxRelease(t, fx.rel, "betty", "v0.42.1", now)
	putEdgesAddrs(t, fx.rel, "olive", []string{"10.0.1.7"})
	setBoxRelease(t, fx.rel, "olive", "v0.30.0", now.Add(-24*time.Hour)) // stale: not counted

	st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.64.0/20"]}`, policyCreate)
	if want := "box betty reports v0.42.1. allowing a range needs v0.43.0 or later on every box. single addresses are unaffected"; st != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("a range with betty on v0.42.1 = %d %s, want 409 %q", st, out, want)
	}
	fx.noObject(t, "shop")

	single := fx.mustPut(t, "shop", `{"egress_allow":["10.0.64.5"]}`, policyCreate)

	setBoxRelease(t, fx.rel, "betty", "v0.43.0", now)
	ranged := fx.mustPut(t, "shop", `{"egress_allow":["10.0.64.0/20","10.0.64.5"]}`, policyIfMatch(single.ETag))
	if want := []string{"10.0.64.0/20", "10.0.64.5"}; !slices.Equal(ranged.Policy.EgressAllow, want) {
		t.Fatalf("allow = %v, want %v", ranged.Policy.EgressAllow, want)
	}

	setBoxRelease(t, fx.rel, "betty", "", now) // names no release: below
	if st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.64.0/20","fd00:5::/64"]}`, policyIfMatch(ranged.ETag)); st != http.StatusConflict ||
		errorOf(t, out) != "box betty reports no release. allowing a range needs v0.43.0 or later on every box. single addresses are unaffected" {
		t.Fatalf("a second range with betty naming no release = %d %s, want 409", st, out)
	}
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.64.0/20"]}`, policyIfMatch(ranged.ETag))
}

// A heartbeat read that fails refuses a range with 503: the floor is not
// passed on what the console could not see.
func TestEgressGrantRangeFloorUnreadable(t *testing.T) {
	t.Parallel()
	s, cs := grantServer(t)
	putEdgesAddrs(t, cs, "annie", []string{"10.0.1.5"})
	setBoxRelease(t, cs, "annie", "v0.43.0", time.Now())
	cs.fail(true)
	_, ref := s.egressGrantCheck(context.Background(), prefixes(t, "10.0.64.0/20"))
	if want := "the fleet's list of boxes could not be read. try again in a minute"; ref == nil ||
		ref.Status != http.StatusServiceUnavailable || ref.Msg != want {
		t.Fatalf("a range with heartbeats unreadable = %+v, want 503 %q", ref, want)
	}
}

// grantAdded works on prefixes: an entry already allowed is not added, and
// a range and an address inside it are separate entries.
func TestGrantAddedPrefixes(t *testing.T) {
	t.Parallel()
	got, err := grantAdded([]string{"10.0.64.0/20", "10.0.5.20"}, []string{"10.0.64.0/20", "10.0.64.5", "fd00:5::/64"})
	if err != nil {
		t.Fatal(err)
	}
	if want := prefixes(t, "10.0.64.5", "fd00:5::/64"); !slices.Equal(got, want) {
		t.Fatalf("added = %v, want %v", got, want)
	}
}

// The report checks a range by containment: a box that later takes an
// address inside an allowed range is found, alerted on, and named by GET
// (which `apps show` marks with "!").
func TestEgressReportFlagsARangeHoldingABoxAddress(t *testing.T) {
	t.Parallel()
	fx := newReportFx(t, "code-egress-report-range")
	setBoxRelease(t, fx.cs, "annie", "v0.43.0", time.Now())
	putEdgesAddrs(t, fx.cs, "annie", []string{"10.0.1.5"})
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.64.0/20","10.0.5.21"]}`, policyCreate)
	if !fx.tick(t) {
		t.Fatal("the first tick with a live allow ran no pass")
	}
	if got := fx.srv.egressConflicts(); len(got) != 0 {
		t.Fatalf("conflicts before a box takes an address = %v", got)
	}
	putEdgesAddrs(t, fx.cs, "betty", []string{"10.0.64.9"})
	if n := fx.ticks(t, reportBackstopTo); n != 1 {
		t.Fatalf("the backstop ran %d passes, want 1", n)
	}
	if got := fx.srv.egressConflicts(); !maps.Equal(got, map[string]string{"10.0.64.0/20": "betty"}) {
		t.Fatalf("conflicts = %v, want 10.0.64.0/20 on betty", got)
	}
	want := "Egress allow 10.0.64.0/20 now holds a fleet box's address.\n" +
		"App shop in account id " + fx.sqid + " may reach 10.0.64.0/20, and box betty now holds an address in that range. " +
		"The allow is still in force. Set the whole list again without that range by running carlos apps set shop --egress-allow, or move the address off the box."
	if got := fx.sent(); len(got) != 1 || got[0] != want {
		t.Fatalf("pages = %q, want one: %q", got, want)
	}
	if g := fx.get(t, "shop"); !slices.Equal(g.EgressConflicts, []string{"10.0.64.0/20"}) {
		t.Fatalf("GET egress_conflicts = %v, want [10.0.64.0/20]", g.EgressConflicts)
	}
}

// carlos status --layout marks a range the report found, in the form the box
// reports it (the entry's stored form).
func TestEgressViewMarksARange(t *testing.T) {
	t.Parallel()
	e := egressView(status.HostEgress{Allowed: []string{"10.0.5.20", "10.0.64.0/20"}}, true, map[string]string{"10.0.64.0/20": "betty"})
	if !slices.Equal(e.Conflicts, []string{"10.0.64.0/20"}) {
		t.Fatalf("conflicts = %v, want [10.0.64.0/20]", e.Conflicts)
	}
}

// The floor reads every fleet's heartbeats as well as the platform's: an
// old box under fleets/<name>/ refuses a range, a detached one does not
// count, and a fleet heartbeat that cannot be read refuses with 503.
func TestEgressGrantRangeFloorCountsFleetBoxes(t *testing.T) {
	t.Parallel()
	fx := newConsoleFixture(t)
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxRelease(t, fx.rel, "annie", "v0.43.0", now)
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	if _, err := reg.CreateFleet(registry.Fleet{Name: "fx", Account: fx.sqid, Bucket: "fx-data"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"bx-1", "bx-2"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "fx", Label: label, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	fleet := release.NewPrefixStore(fx.rel, "fleets/fx/")
	setBoxRelease(t, fleet, "bx-1", "v0.43.0", now)
	setBoxRelease(t, fleet, "bx-2", "v0.42.1", now)
	ctx := context.Background()

	_, ref := fx.srv.egressGrantCheck(ctx, prefixes(t, "10.0.64.0/20"))
	if want := "box bx-2 reports v0.42.1. allowing a range needs v0.43.0 or later on every box. single addresses are unaffected"; ref == nil ||
		ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("a range with fleet box bx-2 on v0.42.1 = %+v, want 409 %q", ref, want)
	}

	if err := reg.SetFleetBoxStatus("fx", "bx-2", "detached"); err != nil {
		t.Fatal(err)
	}
	if _, ref := fx.srv.egressGrantCheck(ctx, prefixes(t, "10.0.64.0/20")); ref != nil {
		t.Fatalf("a range with old bx-2 detached = %+v, want no refusal", ref)
	}

	putFixtureObject(t, fleet, "status/boxes/bx-3.json", []byte(`{"label":"bx-3",`))
	_, ref = fx.srv.egressGrantCheck(ctx, prefixes(t, "10.0.64.0/20"))
	if want := "the fleet's list of boxes could not be read. try again in a minute"; ref == nil ||
		ref.Status != http.StatusServiceUnavailable || ref.Msg != want {
		t.Fatalf("a range with a fleet heartbeat unreadable = %+v, want 503 %q", ref, want)
	}
	if _, ref := fx.srv.egressGrantCheck(ctx, prefixes(t, "10.0.64.5")); ref != nil {
		t.Fatalf("a single address with a fleet heartbeat unreadable = %+v, want no refusal", ref)
	}
}
