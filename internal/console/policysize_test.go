package console

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// sizeFx is the console fixture and its account, for the size checks
// called directly. The fixture names no home region, so a record's ""
// matches a box reporting region "".
func sizeFx(t *testing.T) (*consoleFixture, *Account) {
	t.Helper()
	fx := newConsoleFixture(t)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", fx.sqid, err)
	}
	return fx, acct
}

// putSizeReport writes status/boxes/<label>.json generated at at.
func putSizeReport(t *testing.T, s release.Store, label, region string, at time.Time, m *status.BoxMetrics) {
	t.Helper()
	if err := status.WriteBox(context.Background(), s, status.Box{Label: label, Region: region, GeneratedAt: at, Metrics: m}); err != nil {
		t.Fatalf("report %s: %v", label, err)
	}
}

// putSizeEdges writes control/edges/<box>.json serving hosts, with the
// top-level box_mem_total_mib when total is not 0 and the region HA
// headroom's nested mem_total_mib when headroom is not 0.
func putSizeEdges(t *testing.T, s release.Store, box string, total, headroom int64, hosts ...string) {
	t.Helper()
	h := map[string]any{}
	for _, host := range hosts {
		h[host] = map[string]any{}
	}
	f := map[string]any{"v": 1, "box": box, "eip": "192.0.2.1", "hosts": h}
	if total != 0 {
		f["box_mem_total_mib"] = total
	}
	if headroom != 0 {
		f["headroom"] = map[string]any{"mem_total_mib": headroom, "mem_free_mib": 100}
	}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, s, edgesfile.Key(box), body)
}

func sizeRecord(t *testing.T, rel release.Store, sqid, app, host, region string) provision.Record {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: app, Account: sqid,
		Region: region, Channel: "stable", CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if err := provision.CreateRecord(context.Background(), rel, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func mustSize(t *testing.T, name string) cgroup.Size {
	t.Helper()
	sz, ok := cgroup.SizeByName(name)
	if !ok {
		t.Fatalf("no size %s", name)
	}
	return sz
}

// checkSizes runs sizeCapacityCheck for each size and returns the refusal
// of each, nil where it passes.
func checkSizes(t *testing.T, s *Server, acct *Account, recs []provision.Record, names ...string) map[string]*doorRefusal {
	t.Helper()
	out := map[string]*doorRefusal{}
	for _, n := range names {
		_, ref := s.sizeCapacityCheck(context.Background(), acct, recs, mustSize(t, n))
		out[n] = ref
	}
	return out
}

const shopHost = "shop-a.example.com"

// noReports is boxes without the status reports they carry, for comparing.
func noReports(boxes []sizeBox) []sizeBox {
	out := slices.Clone(boxes)
	for i := range out {
		out[i].report = nil
	}
	return out
}

// sizeFleet creates fleet name for account with the given active boxes.
func sizeFleet(t *testing.T, fx *consoleFixture, name, account string, labels ...string) {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if _, err := reg.CreateFleet(registry.Fleet{Name: name, Account: account, Bucket: name + "-data"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range labels {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: name, Label: l, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSizeCapacityRefusesAboveAQuarterOfTheSmallestBox(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	now := time.Now()
	putSizeReport(t, fx.rel, "annie", "", now, nil)
	putSizeEdges(t, fx.rel, "annie", 3884, 0)
	putSizeReport(t, fx.rel, "betty", "", now, nil)
	putSizeEdges(t, fx.rel, "betty", 7820, 0, shopHost)
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	got := checkSizes(t, fx.srv, acct, recs, "xlarge", "large", "standard", "small")
	want := "xlarge is more than a quarter of the memory on annie (3884 MiB). choose a smaller size"
	if r := got["xlarge"]; r == nil || r.Status != http.StatusConflict || r.Msg != want {
		t.Fatalf("xlarge = %+v, want 409 %q", r, want)
	}
	if r := got["large"]; r == nil || r.Status != http.StatusConflict || !strings.Contains(r.Msg, "annie (3884 MiB)") {
		t.Fatalf("large (1024 > 971) = %+v, want 409 naming annie", r)
	}
	if got["standard"] != nil || got["small"] != nil {
		t.Fatalf("standard = %+v, small = %+v, want both to pass", got["standard"], got["small"])
	}
}

// A total is the top-level box_mem_total_mib, else region HA's nested
// headroom total (ruling C3); a box with neither is unknown.
func TestSizeCapacityRefusesAboveStandardWhenATotalIsMissing(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	now := time.Now()
	putSizeReport(t, fx.rel, "annie", "", now, nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	putSizeReport(t, fx.rel, "betty", "", now, nil)
	putSizeEdges(t, fx.rel, "betty", 0, 0) // an older box: neither total
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	got := checkSizes(t, fx.srv, acct, recs, "large", "standard", "small")
	want := "betty does not publish its memory total, so only small and standard can be set. upgrade the box, then try again"
	if r := got["large"]; r == nil || r.Status != http.StatusConflict || r.Msg != want {
		t.Fatalf("large = %+v, want 409 %q", r, want)
	}
	if got["standard"] != nil || got["small"] != nil {
		t.Fatalf("standard = %+v, small = %+v, want both to pass", got["standard"], got["small"])
	}

	putSizeEdges(t, fx.rel, "betty", 0, 16384) // region HA's headroom only
	boxes, complete, err := fx.srv.sizeBoxes(context.Background(), acct, recs)
	if err != nil || !complete {
		t.Fatalf("sizeBoxes = %v, %v", complete, err)
	}
	if want := []sizeBox{{Box: "annie", TotalMiB: 65536}, {Box: "betty", TotalMiB: 16384}}; !reflect.DeepEqual(noReports(boxes), want) {
		t.Fatalf("boxes = %+v, want %+v", boxes, want)
	}
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r != nil {
		t.Fatalf("large with betty's headroom total = %+v, want it to pass", r)
	}
	putSizeEdges(t, fx.rel, "betty", 2048, 16384) // the top-level total wins
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r == nil || !strings.Contains(r.Msg, "betty (2048 MiB)") {
		t.Fatalf("large with betty's top-level 2048 = %+v, want 409 naming betty", r)
	}
}

func TestSizeCapacityRefusesAboveStandardOnAnIncompleteSnapshot(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	putSizeReport(t, fx.rel, "annie", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	putFixtureObject(t, fx.rel, edgesfile.Key("zed"), []byte("{not json"))
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	got := checkSizes(t, fx.srv, acct, recs, "large", "standard")
	want := "could not read every box's memory total, so only small and standard can be set. try again in a minute"
	if r := got["large"]; r == nil || r.Status != http.StatusServiceUnavailable || r.Msg != want {
		t.Fatalf("large = %+v, want 503 %q", r, want)
	}
	if got["standard"] != nil {
		t.Fatalf("standard = %+v, want it to pass", got["standard"])
	}
}

// Astra plan R2-5: a box in the app's region that publishes no edges file
// at all is still a box the app may land on.
func TestSizeCapacityRefusesForAnEligibleBoxWithNoEdgesFile(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	putSizeReport(t, fx.rel, "box-a", "", time.Now(), nil)
	putSizeReport(t, fx.rel, "box-b", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "box-b", 65536, 0)
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	got := checkSizes(t, fx.srv, acct, recs, "large", "standard", "small")
	if r := got["large"]; r == nil || r.Status != http.StatusConflict || !strings.HasPrefix(r.Msg, "box-a does not publish its memory total") {
		t.Fatalf("large = %+v, want 409 naming box-a", r)
	}
	if got["standard"] != nil || got["small"] != nil {
		t.Fatalf("standard = %+v, small = %+v, want both to pass", got["standard"], got["small"])
	}

	putSizeReport(t, fx.rel, "box-a", "", time.Now().Add(-time.Hour), nil) // stale, serving nothing
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r != nil {
		t.Fatalf("large with box-a stale = %+v, want it to pass (box-b: 1024 <= 16384)", r)
	}
}

// Ruling (Task 9 review): with no total in an edges file, a box's own fresh
// status report gives it, so a fleet box (which publishes no edges file)
// can take large when it reports its memory. No report, or a stale one, is
// unknown.
func TestSizeCapacityReadsATotalFromTheBoxsStatusReport(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	sixteen := int64(16) << 30
	fresh := &status.BoxMetrics{MemTotalBytes: &sixteen}
	putSizeReport(t, fx.rel, "annie", "", time.Now(), fresh) // no edges file
	sizeFleet(t, fx, "fx", fx.sqid, "bx-1")
	fleet := release.NewPrefixStore(fx.rel, "fleets/fx/")
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	// bx-1 has no report yet.
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r == nil || r.Status != http.StatusConflict ||
		!strings.HasPrefix(r.Msg, "bx-1 does not publish its memory total") {
		t.Fatalf("large with no report from bx-1 = %+v, want 409 naming bx-1", r)
	}
	putSizeReport(t, fleet, "bx-1", "", time.Now(), fresh)
	boxes, complete, err := fx.srv.sizeBoxes(context.Background(), acct, recs)
	if err != nil || !complete {
		t.Fatalf("sizeBoxes = %v, %v", complete, err)
	}
	if want := []sizeBox{{Box: "annie", TotalMiB: 16384}, {Box: "bx-1", TotalMiB: 16384, fleet: "fx"}}; !reflect.DeepEqual(noReports(boxes), want) {
		t.Fatalf("boxes = %+v, want %+v", boxes, want)
	}
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r != nil {
		t.Fatalf("large with bx-1 reporting 16 GiB = %+v, want it to pass", r)
	}
	putSizeReport(t, fleet, "bx-1", "", time.Now().Add(-time.Hour), fresh)
	if r := checkSizes(t, fx.srv, acct, recs, "large")["large"]; r == nil || r.Status != http.StatusConflict ||
		!strings.HasPrefix(r.Msg, "bx-1 does not publish its memory total") {
		t.Fatalf("large with bx-1's report stale = %+v, want 409 naming bx-1", r)
	}
}

func TestSizeBoxesComeFromTheListingsNotTheEdgesFiles(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	now := time.Now()
	putSizeReport(t, fx.rel, "annie", "", now, nil) // the app's region
	putSizeEdges(t, fx.rel, "annie", 3884, 0)
	putSizeReport(t, fx.rel, "ivy", "ie", now, nil) // another region, serving nothing
	putSizeEdges(t, fx.rel, "ivy", 3884, 0)
	putSizeReport(t, fx.rel, "iris", "ie", now.Add(-time.Hour), nil) // stale, but serving the host
	putSizeEdges(t, fx.rel, "iris", 7820, 0, shopHost)
	putSizeEdges(t, fx.rel, "ghost", 1024, 0, shopHost) // an edges file with no box listing
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.Repeat("a", 64)
	for _, f := range []registry.Fleet{{Name: "fx", Account: fx.sqid, Bucket: "fx-data"}, {Name: "fy", Account: "zzz", Bucket: "fy-data"}} {
		if _, err := reg.CreateFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []registry.FleetBox{{Fleet: "fx", Label: "bx-1", TokenHash: tok}, {Fleet: "fx", Label: "bx-2", TokenHash: tok},
		{Fleet: "fy", Label: "by-1", TokenHash: tok}} {
		if err := reg.AddFleetBox(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetBoxStatus("fx", "bx-2", "detached"); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	boxes, complete, err := fx.srv.sizeBoxes(context.Background(), acct, recs)
	if err != nil || !complete {
		t.Fatalf("sizeBoxes = %v, %v", complete, err)
	}
	want := []sizeBox{{Box: "annie", TotalMiB: 3884}, {Box: "bx-1", fleet: "fx"}, {Box: "iris", Region: "ie", TotalMiB: 7820}}
	if !reflect.DeepEqual(noReports(boxes), want) {
		t.Fatalf("boxes = %+v, want %+v", boxes, want)
	}

	// With no records (an app default before any instance), every
	// non-stale platform box and the account's active fleet boxes.
	boxes, complete, err = fx.srv.sizeBoxes(context.Background(), acct, nil)
	if err != nil || !complete {
		t.Fatalf("sizeBoxes with no records = %v, %v", complete, err)
	}
	want = []sizeBox{{Box: "annie", TotalMiB: 3884}, {Box: "bx-1", fleet: "fx"}, {Box: "ivy", Region: "ie", TotalMiB: 3884}}
	if !reflect.DeepEqual(noReports(boxes), want) {
		t.Fatalf("boxes with no records = %+v, want %+v", boxes, want)
	}
}

func TestSizeCapacityRefusesAboveStandardWhenTheBoxListingIsIncomplete(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	putSizeReport(t, fx.rel, "annie", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	putFixtureObject(t, fx.rel, "status/boxes/zed.json", []byte("{not json"))
	recs := []provision.Record{sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")}

	if _, complete, _ := fx.srv.sizeBoxes(context.Background(), acct, recs); complete {
		t.Fatal("sizeBoxes says complete with an unreadable status report")
	}
	got := checkSizes(t, fx.srv, acct, recs, "large", "standard")
	if r := got["large"]; r == nil || r.Status != http.StatusServiceUnavailable || !strings.HasPrefix(r.Msg, "could not read every box's memory total") {
		t.Fatalf("large = %+v, want 503 (string 3)", r)
	}
	if got["standard"] != nil {
		t.Fatalf("standard = %+v, want it to pass", got["standard"])
	}
}

func TestSizeCommittedReportsEachBox(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	committed, total, avail := int64(2304), int64(3884)<<20, int64(1200)<<20
	putSizeReport(t, fx.rel, "annie", "", time.Now(), &status.BoxMetrics{SizeCommittedMiB: &committed, MemTotalBytes: &total, MemAvailBytes: &avail})
	putSizeReport(t, fx.rel, "betty", "", time.Now(), &status.BoxMetrics{MemTotalBytes: &total, MemAvailBytes: &avail}) // an older box
	// A fleet box's report lives under its fleet's prefix.
	sizeFleet(t, fx, "fx", fx.sqid, "bx-1", "bx-2")
	fc, ft, fa := int64(1024), int64(16384)<<20, int64(9000)<<20
	putSizeReport(t, release.NewPrefixStore(fx.rel, "fleets/fx/"), "bx-1", "", time.Now(),
		&status.BoxMetrics{SizeCommittedMiB: &fc, MemTotalBytes: &ft, MemAvailBytes: &fa})

	boxes, complete, err := fx.srv.sizeBoxes(context.Background(), acct, nil)
	if err != nil || !complete {
		t.Fatalf("sizeBoxes = %v, %v", complete, err)
	}
	got := sizeCommitted(boxes)
	want := []sizeCommittedBox{{Box: "annie", CommittedMiB: 2304, TotalMiB: 3884, FreeMiB: 1200},
		{Box: "bx-1", CommittedMiB: 1024, TotalMiB: 16384, FreeMiB: 9000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("committed = %+v, want %+v", got, want)
	}
}

// Through plan 1's door: a refused size writes no audit event, no policy
// object and no row; a size that passes answers with each box's committed
// figure.
func TestPolicyDoorRefusesAnOversizeBeforeTheAuditWrite(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-oversize")
	committed, total, avail := int64(512), int64(3884)<<20, int64(1200)<<20
	putSizeReport(t, fx.rel, "annie", "", time.Now(), &status.BoxMetrics{SizeCommittedMiB: &committed, MemTotalBytes: &total, MemAvailBytes: &avail})
	putSizeEdges(t, fx.rel, "annie", 3884, 0, shopHost)
	sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")
	before := fx.serial(t)

	for _, body := range []string{`{"size":{"host":"shop-a.example.com","value":"xlarge"}}`, `{"default_size":"large"}`} {
		st, _, out := fx.put(t, "shop", body, policyCreate)
		if st != http.StatusConflict || !strings.Contains(errorOf(t, out), "the memory on annie (3884 MiB)") {
			t.Fatalf("%s = %d %s, want 409 naming annie", body, st, out)
		}
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("a refused size recorded events: %+v", evs)
	}
	if row := fx.row(t, "shop"); row.Revision != 0 {
		t.Fatalf("a refused size recorded a row: %+v", row)
	}
	if got := fx.serial(t); got != before {
		t.Fatalf("serial %d, want %d", got, before)
	}

	st, _, out := policyReq(t, fx.consoleFixture, http.MethodPut, "shop", fx.owner, `{"size":{"host":"shop-a.example.com","value":"standard"}}`, policyCreate)
	if st != http.StatusOK || !strings.Contains(out, `"committed":[{"box":"annie","committed_mib":512,"total_mib":3884,"free_mib":1200}]`) {
		t.Fatalf("standard = %d %s, want 200 with annie's committed figure", st, out)
	}
}

// The request budget (spec §3a, ruling 11): the size check reads boxes and
// edges files only on a PUT that changes a size. An egress-only change and
// a re-send of the size in force read neither.
func TestPolicySizeCheckReadsOnlyOnASizeChange(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-size-budget")
	putSizeReport(t, fx.rel, "annie", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	cs := newEdgesCountingStore(fx.srv.cfg.Releases)
	fx.srv.cfg.Releases = cs

	r := fx.mustPut(t, "shop", `{"egress_allow":[]}`, policyCreate)
	if l, le, g := cs.requests(); l+le+g != 0 {
		t.Fatalf("an egress-only change made %d lists, %d ETag lists and %d gets of edges or status, want none", l, le, g)
	}
	r = fx.mustPut(t, "shop", `{"default_size":"large"}`, policyIfMatch(r.ETag))
	if l, _, g := cs.requests(); l == 0 || g == 0 {
		t.Fatalf("a size change made %d lists and %d gets of edges or status, want the size check's reads", l, g)
	}
	for _, body := range []string{`{"default_size":"large"}`, `{"egress_allow":[],"default_size":"large"}`, `{"default_size":""}`} {
		r = fx.mustPut(t, "shop", body, policyIfMatch(r.ETag))
		if l, le, g := cs.requests(); l+le+g != 0 {
			t.Fatalf("%s made %d lists, %d ETag lists and %d gets of edges or status, want none", body, l, le, g)
		}
	}

	// The per-host override: setting one reads; re-sending it, and
	// removing it with value default, read nothing.
	sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")
	cs.requests()
	r = fx.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"large"}}`, policyIfMatch(r.ETag))
	if l, _, g := cs.requests(); l == 0 || g == 0 {
		t.Fatalf("an override made %d lists and %d gets of edges or status, want the size check's reads", l, g)
	}
	for _, body := range []string{`{"size":{"host":"shop-a.example.com","value":"large"}}`, `{"size":{"host":"SHOP-A.example.com","value":"large"}}`,
		`{"size":{"host":"shop-a.example.com","value":"default"}}`, `{"size":{"host":"shop-a.example.com","value":"default"}}`} {
		r = fx.mustPut(t, "shop", body, policyIfMatch(r.ETag))
		if l, le, g := cs.requests(); l+le+g != 0 {
			t.Fatalf("%s made %d lists, %d ETag lists and %d gets of edges or status, want none", body, l, le, g)
		}
	}
}
