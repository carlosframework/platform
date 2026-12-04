package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// rootfsHostRows are the rows each host reader is asked about: a binary
// instance asleep and awake, a hibernating binary sidecar with a socket and
// database (the shape no reader may newly take), a resident rootfs
// instance and an unknown runtime (fixed and inert: the activator's).
func rootfsHostRows() map[string]registry.Route {
	row := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready",
			Socket: "/run/carlos/instances/" + host + "/app.sock", DBPath: "/data/instances/" + host + "/" + host + ".db"}
	}
	asleep := row("asleep.example.com")
	asleep.Hibernate = true
	resident := row("shop.example.com")
	resident.Runtime = registry.RuntimeRootfsV1
	unknown := row("later.example.com")
	unknown.Runtime = "rootfs-v9"
	sidecar := row("jobs.example.com")
	sidecar.Kind, sidecar.Hibernate = "sidecar", true
	return map[string]registry.Route{
		"binary hibernating":  asleep,
		"binary awake":        row("awake.example.com"),
		"hibernating sidecar": sidecar,
		"resident rootfs":     resident,
		"unknown runtime":     unknown,
	}
}

// TestSocketAdvisoryLeavesOwnedResident: a resident's live socket, owned by
// the activator, is not a stray; not owned, it is, and the line logged is
// the activator-managed one, never the "set hibernate=1" advice it could
// not take. A binary awake row warns with that advice whoever owns it, and
// a hibernating sidecar with a socket is out of the advisory's scope, both
// as on main.
func TestSocketAdvisoryLeavesOwnedResident(t *testing.T) {
	t.Parallel()
	const strayLine = "is activator-managed (hibernate=1) but its socket"
	const flagLine = "set hibernate=1 once the app speaks the activation contract"
	for name, c := range map[string]struct {
		ownedWarns, unownedWarns bool
		line                     string
	}{
		"binary hibernating":  {false, true, strayLine},
		"binary awake":        {true, true, flagLine},
		"hibernating sidecar": {false, false, ""},
		"resident rootfs":     {false, true, strayLine},
		"unknown runtime":     {false, true, strayLine},
	} {
		rt := rootfsHostRows()[name]
		serving := func(string) bool { return true }
		for owned, want := range map[bool]bool{true: c.ownedWarns, false: c.unownedWarns} {
			got := warnExternalSockets([]registry.Route{rt}, serving, func(string) bool { return owned })
			if (len(got) == 1) != want {
				t.Errorf("%s, owned %v: warned %v, want %v", name, owned, len(got) == 1, want)
			}
		}
		if c.line != "" {
			if got := socketAdvice(rt); !strings.Contains(got, c.line) {
				t.Errorf("%s: advice %q, want the line containing %q", name, got, c.line)
			}
		}
	}

	// With generations on, a resident's canonical path is the activator's
	// symlink to its current generation, and is not probed as a stray.
	dir := t.TempDir()
	routes := []registry.Route{}
	links := map[string]string{}
	for name, rt := range rootfsHostRows() {
		rt.Socket = filepath.Join(dir, rt.Host+".sock")
		cur := filepath.Join(dir, rt.Host+".1.sock")
		if err := os.Symlink(cur, rt.Socket); err != nil {
			t.Fatal(err)
		}
		links[name] = rt.Socket
		routes = append(routes, rt)
	}
	appSocket := func(host string) (string, bool) { return filepath.Join(dir, host+".1.sock"), true }
	probe := advisorySocketServing(routes, appSocket, func(string) bool { return true })
	for name, want := range map[string]bool{
		"binary hibernating":  false,
		"binary awake":        true,
		"hibernating sidecar": true,
		"resident rootfs":     false,
		"unknown runtime":     false,
	} {
		if got := probe(links[name]); got != want {
			t.Errorf("advisorySocketServing(%s) = %v, want %v", name, got, want)
		}
	}
}

// TestCurrentSocketProbeFollowsResident: with generations on, the status
// probe asks about a resident's current generation, as it does for a
// hibernating binary instance; a binary awake row and a sidecar are probed
// at their own socket, as on main.
func TestCurrentSocketProbeFollowsResident(t *testing.T) {
	t.Parallel()
	rows := rootfsHostRows()
	var routes []registry.Route
	for _, rt := range rows {
		routes = append(routes, rt)
	}
	gen := func(host string) string { return "/run/carlos/g/" + host + ".4.sock" }
	appSocket := func(host string) (string, bool) { return gen(host), true }
	var asked string
	probe := currentSocketProbe(routes, appSocket, func(sock string) *bool {
		asked = sock
		v := true
		return &v
	})
	for name, followsGen := range map[string]bool{
		"binary hibernating":  true,
		"binary awake":        false,
		"hibernating sidecar": false,
		"resident rootfs":     true,
		"unknown runtime":     true,
	} {
		rt := rows[name]
		probe(rt.Socket)
		want := rt.Socket
		if followsGen {
			want = gen(rt.Host)
		}
		if asked != want {
			t.Errorf("%s: probed %s, want %s", name, asked, want)
		}
	}
}

// TestScheduledTicksFollowResidentGenerations: with generations on, a
// resident's ticks go through its current generation, as a hibernating
// binary instance's do. Not parallel: genDeliveryFixture sets the
// activator's generations switch.
func TestScheduledTicksFollowResidentGenerations(t *testing.T) {
	svc, _, _ := genDeliveryFixture(t, true)
	d := &activatorDeliverer{svc: svc}
	for name, want := range map[string]bool{
		"binary hibernating":  true,
		"binary awake":        false,
		"hibernating sidecar": false,
		"resident rootfs":     true,
		"unknown runtime":     true,
	} {
		if got := d.managedByGenerations(rootfsHostRows()[name]); got != want {
			t.Errorf("managedByGenerations(%s) = %v, want %v", name, got, want)
		}
	}
}

// deleteRecorder is a directory store that records every key deleted
// through it. It embeds the DirStore itself, not release.Store, so its
// optional interfaces (ModLister, which pruning needs to rank versions)
// still answer.
type deleteRecorder struct {
	*release.DirStore
	mu      sync.Mutex
	deleted []string
}

func (d *deleteRecorder) Delete(ctx context.Context, key string) error {
	d.mu.Lock()
	d.deleted = append(d.deleted, key)
	d.mu.Unlock()
	return d.DirStore.Delete(ctx, key)
}

func residentRecord(host string) provision.Record {
	no := false
	return provision.Record{Schema: 1, Host: host, App: "km", Account: "bab", Channel: "stable",
		Runtime: provision.RuntimeRootfsV1, Hibernate: &no}
}

// TestRetentionRefusesWithoutAResidentReport [Astra R3 2]: a resident
// rootfs record keeps a build state like a hibernating one, so retention
// needs a fresh, complete report naming it. Absent, older than
// buildStateReportMaxAge, or not Complete, settingsProtected refuses, and
// retentionPass deletes nothing. A binary always-on record and a unit
// record are still not required, as on main.
func TestRetentionRefusesWithoutAResidentReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const host = "r.example.com"
	s := recordsStore(t, residentRecord(host))
	fresh := now0.Add(-time.Minute)
	stale := now0.Add(-buildStateReportMaxAge - time.Minute)
	incomplete := kmPins("v1")
	incomplete.Complete = false
	for name, boxes := range map[string][]status.Box{
		"absent":     {report("uk-1", fresh, map[string]status.BuildStatePins{})},
		"stale":      {report("uk-1", stale, map[string]status.BuildStatePins{host: kmPins("v1")})},
		"incomplete": {report("uk-1", fresh, map[string]status.BuildStatePins{host: incomplete})},
	} {
		if _, err := settingsProtected(ctx, s, boxes, true, now0, "bab", "km"); err == nil {
			t.Errorf("%s report: settingsProtected = nil error, want a refusal", name)
		}
	}
	got, err := settingsProtected(ctx, s, []status.Box{report("uk-1", fresh, map[string]status.BuildStatePins{host: kmPins("v1")})}, true, now0, "bab", "km")
	if err != nil || !got["v1"] {
		t.Errorf("a fresh, complete report: %v, %v; want v1 protected", got, err)
	}

	no := false
	notRequired := recordsStore(t,
		provision.Record{Schema: 1, Host: "a.example.com", App: "km", Account: "bab", Channel: "stable", Hibernate: &no},
		provision.Record{Schema: 1, Host: "u.example.com", App: "km", Account: "bab", Channel: "stable", Unit: "carlos-app@u"})
	if _, err := settingsProtected(ctx, notRequired, nil, true, now0, "bab", "km"); err != nil {
		t.Errorf("a binary always-on and a unit record with no report: %v, want no refusal (as on main)", err)
	}

	// Through the pass: an eligible build named only by the resident's
	// build state, whose report is absent. Nothing is deleted.
	retentionPassWaitsForReport(t, host, registry.RuntimeRootfsV1, func(ds *release.DirStore) {
		if err := provision.CreateRecord(ctx, ds, residentRecord(host)); err != nil {
			t.Fatal(err)
		}
	})
}

// unknownRuntimeRecord is a record a newer console wrote: a runtime this
// binary does not know, awake. CreateRecord refuses it (ValidateShape), so
// it goes into the store as the newer console would have put it.
func unknownRuntimeRecord(t *testing.T, s release.Store, host string) {
	t.Helper()
	raw := `{"schema":1,"host":"` + host + `","app":"km","account":"bab","channel":"stable","runtime":"rootfs-v9","hibernate":false}`
	if _, err := s.Put(context.Background(), provision.RecordKey("bab", "km", host), []byte(raw), ""); err != nil {
		t.Fatal(err)
	}
}

// TestRetentionRefusesWithoutAnUnknownRuntimeReport (controller ruling,
// task 5 fix round 1): every record with a runtime needs a fresh, complete
// report, a runtime this binary does not know included, whatever its
// hibernation. A rootfs-v9 record with hibernate=0 and no report makes
// settingsProtected refuse, and the pass deletes nothing.
func TestRetentionRefusesWithoutAnUnknownRuntimeReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const host = "later.example.com"
	s := release.NewDirStore(t.TempDir())
	unknownRuntimeRecord(t, s, host)
	recs, err := appRecords(ctx, s, "bab", "km")
	if err != nil || len(recs) != 1 || recs[0].Runtime != "rootfs-v9" || recs[0].HibernateOrDefault() {
		t.Fatalf("the newer console's record reads as %+v, %v; want one awake rootfs-v9 record", recs, err)
	}
	if _, err := settingsProtected(ctx, s, []status.Box{report("uk-1", now0.Add(-time.Minute), map[string]status.BuildStatePins{})}, true, now0, "bab", "km"); err == nil {
		t.Error("settingsProtected with no report naming an awake rootfs-v9 record = nil error, want a refusal")
	}
	retentionPassWaitsForReport(t, host, "rootfs-v9", func(ds *release.DirStore) { unknownRuntimeRecord(t, ds, host) })
}

// retentionPassWaitsForReport runs retentionPass over an app whose one
// record (put) names host, with v01..v05 eligible under keep-20 unless
// host's build state names them. With no report naming host, nothing is
// deleted; with a fresh, complete one naming v03, v01 goes and v03 stays,
// so the zero is the refusal and nothing else.
func retentionPassWaitsForReport(t *testing.T, host, runtime string, put func(*release.DirStore)) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	ds := release.NewDirStore(dir)
	put(ds)
	base := time.Now().Add(-30 * 24 * time.Hour)
	vname := func(i int) string { return "v" + string(rune('0'+i/10)) + string(rune('0'+i%10)) }
	for i := 1; i <= 25; i++ {
		stampKey(t, ds, dir, release.ManifestKey("bab", "km", vname(i)), base.Add(time.Duration(i)*time.Hour))
		stampKey(t, ds, dir, release.ArtifactKey("bab", "km", vname(i), "linux-arm64"), base.Add(time.Duration(i)*time.Hour))
	}
	_, pub := retentionKeys(t)
	// keep-20 protects v06..v25; the row pins v25.
	if err := release.SetRetention(ctx, ds, "bab", "km", 20, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "km", Account: "bab", Status: "ready",
		Runtime: runtime, Version: "v25", Socket: provision.NestedSocket(host), DBPath: provision.NestedDBPath(dir, host)}); err != nil {
		t.Fatal(err)
	}
	rec := &deleteRecorder{DirStore: ds}
	if err := retentionPass(ctx, rec, &boxReports{status: release.NewDirStore(t.TempDir())}, pub, reg); err != nil {
		t.Fatal(err)
	}
	for _, k := range rec.deleted {
		if strings.Contains(k, "/releases/") {
			t.Errorf("%s: retention deleted %s with the report absent", runtime, k)
		}
	}
	for _, v := range []string{"v01", "v02", "v03", "v04", "v05"} {
		if _, _, err := ds.Get(ctx, release.ManifestKey("bab", "km", v)); err != nil {
			t.Errorf("%s: %s pruned with the report absent: %v", runtime, v, err)
		}
	}

	local := func() (map[string]status.BuildStatePins, error) {
		return map[string]status.BuildStatePins{host: kmPins("v03")}, nil
	}
	if err := retentionPass(ctx, rec, &boxReports{local: local}, pub, reg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ds.Get(ctx, release.ManifestKey("bab", "km", "v01")); err == nil {
		t.Errorf("%s: v01 kept with a fresh, complete report: the control pruned nothing", runtime)
	}
	if _, _, err := ds.Get(ctx, release.ManifestKey("bab", "km", "v03")); err != nil {
		t.Errorf("%s: v03, named by the build state, was pruned: %v", runtime, err)
	}
}

// TestResidentSettingsRefsWaitForBuildState [pf 1.13]: a held resident's
// settings refs are incomplete while its build state is unread, so the
// staged-version sweep deletes nothing before keepsBuildState's read could
// name its last_executed. release.BuildStateKept and keepsBuildState agree
// on every instance row.
func TestResidentSettingsRefsWaitForBuildState(t *testing.T) {
	t.Parallel()
	held := release.UpdateSettings{Updates: release.UpdatesManual, Channel: "stable", Pin: "v1"}.Column()
	for name, rt := range rootfsHostRows() {
		if rt.Kind == "instance" {
			if kept, keeps := release.BuildStateKept(rt), keepsBuildState(rt, false); kept != keeps {
				t.Errorf("%s: release.BuildStateKept = %v, keepsBuildState = %v; want them equal", name, kept, keeps)
			}
		}
	}
	resident := rootfsHostRows()["resident rootfs"]
	resident.UpdateSettings = held
	if _, err := settingsPins([]registry.Route{resident}); err == nil {
		t.Error("settingsPins(held resident, build state unread) = nil error, want incomplete: the sweep would read its refs as complete")
	}
	resident.BuildState = release.BuildStateCopy{Known: true, State: &release.BuildState{Schema: 1, Host: resident.Host, LastExecuted: "v0"}}.Column()
	pins, err := settingsPins([]registry.Route{resident})
	if err != nil || !pins["v0"] || !pins["v1"] {
		t.Errorf("settingsPins(held resident, build state read) = %v, %v; want v0 and v1", pins, err)
	}
	awake := rootfsHostRows()["binary awake"]
	awake.UpdateSettings = held
	if _, err := settingsPins([]registry.Route{awake}); err != nil {
		t.Errorf("settingsPins(held binary awake row) = %v, want nil as on main (the agent never refreshes it)", err)
	}
}

// TestLayoutLegIsQuietAboutKeptRootfsRows: the layout pass says kept for
// every rootfs row on every pass; the leg neither logs it nor retries for
// it, as for unchanged. Not parallel: it captures the log.
func TestLayoutLegIsQuietAboutKeptRootfsRows(t *testing.T) {
	buf := captureLogBuffer(t)
	if logLayoutResults([]layout.Result{{Host: "shop.example.com", Outcome: "kept", Reason: "rootfs instances are always nested"}}) {
		t.Error("a kept rootfs row asked the leg to run again")
	}
	if buf.Len() != 0 {
		t.Errorf("a kept rootfs row was logged: %q", buf.String())
	}
}

// TestMintEvidenceIgnoresRootfsRows (task 5 fix round 1): with no intent,
// the nested default and a build below the floor, a mint is deferred
// unless a binary managed row already sits at the nested paths. A
// resident or an unknown runtime there is no such proof: rootfs rows are
// nested by construction. Not parallel: it sets env and the layout globals.
func TestMintEvidenceIgnoresRootfsRows(t *testing.T) {
	resetLayoutGlobals(t)
	t.Setenv(layoutDefaultEnv, "")
	prev := layoutBuild
	t.Cleanup(func() { layoutBuild = prev })
	layoutBuild = func() string { return "v0.24.2" }
	t.Setenv("CARLOS_DATA_DIR", "/data")
	// Below the floor: the one case the mint still asks the registry for
	// a nested sibling (any other box mints nested whatever the gate says,
	// TestStartupAndMintReadTheDefault).
	layoutDefaultGate.Store(nil)
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	nested := func(host, runtime string, hib bool) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Runtime: runtime, Hibernate: hib,
			Socket: provision.NestedSocket(host), DBPath: provision.NestedDBPath("/data", host)}
	}
	for name, c := range map[string]struct {
		rt   registry.Route
		want string
	}{
		"resident rootfs":            {nested("shop.example.com", registry.RuntimeRootfsV1, false), ""},
		"hibernating rootfs":         {nested("shop.example.com", registry.RuntimeRootfsV1, true), ""},
		"unknown runtime":            {nested("later.example.com", "rootfs-v9", false), ""},
		"binary hibernating, nested": {nested("a.example.com", "", true), release.LayoutModeNested},
	} {
		rows := func() ([]registry.Route, error) { return []registry.Route{c.rt}, nil }
		mode, err := mintLayoutIntentWith(ctx, s, rows)
		if c.want == "" && err == nil {
			t.Errorf("mint, below the floor, only %s as evidence = %q; want a deferral", name, mode)
		}
		if c.want != "" && (err != nil || mode != c.want) {
			t.Errorf("mint, below the floor, only %s as evidence = %q, %v; want %q", name, mode, err, c.want)
		}
	}
}
