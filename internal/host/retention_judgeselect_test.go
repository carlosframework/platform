package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
	"github.com/carlosframework/platform/internal/status"
)

// The retention pass reads an app's records, and so its slots and the box
// reports' verdict on it, only when the app has versions it could prune
// (S3 polling part 4, Task 8, spec §3.2): per app it calls PruneEligible
// once, with this box's pins only; an empty answer ends the app's turn,
// and otherwise settingsProtected's extra protections are taken out of
// the answer (withoutProtected). That equals today's PruneEligible(pins ∪
// extra) because PruneEligible only unions alsoProtected into its
// protected set and returns the unprotected valid versions in order
// (release/prune.go). Under provision.JudgeAllForced the pass runs today's
// order, the differential's baseline (plan R1-6).

// retentionStore is the store a retention test's pass reads: the
// bucket-shaped, counting DirStore, which also logs every listing (List and
// ListMod, by prefix) and every delete, in call order.
type retentionStore struct {
	*bucketShapedDirStore
	mu       sync.Mutex
	lists    []string
	deletes  []string
	failList map[string]bool // prefixes whose ListMod fails
}

// errRJList is a failed release listing.
var errRJList = errors.New("rj: injected listing failure")

func (s *retentionStore) note(to *[]string, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*to = append(*to, v)
}

func (s *retentionStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.note(&s.lists, prefix)
	return s.bucketShapedDirStore.List(ctx, prefix)
}

func (s *retentionStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	s.note(&s.lists, prefix)
	keys, err := s.bucketShapedDirStore.ListMod(ctx, prefix)
	if s.failList[prefix] {
		return nil, errRJList // the request was made (and counted), and failed
	}
	return keys, err
}

func (s *retentionStore) Delete(ctx context.Context, key string) error {
	s.note(&s.deletes, key)
	return s.bucketShapedDirStore.Delete(ctx, key)
}

func (s *retentionStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists, s.deletes = nil, nil
}

// rjApp is one app's releases in a retention world.
type rjApp struct {
	Keep     int    // the retention record's keep; 0 writes no record
	Versions int    // v01..vNN, stamped an hour apart, oldest first, a month old
	Recent   int    // the newest Recent versions are inside the bake hold
	Channel  string // the version channel "edge" points at ("" none)
	Tag      string // the version a tag names ("" none)
	// PruneEligible failures: the releases listing fails, the channel
	// pointer does not verify, a tag does not decode.
	FailReleases, BadChannel, BadTag bool
}

// pruneFails reports whether PruneEligible fails for the app.
func (a rjApp) pruneFails() bool { return a.FailReleases || a.BadChannel || a.BadTag }

// rjReport is one box report, written GeneratedAt Age ago.
type rjReport struct {
	Label string
	Age   time.Duration
	Pins  map[string]status.BuildStatePins
	Err   string
}

// rjPlan is everything a retention world writes beyond the Spec's records
// and slots: each app's releases (keyed "<acct>/<app>"), this box's rows
// with their pins, the records' pins (by record key, valid bodies only),
// and the box reports (Broken adds an unreadable one, so the reports are
// not all read).
type rjPlan struct {
	Apps    map[string]rjApp
	Routes  []registry.Route
	Pins    map[string]string
	Reports []rjReport
	Broken  bool
}

// rjNow is every retention world's clock: version stamps and report times
// are taken from it, so two worlds of one Spec write the same times and log
// the same lines. The pass itself reads time.Now.
var rjNow = time.Now()

func rjVersion(i int) string { return fmt.Sprintf("v%02d", i) }

func rjKey(acct, app string) string { return acct + "/" + app }

// inPass is the apps a pass takes a turn for: a row of this box names the
// app, and the app has a retention record.
func (p rjPlan) inPass() map[string]bool {
	out := map[string]bool{}
	for _, rt := range p.Routes {
		if rt.App == "" || rt.IsForward() {
			continue
		}
		if k := rjKey(release.RouteAccount(rt), rt.App); p.Apps[k].Keep > 0 {
			out[k] = true
		}
	}
	return out
}

// prunable is the versions of app k PruneEligible returns with this box's
// pins only, oldest first, stated from the plan independently of the
// code: every version except the newest Keep, those inside the bake hold,
// the one the channel names, the one the tag names, and any a row of this
// box names as its version, previous or good build.
func (p rjPlan) prunable(k string) []string {
	a := p.Apps[k]
	if a.Keep == 0 {
		return nil
	}
	protected := map[string]bool{a.Channel: true, a.Tag: true}
	for _, rt := range p.Routes {
		if rt.App != "" && !rt.IsForward() && rjKey(release.RouteAccount(rt), rt.App) == k {
			protected[rt.Version], protected[rt.PrevVersion], protected[rt.GoodVersion] = true, true, true
		}
	}
	var out []string
	for i := 1; i <= a.Versions-max(a.Keep, a.Recent); i++ {
		if v := rjVersion(i); !protected[v] {
			out = append(out, v)
		}
	}
	return out
}

// emptyPrunable is, for every app in the pass, whether its pins-only
// prunable set is empty. An app whose PruneEligible fails has no answer,
// so it is not empty: its records are read, as today.
func (p rjPlan) emptyPrunable() map[string]bool {
	out := map[string]bool{}
	for k := range p.inPass() {
		out[k] = !p.Apps[k].pruneFails() && len(p.prunable(k)) == 0
	}
	return out
}

// coverage is the records a pass judges, from the plan (plan R2-3): every
// record of an app in the pass is listed; filtered, the records of an app
// whose pins-only set is empty are skipped, and the skipped hosts are
// their hosts that have a slot key, minus every host any judged record
// names (its slot is read for that record).
func (p rjPlan) coverage(sp judgediff.Spec, filtered bool) provision.Coverage {
	cov := provision.Coverage{Skipped: map[string]bool{}, SkippedHosts: map[string]bool{}}
	in, empty := p.inPass(), p.emptyPrunable()
	judgedHosts := map[string]bool{}
	for _, r := range sp.Records {
		k := rjKey(r.Account, r.App)
		if !in[k] {
			continue
		}
		cov.Listed++
		if filtered && empty[k] {
			cov.Skipped[r.Key()] = true
			continue
		}
		cov.Judged++
		judgedHosts[r.Host] = true
	}
	for _, r := range sp.Records {
		if cov.Skipped[r.Key()] && !judgedHosts[r.Host] && provision.HostIncarnationKey(r.Host) != "" {
			cov.SkippedHosts[r.Host] = true
		}
	}
	return cov
}

// retentionWorld is one materialized Spec and plan: the deployment store
// (counted, read-hooked), a separate status store with the box reports,
// this box's registry and the release key.
type retentionWorld struct {
	sp      judgediff.Spec
	plan    rjPlan
	world   *judgediff.World
	root    string
	s       *retentionStore
	reports *release.DirStore
	reg     *registry.Registry
	pub     ed25519.PublicKey
}

func newRetentionWorld(t *testing.T, sp judgediff.Spec, plan rjPlan) *retentionWorld {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "") // claims off: the provision guards read the process env
	// Building the world may log; only the pass's own lines are compared.
	out := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(out)

	root := t.TempDir()
	d := release.NewDirStore(root)
	bs := newBucketShapedDirStore(d)
	put := func(key string, body []byte) error {
		p := filepath.Join(root, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, body, 0o644)
	}
	world := judgediff.Materialize(t, sp, judgediff.Backend{Put: put, SetGetHook: func(h func(string) error) { d.GetHook = h }}, nil)
	x := &retentionWorld{sp: sp, plan: plan, world: world, root: root, s: &retentionStore{bucketShapedDirStore: bs},
		reports: release.NewDirStore(t.TempDir()), reg: restartTestRegistry(t)}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range sp.Records {
		pin, ok := plan.Pins[r.Key()]
		if !ok || r.Body != judgediff.BodyValid {
			continue
		}
		rec := r.Record(sp.Now)
		rec.Pin = pin
		body, err := json.Marshal(rec)
		must(err)
		must(put(r.Key(), body))
	}
	ctx := context.Background()
	var priv ed25519.PrivateKey
	priv, x.pub = retentionKeys(t)
	now := rjNow
	base := now.Add(-30 * 24 * time.Hour)
	for _, k := range slices.Sorted(maps.Keys(plan.Apps)) {
		acct, app, _ := strings.Cut(k, "/")
		a := plan.Apps[k]
		if a.Keep > 0 {
			must(release.SetRetention(ctx, x.s, acct, app, a.Keep, "test", now))
		}
		for i := 1; i <= a.Versions; i++ {
			at := base.Add(time.Duration(i) * time.Hour)
			if i > a.Versions-a.Recent {
				at = now.Add(-time.Duration(a.Versions-i+1) * time.Minute)
			}
			x.version(t, acct, app, rjVersion(i), at, true)
		}
		if a.Channel != "" {
			must(release.Promote(ctx, x.s, priv, acct, app, "edge", a.Channel))
		}
		if a.Tag != "" {
			tag, err := json.Marshal(release.Tag{Schema: 1, Version: "1.0.0", Release: a.Tag, TaggedAt: now})
			must(err)
			must(put(release.TagKey(acct, app, "1.0.0"), tag))
		}
		if a.BadChannel {
			must(put(release.ChannelKey(acct, app, "broken"), []byte(`{"not":"a signed pointer"}`)))
		}
		if a.BadTag {
			must(put(release.TagKey(acct, app, "9.9.9"), []byte("{")))
		}
		if a.FailReleases {
			if x.s.failList == nil {
				x.s.failList = map[string]bool{}
			}
			x.s.failList[release.ReleasesPrefix(acct, app)] = true
		}
	}
	for _, rt := range plan.Routes {
		must(x.reg.Upsert(rt))
	}
	for _, r := range plan.Reports {
		must(status.WriteBox(ctx, x.reports, status.Box{Label: r.Label, GeneratedAt: now.Add(-r.Age),
			Metrics: &status.BoxMetrics{BuildStates: r.Pins, BuildStatesErr: r.Err}}))
	}
	if plan.Broken {
		if _, err := x.reports.Put(ctx, "status/boxes/broken.json", []byte("{"), ""); err != nil {
			t.Fatal(err)
		}
	}
	return x
}

// version writes one shipped version, its manifest and (with artifact) its
// artifact, stamped at.
func (x *retentionWorld) version(t *testing.T, acct, app, v string, at time.Time, artifact bool) {
	t.Helper()
	m := release.Manifest{Schema: 1, App: app, Version: v, Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-arm64": {File: app, SHA256: strings.Repeat("a", 64), Size: 1}}}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string][]byte{release.ManifestKey(acct, app, v): body}
	if artifact {
		keys[release.ArtifactKey(acct, app, v, "linux-arm64")] = []byte("a binary")
	}
	for key, b := range keys {
		p := filepath.Join(x.root, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// rjOutcome is one pass: what it returned, every version it deleted (the
// keys, per app, in order), the versions left (the protections), and what
// it read.
type rjOutcome struct {
	sp     judgediff.Spec
	plan   rjPlan
	cov    provision.Coverage
	err    error
	counts map[string]int

	deleted map[string][]string // app -> deleted keys, in order
	present map[string][]string // app -> versions whose manifest is left
	slots   map[string]bool     // hosts whose slot was read
	gets    map[string]bool     // keys read
	lists   map[string]int      // prefix -> listings
}

func (o rjOutcome) PassFacts() judgediff.PassFacts {
	return judgediff.PassFacts{EmptyPrunable: o.plan.emptyPrunable()}
}

// pass runs one retention pass as retentionLoop does (the pass context's
// judge, the status store's reports) and returns its outcome. filtered is
// false for the baseline, which the caller runs under JudgeAllForced.
func (x *retentionWorld) pass(t *testing.T, filtered bool) rjOutcome {
	t.Helper()
	x.world.ResetReads()
	x.s.reset()
	x.s.wit.Reset()
	ctx := provision.WithLifetimes(context.Background(), provision.NewLifetimeJudge())
	err := retentionPass(ctx, x.s, &boxReports{status: x.reports}, x.pub, x.reg)
	out := rjOutcome{sp: x.sp, plan: x.plan, cov: x.plan.coverage(x.sp, filtered), err: err, counts: x.s.wit.Counts(),
		deleted: map[string][]string{}, present: map[string][]string{}, slots: x.world.SlotReads(), gets: map[string]bool{}, lists: map[string]int{}}
	for _, k := range x.world.Reads() {
		out.gets[k] = true
	}
	x.s.mu.Lock()
	for _, p := range x.s.lists {
		out.lists[p]++
	}
	for _, key := range x.s.deletes {
		parts := strings.SplitN(key, "/", 4)
		if len(parts) < 4 {
			t.Fatalf("a delete outside an app: %s", key)
		}
		k := rjKey(parts[1], parts[2])
		out.deleted[k] = append(out.deleted[k], key)
	}
	x.s.mu.Unlock()
	for k := range x.plan.Apps {
		acct, app, _ := strings.Cut(k, "/")
		keys, lerr := x.s.DirStore.List(context.Background(), release.ReleasesPrefix(acct, app))
		if lerr != nil {
			t.Fatal(lerr)
		}
		for _, key := range keys {
			if v, ok := strings.CutSuffix(strings.TrimPrefix(key, release.ReleasesPrefix(acct, app)), "/manifest.json"); ok {
				out.present[k] = append(out.present[k], v)
			}
		}
	}
	return out
}

// manifestDeletes is the versions o deleted for app k, in order (each
// DeleteVersion deletes the manifest first).
func (o rjOutcome) manifestDeletes(k string) []string {
	var out []string
	for _, key := range o.deleted[k] {
		if v, ok := strings.CutSuffix(key, "/manifest.json"); ok {
			out = append(out, v[strings.LastIndex(v, "/")+1:])
		}
	}
	return out
}

// Equal is the retention outcome rule, the filter-off run the receiver.
// The two runs must return the same error, delete the same keys per app in
// the same order, and leave the same versions. Expectations about reads
// come from the plan (coverage, prunable), never from the filtered run:
// the filtered run lists each app in the pass's releases, channels and
// tags exactly once and reads no record, record listing or slot the plan
// says it skips; the baseline lists every app in the pass's records and,
// for each skipped host, reads its slot wherever it read a record there
// (the baseline reads those slots, plan R2-3). Every deletion is one the
// pins-only set allows.
func (off rjOutcome) Equal(o judgediff.Outcome) error {
	on := o.(rjOutcome)
	if fmt.Sprint(off.err) != fmt.Sprint(on.err) {
		return fmt.Errorf("errors: off %v, on %v", off.err, on.err)
	}
	for _, k := range slices.Sorted(maps.Keys(off.plan.Apps)) {
		if !slices.Equal(off.deleted[k], on.deleted[k]) {
			return fmt.Errorf("%s: deleted off %v, on %v", k, off.deleted[k], on.deleted[k])
		}
		if !slices.Equal(off.present[k], on.present[k]) {
			return fmt.Errorf("%s: left off %v, on %v", k, off.present[k], on.present[k])
		}
		for _, v := range off.manifestDeletes(k) {
			if !slices.Contains(off.plan.prunable(k), v) {
				return fmt.Errorf("%s: deleted %s, which the pins-only set %v does not hold", k, v, off.plan.prunable(k))
			}
		}
	}
	for k := range on.plan.inPass() {
		acct, app, _ := strings.Cut(k, "/")
		// PruneEligible stops at its first failure: a failed releases
		// listing lists no channels, a pointer that does not verify no tags.
		a := on.plan.Apps[k]
		want := map[string]int{release.ReleasesPrefix(acct, app): 1, release.ChannelsPrefix(acct, app): 1, release.TagsPrefix(acct, app): 1}
		if a.FailReleases {
			want[release.ChannelsPrefix(acct, app)], want[release.TagsPrefix(acct, app)] = 0, 0
		} else if a.BadChannel {
			want[release.TagsPrefix(acct, app)] = 0
		}
		for p, n := range want {
			if on.lists[p] != n {
				return fmt.Errorf("the filtered run listed %s %d times, want %d", p, on.lists[p], n)
			}
		}
		if a.pruneFails() && (len(off.deleted[k]) > 0 || len(on.deleted[k]) > 0) {
			return fmt.Errorf("%s: PruneEligible fails, yet deleted off %v, on %v", k, off.deleted[k], on.deleted[k])
		}
		if n := off.lists[provision.RecordsPrefix(acct, app)]; n != 1 {
			return fmt.Errorf("the baseline listed %s's records %d times, want once", k, n)
		}
		wantRecs := 1
		if on.plan.emptyPrunable()[k] {
			wantRecs = 0
		}
		if n := on.lists[provision.RecordsPrefix(acct, app)]; n != wantRecs {
			return fmt.Errorf("the filtered run listed %s's records %d times, want %d", k, n, wantRecs)
		}
	}
	for _, r := range on.sp.Records {
		if !on.cov.Skipped[r.Key()] {
			continue
		}
		if on.gets[r.Key()] {
			return fmt.Errorf("the filtered run read %s, a record it skips", r.Key())
		}
		if on.cov.SkippedHosts[r.Host] && off.gets[r.Key()] && !off.slots[r.Host] {
			return fmt.Errorf("the baseline read %s but not the slot of %s", r.Key(), r.Host)
		}
	}
	for h := range on.cov.SkippedHosts {
		if on.slots[h] {
			return fmt.Errorf("the filtered run read the slot of %s, a skipped host", h)
		}
	}
	return nil
}

// retentionRefusal is the pass's per-app refusal line; its first group is
// the app ("<acct>/<app>").
var retentionRefusal = regexp.MustCompile(`^agent: retention (\S+/\S+): pruning nothing this pass: `)

// retentionAllowedLogs is retention's G2 allowlist (plan R3-3): the
// refusal line may disappear for an app whose pins-only prunable set is
// empty, whatever caused it, and for no other app.
var retentionAllowedLogs = []judgediff.Allowed{{
	Pattern: retentionRefusal,
	App: func(line string) string {
		if m := retentionRefusal.FindStringSubmatch(line); m != nil {
			return m[1]
		}
		return ""
	},
	When: func(f judgediff.PassFacts) bool { return f.EmptyPrunable[f.App] },
	Why:  "G2 (codex R2-2): an app with an empty prunable set reads no records or box reports, so its refusal is not logged",
}}

func init() { judgediff.Allowances.Register("retention", retentionAllowedLogs) }

// rjSpec is one account's records, each [app, host], incarnation 1 in
// region-a; the first record at a host owns its live slot.
func rjSpec(recs ...[2]string) judgediff.Spec {
	sp := judgediff.Spec{Seed: 1, Now: judgediff.FixedNow, Accounts: []judgediff.Account{{ID: 2, Sqid: domains.Sqid(2)}}}
	acct := sp.Accounts[0].Sqid
	slot := map[string]bool{}
	for _, r := range recs {
		sp.Records = append(sp.Records, judgediff.RecordSpec{Account: acct, App: r[0], Host: r[1], Region: "region-a", Channel: "edge", Incarnation: 1})
		if !slot[r[1]] {
			slot[r[1]] = true
			sp.Slots = append(sp.Slots, judgediff.SlotSpec{Host: r[1], Account: acct, App: r[0], Incarnation: 1, State: provision.SlotLive})
		}
	}
	return sp
}

// rjReports is one fresh, complete report per app, naming each of the
// app's hosts with builds.
func rjReports(sp judgediff.Spec, builds map[string][]string) []rjReport {
	byApp := map[string]map[string]status.BuildStatePins{}
	for _, r := range sp.Records {
		k := rjKey(r.Account, r.App)
		if byApp[k] == nil {
			byApp[k] = map[string]status.BuildStatePins{}
		}
		b := builds[r.Key()]
		if b == nil {
			b = []string{}
		}
		byApp[k][r.Host] = status.BuildStatePins{Account: r.Account, App: r.App, Builds: b, Complete: true}
	}
	var out []rjReport
	for i, k := range slices.Sorted(maps.Keys(byApp)) {
		out = append(out, rjReport{Label: fmt.Sprintf("box-%d", i), Age: time.Minute, Pins: byApp[k]})
	}
	return out
}

// rjRow is this box's row for host of app, with its pins.
func rjRow(sp judgediff.Spec, app, host, version, prev, good string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", App: app, Account: sp.Accounts[0].Sqid, Version: version, PrevVersion: prev, GoodVersion: good}
}

// rjRun runs sp and plan's pass twice from fresh worlds: the baseline
// (JudgeAllForced), then filtered, each with its log lines, failing the
// slots of fail in both.
func rjRun(t *testing.T, sp judgediff.Spec, plan rjPlan, fail map[string]bool) (off, on rjOutcome, offLogs, onLogs *judgediff.Logs) {
	t.Helper()
	func() {
		defer provision.ForceJudgeAllForTest(true)()
		x := newRetentionWorld(t, sp, plan)
		x.world.FailSlots(fail)
		offLogs = judgediff.CaptureLogs(t)
		defer offLogs.Stop()
		off = x.pass(t, false)
	}()
	x := newRetentionWorld(t, sp, plan)
	x.world.FailSlots(fail)
	onLogs = judgediff.CaptureLogs(t)
	on = x.pass(t, true)
	onLogs.Stop()
	return off, on, offLogs, onLogs
}

// refusals is the apps whose refusal line logs has.
func refusals(logs *judgediff.Logs) map[string]bool {
	out := map[string]bool{}
	for _, l := range logs.Lines() {
		if m := retentionRefusal.FindStringSubmatch(l); m != nil {
			out[m[1]] = true
		}
	}
	return out
}

// An app with fewer versions than Keep has nothing to prune: the pass
// lists none of its records and reads none of its records or slots. A
// prunable app in the same pass is read as today.
func TestRetentionEmptyPrunableSetReadsNoRecords(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"}, [2]string{"app1", "h3.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps:    map[string]rjApp{rjKey(acct, "app0"): {Keep: 20, Versions: 10}, rjKey(acct, "app1"): {Keep: 20, Versions: 22}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v10", "", ""), rjRow(sp, "app1", "h3.example.com", "v22", "", "")},
		Reports: rjReports(sp, nil),
	}
	off, on, _, _ := rjRun(t, sp, plan, nil)
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	empty := provision.RecordsPrefix(acct, "app0")
	if on.lists[empty] != 0 {
		t.Errorf("the filtered pass listed app0's records %d times, want 0", on.lists[empty])
	}
	for _, h := range []string{"h1.example.com", "h2.example.com"} {
		if key := provision.RecordKey(acct, "app0", h); on.gets[key] {
			t.Errorf("the filtered pass read %s", key)
		}
		if on.slots[h] {
			t.Errorf("the filtered pass read the slot of %s", h)
		}
		if !off.slots[h] {
			t.Errorf("the baseline did not read the slot of %s: the test shows nothing", h)
		}
	}
	if !on.slots["h3.example.com"] || on.lists[provision.RecordsPrefix(acct, "app1")] != 1 {
		t.Errorf("the prunable app's records were not read: slots %v, lists %v", on.slots, on.lists)
	}
	if got := on.manifestDeletes(rjKey(acct, "app1")); !slices.Equal(got, []string{"v01", "v02"}) {
		t.Errorf("app1 deleted %v, want [v01 v02]", got)
	}
	if len(on.deleted[rjKey(acct, "app0")]) != 0 {
		t.Errorf("app0 deleted %v", on.deleted[rjKey(acct, "app0")])
	}
}

// A prunable app whose record pins one candidate: the pinned version is
// kept and the other candidates are deleted, oldest first, as today.
func TestRetentionPrunableAppAsToday(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps:    map[string]rjApp{rjKey(acct, "app0"): {Keep: 20, Versions: 26, Channel: "v06", Tag: "v05"}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v26", "v04", "")},
		Pins:    map[string]string{provision.RecordKey(acct, "app0", "h2.example.com"): "v02"},
		Reports: rjReports(sp, map[string][]string{provision.RecordKey(acct, "app0", "h1.example.com"): {"v26", "v03"}}),
	}
	off, on, _, _ := rjRun(t, sp, plan, nil)
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	k := rjKey(acct, "app0")
	if got := plan.prunable(k); !slices.Equal(got, []string{"v01", "v02", "v03"}) {
		t.Fatalf("fixture: pins-only set %v", got)
	}
	for _, run := range []rjOutcome{off, on} {
		if got := run.manifestDeletes(k); !slices.Equal(got, []string{"v01"}) {
			t.Errorf("deleted %v, want [v01]: the record's pin v02 and the reported build v03 are kept", got)
		}
		if len(run.present[k]) != 25 || slices.Contains(run.present[k], "v01") {
			t.Errorf("left %v", run.present[k])
		}
	}
	if !on.slots["h1.example.com"] || !on.slots["h2.example.com"] {
		t.Errorf("the prunable app's slots were not read: %v", on.slots)
	}
}

// G2's diagnostic: an app with an empty prunable set whose slot cannot be
// read refused with a log line today; filtered it reads nothing and logs
// nothing. Nothing is deleted either way.
func TestRetentionUnreadableSlotEmptySetNoRefusalLog(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps:    map[string]rjApp{rjKey(acct, "app0"): {Keep: 20, Versions: 12}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v12", "", "")},
		Reports: rjReports(sp, nil),
	}
	off, on, offLogs, onLogs := rjRun(t, sp, plan, map[string]bool{"h2.example.com": true})
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	k := rjKey(acct, "app0")
	if !refusals(offLogs)[k] {
		t.Fatalf("the baseline did not refuse: %v", offLogs.Lines())
	}
	if got := onLogs.Lines(); len(got) != 0 {
		t.Errorf("the filtered pass logged %v, want nothing", got)
	}
	if len(off.deleted[k])+len(on.deleted[k]) != 0 {
		t.Errorf("deleted: off %v, on %v", off.deleted[k], on.deleted[k])
	}
	if err := judgediff.DiffLogs(offLogs, onLogs, nil, on.PassFacts(), retentionAllowedLogs); err != nil {
		t.Errorf("the oracle refuses the documented difference: %v", err)
	}
}

// withoutProtected(PruneEligible(pins), extra) is PruneEligible(pins ∪
// extra), in order, for random version sets, holds, channels, tags, pins
// and extras.
func TestRetentionWithoutProtectedEqualsUnion(t *testing.T) {
	ctx := context.Background()
	_, pub := retentionKeys(t)
	rng := rand.New(rand.NewSource(336))
	nonEmpty := 0
	for i := range 60 {
		sp := rjSpec()
		acct := sp.Accounts[0].Sqid
		a := rjApp{Keep: 20 + rng.Intn(3), Versions: 15 + rng.Intn(16)}
		if rng.Intn(3) == 0 {
			a.Recent = 1 + rng.Intn(4)
		}
		if rng.Intn(2) == 0 {
			a.Tag = rjVersion(1 + rng.Intn(a.Versions))
		}
		x := newRetentionWorld(t, sp, rjPlan{Apps: map[string]rjApp{rjKey(acct, "app0"): a}})
		if rng.Intn(4) == 0 {
			// A version with no artifact, and a name PruneEligible refuses to
			// turn into a key.
			x.version(t, acct, "app0", rjVersion(40), time.Now().Add(-40*24*time.Hour), false)
			if err := os.MkdirAll(filepath.Join(x.root, filepath.FromSlash(release.ReleasesPrefix(acct, "app0")), "bad name"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(x.root, filepath.FromSlash(release.ReleasesPrefix(acct, "app0")), "bad name", "manifest.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		pick := func(p float64) map[string]bool {
			out := map[string]bool{}
			for v := 1; v <= a.Versions+1; v++ {
				if rng.Float64() < p {
					out[rjVersion(v)] = rng.Intn(5) != 0 // a false entry protects nothing
				}
			}
			if rng.Intn(3) == 0 {
				out[""] = true
			}
			return out
		}
		pins, extra := pick(0.1), pick(0.15)
		union := maps.Clone(pins)
		for v, on := range extra {
			union[v] = union[v] || on
		}
		now := time.Now()
		want, err := release.PruneEligible(ctx, x.s, pub, acct, "app0", a.Keep, now, union)
		if err != nil {
			t.Fatal(err)
		}
		pinsOnly, err := release.PruneEligible(ctx, x.s, pub, acct, "app0", a.Keep, now, pins)
		if err != nil {
			t.Fatal(err)
		}
		on := map[string]bool{}
		for v, b := range extra {
			if b {
				on[v] = true
			}
		}
		if got := withoutProtected(pinsOnly, on); !slices.Equal(got, want) {
			t.Fatalf("case %d (%+v, pins %v, extra %v): withoutProtected(%v) = %v, PruneEligible(pins ∪ extra) = %v", i, a, pins, extra, pinsOnly, got, want)
		}
		if len(pinsOnly) == 0 && len(want) != 0 {
			t.Fatalf("case %d: an empty pins-only set grew to %v", i, want)
		}
		if len(want) > 0 {
			nonEmpty++
		}
	}
	if nonEmpty < 10 {
		t.Fatalf("only %d cases had anything to prune", nonEmpty)
	}
	if got := withoutProtected([]string{"v01", "v03", "v02"}, map[string]bool{"v03": true}); !slices.Equal(got, []string{"v01", "v02"}) {
		t.Fatalf("withoutProtected kept the wrong order: %v", got)
	}
	if got := withoutProtected([]string{"v01"}, nil); !slices.Equal(got, []string{"v01"}) {
		t.Fatalf("withoutProtected with no extra = %v", got)
	}
}

// Plan R3-3: app0 has an empty pins-only set, app1 does not, they share a
// host, and the box reports could not all be read. Both refuse today;
// filtered only app1 refuses. The oracle allows app0's line to go and
// refuses the same for app1's.
func TestRetentionRefusalAllowanceSharedHost(t *testing.T) {
	sp := rjSpec([2]string{"app1", "shared.example.com"}, [2]string{"app0", "shared.example.com"}, [2]string{"app0", "h1.example.com"})
	acct := sp.Accounts[0].Sqid
	a, b := rjKey(acct, "app0"), rjKey(acct, "app1")
	plan := rjPlan{
		Apps:    map[string]rjApp{a: {Keep: 20, Versions: 15}, b: {Keep: 20, Versions: 24}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v15", "", ""), rjRow(sp, "app1", "shared.example.com", "v24", "", "")},
		Reports: rjReports(sp, nil),
		Broken:  true,
	}
	off, on, offLogs, onLogs := rjRun(t, sp, plan, nil)
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	if got := refusals(offLogs); !got[a] || !got[b] {
		t.Fatalf("the baseline refused %v, want both apps", got)
	}
	if got := refusals(onLogs); got[a] || !got[b] {
		t.Fatalf("the filtered pass refused %v, want app1 only", got)
	}
	facts := on.PassFacts()
	if !facts.EmptyPrunable[a] || facts.EmptyPrunable[b] {
		t.Fatalf("fixture: empty prunable %v", facts.EmptyPrunable)
	}
	if err := judgediff.DiffLogs(offLogs, onLogs, nil, facts, retentionAllowedLogs); err != nil {
		t.Fatalf("app0's line, empty prunable set, refused: %v", err)
	}
	// The negative: app1's line disappearing is not allowed.
	var withoutB []string
	for _, l := range onLogs.Lines() {
		if m := retentionRefusal.FindStringSubmatch(l); m == nil || m[1] != b {
			withoutB = append(withoutB, l)
		}
	}
	if err := judgediff.DiffLogs(offLogs, judgediff.LogsOf(withoutB...), nil, facts, retentionAllowedLogs); err == nil {
		t.Fatal("app1's refusal disappeared and the oracle allowed it")
	}
	if err := judgediff.DiffLogs(offLogs, onLogs, nil, judgediff.PassFacts{EmptyPrunable: map[string]bool{a: false, b: false}}, retentionAllowedLogs); err == nil {
		t.Fatal("app0's refusal disappeared with a non-empty set and the oracle allowed it")
	}
}

// Plan R2-3: app0 (empty pins-only set) and app1 (prunable) both have a
// record at shared.example.com. It is no failure candidate: the filtered
// pass still reads its slot, for app1, and never app0's other host's.
func TestRetentionSharedHostAcrossApps(t *testing.T) {
	sp := rjSpec([2]string{"app1", "shared.example.com"}, [2]string{"app0", "shared.example.com"}, [2]string{"app0", "h1.example.com"}, [2]string{"app1", "h2.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps:    map[string]rjApp{rjKey(acct, "app0"): {Keep: 20, Versions: 15}, rjKey(acct, "app1"): {Keep: 20, Versions: 24}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v15", "", ""), rjRow(sp, "app1", "shared.example.com", "v24", "", "")},
		Reports: rjReports(sp, nil),
	}
	cov := plan.coverage(sp, true)
	if !maps.Equal(cov.SkippedHosts, map[string]bool{"h1.example.com": true}) {
		t.Fatalf("skipped hosts %v, want h1.example.com only", cov.SkippedHosts)
	}
	wantSkipped := map[string]bool{provision.RecordKey(acct, "app0", "shared.example.com"): true, provision.RecordKey(acct, "app0", "h1.example.com"): true}
	if !maps.Equal(cov.Skipped, wantSkipped) {
		t.Fatalf("skipped keys %v, want %v", cov.Skipped, wantSkipped)
	}
	off, on, _, _ := rjRun(t, sp, plan, map[string]bool{"h1.example.com": true})
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	if !on.slots["shared.example.com"] || on.slots["h1.example.com"] {
		t.Fatalf("the filtered pass read slots %v, want shared.example.com and not h1.example.com", on.slots)
	}
	if !off.slots["h1.example.com"] {
		t.Fatalf("the baseline did not read h1.example.com's slot: %v", off.slots)
	}
	if got := on.manifestDeletes(rjKey(acct, "app1")); !slices.Equal(got, []string{"v01", "v02", "v03", "v04"}) {
		t.Fatalf("app1 deleted %v", got)
	}
}

// retentionDiffOptions keeps the Spec features retention reads: records
// in every lifetime shape, duplicate hosts, undecodable bodies, invalid
// hosts, and more rows on this box than the default, so more apps take a
// turn.
func retentionDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.RouteRow = 0.6
	o.Retired, o.MissingSlot, o.SlotRetired = 0.03, 0.03, 0.03
	o.Journal, o.ReplicaPending = 0, 0
	o.Snapshot, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0
	return o
}

// retentionPlanFor draws a plan for sp, deterministically from its seed:
// most apps with a retention record, version counts on both sides of Keep
// (some inside the bake hold), channel and tag protections, PruneEligible
// failures (a failed releases listing, a channel pointer that does not
// verify, a tag that does not decode), this box's row
// pins, record pins and reported builds on candidate versions, and box
// reports that are complete, omit a host, call a host's build state
// unread, are stale, fail to collect, or cannot all be read.
func retentionPlanFor(sp judgediff.Spec) rjPlan {
	rng := rand.New(rand.NewSource(sp.Seed*7919 + 336))
	plan := rjPlan{Apps: map[string]rjApp{}, Pins: map[string]string{}}
	hostsOf := map[string][]judgediff.RecordSpec{}
	for _, r := range sp.Records {
		k := rjKey(r.Account, r.App)
		hostsOf[k] = append(hostsOf[k], r)
	}
	keys := slices.Sorted(maps.Keys(hostsOf))
	old := func(k string) string {
		a := plan.Apps[k]
		if n := a.Versions - max(a.Keep, a.Recent); n > 0 && rng.Intn(4) != 0 {
			return rjVersion(1 + rng.Intn(n))
		}
		return rjVersion(1 + rng.Intn(max(a.Versions, 1)))
	}
	for _, k := range keys {
		a := rjApp{Versions: 16 + rng.Intn(12)}
		if rng.Intn(10) != 0 {
			a.Keep = 20 + rng.Intn(2)
		}
		if rng.Intn(5) == 0 {
			a.Recent = 1 + rng.Intn(3)
		}
		plan.Apps[k] = a
		if rng.Intn(3) == 0 {
			a.Channel = old(k)
		}
		if rng.Intn(4) == 0 {
			a.Tag = old(k)
		}
		switch rng.Intn(20) {
		case 0:
			a.FailReleases = true
		case 1:
			a.BadChannel = true
		case 2:
			a.BadTag = true
		}
		plan.Apps[k] = a
	}
	seen := map[string]bool{}
	for _, r := range sp.Routes {
		if seen[r.Host] {
			continue
		}
		seen[r.Host] = true
		k := rjKey(r.Account, r.App)
		rt := registry.Route{Host: r.Host, Kind: "instance", App: r.App, Account: r.Account}
		if rng.Intn(2) == 0 {
			rt.Version = old(k)
		}
		if rng.Intn(3) == 0 {
			rt.PrevVersion = old(k)
		}
		if rng.Intn(4) == 0 {
			rt.GoodVersion = old(k)
		}
		plan.Routes = append(plan.Routes, rt)
	}
	for _, r := range sp.Records {
		if r.Body == judgediff.BodyValid && rng.Intn(3) == 0 {
			plan.Pins[r.Key()] = old(rjKey(r.Account, r.App))
		}
	}
	mode := rng.Intn(16) // 0-4 refuse; 3 and 4 refuse every app read
	for i, k := range keys {
		pins := map[string]status.BuildStatePins{}
		for _, r := range hostsOf[k] {
			p := status.BuildStatePins{Account: r.Account, App: r.App, Builds: []string{}, Complete: true}
			if rng.Intn(3) == 0 {
				p.Builds = []string{old(k)}
			}
			pins[r.Host] = p
		}
		plan.Reports = append(plan.Reports, rjReport{Label: fmt.Sprintf("box-%d", i), Age: time.Minute, Pins: pins})
		// One host at most is at fault: settingsProtected names the first
		// fault it meets in a map, so two would log either.
		hosts := slices.Sorted(maps.Keys(pins))
		h := hosts[rng.Intn(len(hosts))]
		switch {
		case mode == 0 && rng.Intn(2) == 0:
			delete(pins, h)
		case mode == 1 && rng.Intn(2) == 0:
			p := pins[h]
			p.Complete = false
			pins[h] = p
		case mode == 2 && rng.Intn(3) == 0:
			// Its only report has been silent for seven hours.
			plan.Reports = append(plan.Reports, rjReport{Label: fmt.Sprintf("box-%d-silent", i), Age: 7 * time.Hour,
				Pins: map[string]status.BuildStatePins{h: pins[h]}})
			delete(pins, h)
		}
	}
	switch mode {
	case 3:
		plan.Broken = true
	case 4:
		plan.Reports = append(plan.Reports, rjReport{Label: "box-failed", Age: time.Minute, Err: "database is locked"})
	}
	return plan
}

// Retention filtered against the baseline (spec §4, plan R1-6, R1-8, R2-3):
// slot failures only on the plan's skipped hosts, outcomes compared whole,
// logs through DiffLogs with retentionAllowedLogs.
func TestRetentionJudgeSelectionDifferential(t *testing.T) {
	var mu sync.Mutex
	var seeds, skipped, failed, readBySkipped, deleted, refusedGone, pruneFailed int
	t.Cleanup(func() {
		t.Logf("%d seeds: %d skipped an app, %d failed a skipped slot the baseline read, %d deleted, %d lost a refusal line, %d had a PruneEligible failure",
			seeds, skipped, readBySkipped, deleted, refusedGone, pruneFailed)
		if seeds > 1 && (skipped < seeds/2 || readBySkipped == 0 || deleted < seeds/2 || refusedGone == 0 || failed == 0 || pruneFailed == 0) {
			t.Errorf("the seeds exercise too little: %d skipped, %d failed, %d failed-and-read, %d deleted, %d refusals gone of %d",
				skipped, failed, readBySkipped, deleted, refusedGone, seeds)
		}
	})
	var lastOff rjOutcome
	judgediff.Run(t, "retention", retentionDiffOptions(), func(t *testing.T, sp judgediff.Spec, filtered bool) (judgediff.Outcome, provision.Coverage) {
		x := newRetentionWorld(t, sp, retentionPlanFor(sp))
		out := x.pass(t, filtered)
		if !filtered {
			lastOff = out
		}
		if filtered && sp.FailSlots != nil {
			mu.Lock()
			seeds++
			if len(out.cov.Skipped) > 0 {
				skipped++
			}
			if len(sp.FailSlots) > 0 {
				failed++
			}
			for h := range sp.FailSlots {
				if lastOff.slots[h] {
					readBySkipped++
					break
				}
			}
			if len(out.deleted) > 0 {
				deleted++
			}
			for k := range out.plan.inPass() {
				if out.plan.Apps[k].pruneFails() {
					pruneFailed++
					break
				}
			}
			for _, r := range sp.Records {
				if out.cov.Skipped[r.Key()] && sp.FailSlots[r.Host] && lastOff.slots[r.Host] {
					refusedGone++
					break
				}
			}
			mu.Unlock()
		}
		return out, out.cov
	})
}

// Plan R3-4, the one bounded exception to the request budget: on a pass
// whose box reports refuse, the filtered pass reads one PruneEligible's
// worth (the release, channel and tag listings, the channel and tag GETs)
// before learning settingsProtected refuses, where today the refusal comes
// first. Those are the only counts above today's.
func TestRequestWitnessRetentionRefusedPass(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps:    map[string]rjApp{rjKey(acct, "app0"): {Keep: 20, Versions: 24, Channel: "v24", Tag: "v03"}},
		Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "v24", "", "")},
		Reports: rjReports(sp, nil),
		Broken:  true,
	}
	off, on, offLogs, onLogs := rjRun(t, sp, plan, nil)
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	if !refusals(offLogs)[rjKey(acct, "app0")] || !refusals(onLogs)[rjKey(acct, "app0")] {
		t.Fatalf("not a refused pass: off %v, on %v", offLogs.Lines(), onLogs.Lines())
	}
	requestwitness.Require(t, "retention refused, baseline", off.counts, map[string]int{
		"GetObject apps":     3, // the retention record, 2 instance records
		"ListObjectsV2 apps": 1, // instances/
		"GetObject slots":    2, // the 2 records' slots
	})
	requestwitness.Require(t, "retention refused, filtered", on.counts, map[string]int{
		"GetObject apps":     5, // + the channel pointer and the tag
		"ListObjectsV2 apps": 4, // + releases/, channels/, tags/
		"GetObject slots":    2,
	})
}

// Apps with prunable versions, one whose record pins every candidate: the
// filtered pass reads no more than the baseline, measured first under
// JudgeAllForced, and lists each app's releases, channels and tags once.
func TestRequestWitnessRetentionPrunable(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"},
		[2]string{"app1", "h3.example.com"}, [2]string{"app2", "h4.example.com"})
	acct := sp.Accounts[0].Sqid
	plan := rjPlan{
		Apps: map[string]rjApp{
			rjKey(acct, "app0"): {Keep: 20, Versions: 23, Channel: "v23", Tag: "v02"},
			rjKey(acct, "app1"): {Keep: 20, Versions: 22},
			rjKey(acct, "app2"): {Keep: 20, Versions: 21}, // one candidate, v01, which the record pins
		},
		Routes: []registry.Route{rjRow(sp, "app0", "h1.example.com", "v23", "", ""), rjRow(sp, "app1", "h3.example.com", "v22", "", ""),
			rjRow(sp, "app2", "h4.example.com", "v21", "", "")},
		Pins:    map[string]string{provision.RecordKey(acct, "app2", "h4.example.com"): "v01"},
		Reports: rjReports(sp, nil),
	}
	off, on, _, _ := rjRun(t, sp, plan, nil)
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	baseline := map[string]int{
		"GetObject apps":     9,  // 3 retention records, 4 instance records, the channel pointer, the tag
		"ListObjectsV2 apps": 16, // each app's instances/, releases/, channels/, tags/; each deleted version's prefix
		"GetObject slots":    4,  // each record's slot
		"DeleteObject apps":  8,  // 4 versions' manifest and artifact (app0 v01 v03, app1 v01 v02)
		"DeleteObject other": 4,  // their promotion markers (releases/<acct>/<app>/promoted/)
	}
	requestwitness.Require(t, "retention prunable, baseline", off.counts, baseline)
	requestwitness.Require(t, "retention prunable, filtered", on.counts, baseline)
	for k, n := range on.counts {
		if n > off.counts[k] {
			t.Errorf("%s: filtered %d above the baseline's %d", k, n, off.counts[k])
		}
	}
	for _, app := range []string{"app0", "app1", "app2"} {
		for _, p := range []string{release.ReleasesPrefix(acct, app), release.ChannelsPrefix(acct, app), release.TagsPrefix(acct, app)} {
			if on.lists[p] != 1 {
				t.Errorf("%s listed %d times, want once", p, on.lists[p])
			}
		}
	}
	if got := on.manifestDeletes(rjKey(acct, "app2")); len(got) != 0 {
		t.Errorf("app2 deleted %v; its record pins v01", got)
	}
	if on.err != nil || off.err != nil {
		t.Fatalf("errors: off %v, on %v", off.err, on.err)
	}
}

// Astra T8 R1 (G2): a PruneEligible failure is no empty prunable set. The
// app's records are still read, and when settingsProtected refuses its
// refusal is the line logged, as today; when it does not, the prune error
// is. Nothing is deleted either way. Logs match exactly, filter off and
// on; request counts are pinned for both runs.
func TestRetentionPruneFailureKeepsRefusal(t *testing.T) {
	sp := rjSpec([2]string{"app0", "h1.example.com"}, [2]string{"app0", "h2.example.com"})
	acct := sp.Accounts[0].Sqid
	k := rjKey(acct, "app0")
	refused := "agent: retention " + k + ": pruning nothing this pass: the box reports could not all be read"
	for _, c := range []struct {
		name    string
		app     rjApp
		broken  bool
		line    string         // the app's one retention line, both runs
		off, on map[string]int // the pass's warm requests
	}{{
		name: "channel does not verify, reports refuse", app: rjApp{Keep: 20, Versions: 24, BadChannel: true}, broken: true, line: refused,
		off: map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 1, "GetObject slots": 2},
		// + the releases and channels listings and the pointer GET
		on: map[string]int{"GetObject apps": 4, "ListObjectsV2 apps": 3, "GetObject slots": 2},
	}, {
		name: "releases listing fails, reports refuse", app: rjApp{Keep: 20, Versions: 24, FailReleases: true}, broken: true, line: refused,
		off: map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 1, "GetObject slots": 2},
		on:  map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 2, "GetObject slots": 2}, // + the failed releases listing
	}, {
		name: "tag does not decode, reports refuse", app: rjApp{Keep: 20, Versions: 12, BadTag: true}, broken: true, line: refused,
		off: map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 1, "GetObject slots": 2},
		on:  map[string]int{"GetObject apps": 4, "ListObjectsV2 apps": 4, "GetObject slots": 2}, // + 3 listings and the tag GET
	}, {
		name: "channel does not verify only", app: rjApp{Keep: 20, Versions: 24, BadChannel: true},
		line: "agent: retention " + k + ": prune: channel broken: ",
		off:  map[string]int{"GetObject apps": 4, "ListObjectsV2 apps": 3, "GetObject slots": 2},
		on:   map[string]int{"GetObject apps": 4, "ListObjectsV2 apps": 3, "GetObject slots": 2},
	}, {
		name: "releases listing fails only", app: rjApp{Keep: 20, Versions: 24, FailReleases: true},
		line: "agent: retention " + k + ": " + errRJList.Error(),
		off:  map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 2, "GetObject slots": 2},
		on:   map[string]int{"GetObject apps": 3, "ListObjectsV2 apps": 2, "GetObject slots": 2},
	}} {
		t.Run(c.name, func(t *testing.T) {
			plan := rjPlan{
				Apps:    map[string]rjApp{k: c.app},
				Routes:  []registry.Route{rjRow(sp, "app0", "h1.example.com", "", "", "")},
				Reports: rjReports(sp, nil),
				Broken:  c.broken,
			}
			off, on, offLogs, onLogs := rjRun(t, sp, plan, nil)
			if err := off.Equal(on); err != nil {
				t.Fatal(err)
			}
			if err := judgediff.DiffLogs(offLogs, onLogs, nil, on.PassFacts(), retentionAllowedLogs); err != nil {
				t.Fatal(err)
			}
			if err := judgediff.DiffLogs(onLogs, offLogs, nil, on.PassFacts(), nil); err != nil {
				t.Fatalf("the baseline logged a line the filtered pass did not: %v", err)
			}
			for name, logs := range map[string]*judgediff.Logs{"baseline": offLogs, "filtered": onLogs} {
				var mine []string
				for _, l := range logs.Lines() {
					if strings.HasPrefix(l, "agent: retention "+k+":") {
						mine = append(mine, l)
					}
				}
				if len(mine) != 1 || !strings.HasPrefix(mine[0], c.line) {
					t.Errorf("%s logged %q, want one line starting %q", name, mine, c.line)
				}
			}
			if len(off.deleted)+len(on.deleted) != 0 {
				t.Errorf("deleted: off %v, on %v", off.deleted, on.deleted)
			}
			requestwitness.Require(t, "baseline", off.counts, c.off)
			requestwitness.Require(t, "filtered", on.counts, c.on)
		})
	}
}
