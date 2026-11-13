package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The operator view's data (member backups slice 2b, Task 6).

// fbFx is a console over a counted DirStore (vrFx) with the home region
// named "ie" and its own region the home (""), as the flagship's is.
type fbFx struct {
	*vrFx
	srv *Server
	r   *verifyReader
}

func newFBFx(t *testing.T) *fbFx {
	t.Helper()
	f := newVRFx(t, false)
	return &fbFx{vrFx: f, srv: &Server{cfg: Config{Releases: f.st, HomeRegion: "ie"}}}
}

// record writes an instance record of app shop in the ops account, a
// sleeping exec instance unless rec says otherwise, and returns it as
// written.
func (f *fbFx) record(rec provision.Record) provision.Record {
	f.t.Helper()
	rec.Account, rec.App = release.OpsAccount, "shop"
	if rec.Hibernate == nil {
		yes := true
		rec.Hibernate = &yes
	}
	body, err := json.Marshal(rec)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.raw.Put(f.ctx, provision.RecordKey(rec.Account, rec.App, rec.Host), body, ""); err != nil {
		f.t.Fatal(err)
	}
	return rec
}

// verdict is a decided (or unverified) verdict for rec's identity, reached
// at at, restored from prefix.
func (f *fbFx) verdict(rec provision.Record, result string, at time.Time) dbverify.Verdict {
	f.t.Helper()
	id, ok := verifyIdentityOf(rec)
	if !ok {
		f.t.Fatalf("no identity for %+v", rec)
	}
	return dbverify.Verdict{Result: result, Identity: id, BracketOpenedAt: at.Add(-time.Minute), VerifiedAt: at}
}

// statusBox writes ref's status object: generated and modified age before
// the clock, naming region, with hib sleeping instances.
func (f *fbFx) statusBox(ref, region string, hib int, age time.Duration) {
	f.t.Helper()
	at := f.clk.now().Add(-age)
	b := status.Box{GeneratedAt: at, Label: ref, Name: "name-" + ref, Region: region, Routes: status.RouteCounts{Hibernating: hib}}
	body, err := json.Marshal(b)
	if err != nil {
		f.t.Fatal(err)
	}
	key := "status/boxes/" + ref + ".json"
	if _, err := f.raw.Put(f.ctx, key, body, ""); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(f.root, filepath.FromSlash(key)), at, at); err != nil {
		f.t.Fatal(err)
	}
}

// load starts a reader over the store and publishes it to the server.
func (f *fbFx) load() *verifyReader {
	f.t.Helper()
	r := newVerifyReader(f.st, nil, f.clk.now)
	f.start(r)
	f.srv.verify.Store(r)
	f.r = r
	return r
}

func (f *fbFx) view() fleetBackupsView {
	f.t.Helper()
	v, err := f.srv.fleetBackups(f.ctx, f.clk.now())
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// fbRegion is v's entry for code, failing when there is none.
func fbRegion(t *testing.T, v fleetBackupsView, code string) fleetBackupsRegion {
	t.Helper()
	for _, r := range v.Regions {
		if r.Region == code {
			return r
		}
	}
	t.Fatalf("no region %q in %+v", code, v.Regions)
	return fleetBackupsRegion{}
}

func fbCodes(v fleetBackupsView) []string {
	var out []string
	for _, r := range v.Regions {
		out = append(out, r.Region)
	}
	return out
}

func fbQuiet(r fleetBackupsRegion) []string {
	var out []string
	for _, b := range r.QuietBoxes {
		out = append(out, b.Box)
	}
	return out
}

func fbHost(name string) string { return name + ".go.tito.io" }

// TestFleetBackupsCountsPerRegion: per region, the classes and their
// reasons, and over replicated instances the accepted tests: a pass from 3
// days ago counts as passed in 7 days, one from 9 days ago only in the
// oldest test, a failure as failed, an unverified verdict and none as
// never tested. The home region ("" on records, verdicts and the
// console's config) is matched (R2-1). The JSON has no not-reached key.
func TestFleetBackupsCountsPerRegion(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	no := false
	pass3 := f.record(provision.Record{Host: fbHost("pass3")})
	pass9 := f.record(provision.Record{Host: fbHost("pass9")})
	failed := f.record(provision.Record{Host: fbHost("failed")})
	unver := f.record(provision.Record{Host: fbHost("unver")})
	f.record(provision.Record{Host: fbHost("none")})
	f.record(provision.Record{Host: fbHost("svc"), Kind: "service"})
	f.record(provision.Record{Host: fbHost("own"), Addr: "10.0.0.1:8080"})
	f.record(provision.Record{Host: fbHost("awake"), Hibernate: &no})
	f.record(provision.Record{Host: fbHost("demo"), Demo: &demo.Descriptor{}})
	f.record(provision.Record{Host: fbHost("pooled"), Pool: "shared"})
	f.record(provision.Record{Host: fbHost("retired"), Retired: true})
	ukPass := f.record(provision.Record{Host: fbHost("ukpass"), Region: "uk"})
	f.record(provision.Record{Host: fbHost("uknone"), Region: "uk"})
	f.record(provision.Record{Host: fbHost("ukpool"), Region: "uk", Pool: "shared"})
	f.record(provision.Record{Host: fbHost("fleet"), Region: "fleet/acme"})

	f.publish("box-home", now,
		f.verdict(pass3, dbverify.ResultPassed, now.Add(-3*24*time.Hour)),
		f.verdict(pass9, dbverify.ResultPassed, now.Add(-9*24*time.Hour)),
		f.verdict(failed, dbverify.ResultFailed, now.Add(-time.Hour)),
		f.verdict(unver, dbverify.ResultUnverified, now.Add(-time.Hour)))
	f.publish("box-uk", now, f.verdict(ukPass, dbverify.ResultPassed, now.Add(-24*time.Hour)))
	f.load()

	v := f.view()
	if !v.Loaded || !v.Complete || v.NoRecords || !v.GeneratedAt.Equal(now) {
		t.Fatalf("view loaded %v complete %v at %s, want loaded and complete at %s", v.Loaded, v.Complete, v.GeneratedAt, now)
	}
	if got := fbCodes(v); !slices.Equal(got, []string{"", "fleet/acme", "uk"}) {
		t.Fatalf("regions %q, want the home first, then by code", got)
	}
	home := fbRegion(t, v, "")
	if home.Label != "ie" {
		t.Fatalf("home label %q, want the home's name", home.Label)
	}
	wantClasses := fleetBackupsClasses{
		Replicated: 5,
		NoCopy:     map[string]int{backupReasonNotInstance: 1, backupReasonOwnAddress: 1, backupReasonNoSleep: 1, backupReasonDemo: 1},
		NotShown:   map[string]int{backupReasonPooled: 1},
	}
	if fmt.Sprint(home.Classes) != fmt.Sprint(wantClasses) {
		t.Fatalf("home classes %+v, want %+v", home.Classes, wantClasses)
	}
	oldest := now.Add(-9 * 24 * time.Hour)
	if got := home.Tests; got.PassedWeek != 1 || got.Failed != 1 || got.NeverTested != 2 || got.OldestAt == nil || !got.OldestAt.Equal(oldest) {
		t.Fatalf("home tests %+v (oldest %v), want 1 passed, 1 failed, 2 never, oldest %s", got, got.OldestAt, oldest)
	}
	if home.Offsite != "no_record" || home.PrefixRefused != 0 || len(home.QuietBoxes) != 0 || len(home.UnreadableBoxes) != 0 {
		t.Fatalf("home %+v, want offsite no_record and nothing else", home)
	}
	uk := fbRegion(t, v, "uk")
	if uk.Label != "uk" || uk.Classes.Replicated != 2 || uk.Classes.NotShown[backupReasonPooled] != 1 ||
		uk.Tests.PassedWeek != 1 || uk.Tests.NeverTested != 1 || uk.Tests.Failed != 0 {
		t.Fatalf("uk %+v", uk)
	}
	fleet := fbRegion(t, v, "fleet/acme")
	if fleet.Classes.Replicated != 0 || fleet.Classes.NotShown[backupReasonFleet] != 1 || fleet.Tests.OldestAt != nil {
		t.Fatalf("fleet %+v", fleet)
	}

	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "reach") {
		t.Fatalf("JSON has a not-reached key: %s", body)
	}
	var m struct {
		Regions []map[string]json.RawMessage `json:"regions"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"generated_at"`, `"loaded"`, `"complete"`} {
		if !strings.Contains(string(body), k) {
			t.Fatalf("JSON lacks %s: %s", k, body)
		}
	}
	var keys []string
	for k := range m.Regions[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"classes", "label", "offsite", "prefix_refused", "quiet_boxes", "region", "tests", "unreadable_boxes"}
	if !slices.Equal(keys, want) {
		t.Fatalf("region keys %v, want %v", keys, want)
	}
	if s := string(m.Regions[0]["tests"]); !strings.Contains(s, `"passed_week":1`) || !strings.Contains(s, `"never_tested":2`) || !strings.Contains(s, `"oldest_at"`) {
		t.Fatalf("tests JSON %s", s)
	}
	if s := string(m.Regions[0]["classes"]); !strings.Contains(s, `"no_copy"`) || !strings.Contains(s, `"not_shown"`) {
		t.Fatalf("classes JSON %s", s)
	}
	if s := string(m.Regions[1]["tests"]); strings.Contains(s, "oldest_at") {
		t.Fatalf("a region with no test has an oldest_at: %s", s)
	}
}

// TestFleetBackupsAgreesWithOwnerOnReassignedHost (R2-4): box A passes
// host H, then A's next record drops H before B tests it. After the memo
// is rebuilt the door's last_test for H is A's retained pass and the
// operator view counts H as passed; after B's newer failure both show the
// failure.
func TestFleetBackupsAgreesWithOwnerOnReassignedHost(t *testing.T) {
	fx := dbFixture(t)
	const h = "moved.go.tito.io"
	rec := provision.Record{Host: h}
	putDBRecord(t, fx.consoleFixture, rec)
	passAt := time.Now().Add(-26 * time.Hour).Truncate(time.Second).UTC()
	ltPublish(t, fx.consoleFixture, "box-fb-a", ltVerdict(t, fx.consoleFixture, rec, dbverify.ResultPassed, passAt))
	r := ltReader(t, fx.consoleFixture)

	door := func() *backupsTest {
		t.Helper()
		status, _, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", h), fx.member, "")
		if status != http.StatusOK {
			t.Fatalf("backups = %d %s", status, body)
		}
		var v backupsView
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		return v.LastTest
	}
	clock := time.Now()
	fleet := func() fleetBackupsTests {
		t.Helper()
		clock = clock.Add(backupsMemoTTL + time.Second) // past the memo
		v, err := fx.srv.fleetBackups(context.Background(), clock)
		if err != nil {
			t.Fatal(err)
		}
		for _, reg := range v.Regions {
			if reg.Region == "" {
				return reg.Tests
			}
		}
		t.Fatalf("no home region in %+v", v.Regions)
		return fleetBackupsTests{}
	}
	if got := fleet(); got.PassedWeek != 1 || got.Failed != 0 {
		t.Fatalf("before the drop: %+v, want H passed", got)
	}
	never := fleet().NeverTested

	// A's next record no longer holds H; B has not tested it yet.
	ltPublish(t, fx.consoleFixture, "box-fb-a")
	r.relist(context.Background(), time.Now())
	if lt := door(); lt == nil || lt.Result != dbverify.ResultPassed || !lt.At.Equal(passAt) {
		t.Fatalf("door last_test %+v, want A's retained pass at %s", lt, passAt)
	}
	if got := fleet(); got.PassedWeek != 1 || got.Failed != 0 || got.NeverTested != never {
		t.Fatalf("after the drop: %+v, want H still passed (never tested %d)", got, never)
	}

	failAt := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	ltPublish(t, fx.consoleFixture, "box-fb-b", ltVerdict(t, fx.consoleFixture, rec, dbverify.ResultFailed, failAt))
	r.relist(context.Background(), time.Now())
	if lt := door(); lt == nil || lt.Result != dbverify.ResultFailed || !lt.At.Equal(failAt) {
		t.Fatalf("door last_test %+v, want B's failure at %s", lt, failAt)
	}
	if got := fleet(); got.PassedWeek != 0 || got.Failed != 1 || got.NeverTested != never {
		t.Fatalf("after B's failure: %+v, want H failed", got)
	}
}

// TestFleetBackupsQuietBoxes (B-8): boxes with sleeping instances whose
// record is missing or older than 36 hours are listed, with the record's
// time when there is one. A home box whose status names the home region
// by its name is listed under the home entry (""), never a second one
// (R3-1).
func TestFleetBackupsQuietBoxes(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	f.record(provision.Record{Host: fbHost("home")})
	f.record(provision.Record{Host: fbHost("uk"), Region: "uk"})
	old := now.Add(-37 * time.Hour)
	f.statusBox("box-old", "uk", 2, time.Minute)
	f.publish("box-old", old)
	f.statusBox("box-none", "uk", 1, time.Minute)
	f.statusBox("box-fresh", "uk", 1, time.Minute)
	f.publish("box-fresh", now.Add(-2*time.Hour))
	f.statusBox("box-idle", "uk", 0, time.Minute)
	f.statusBox("box-home", "ie", 3, time.Minute)
	f.statusBox("box-unset", "", 1, time.Minute)
	f.load()

	v := f.view()
	if got := fbCodes(v); !slices.Equal(got, []string{"", "uk"}) {
		t.Fatalf("regions %q, want the home and uk only", got)
	}
	uk := fbRegion(t, v, "uk")
	if got := fbQuiet(uk); !slices.Equal(got, []string{"box-none", "box-old"}) {
		t.Fatalf("uk quiet boxes %v, want box-none and box-old", got)
	}
	for _, b := range uk.QuietBoxes {
		switch b.Box {
		case "box-old":
			if b.LastRecord == nil || !b.LastRecord.Equal(old) || b.Name != "name-box-old" || b.StatusStale {
				t.Fatalf("box-old %+v, want its record's time %s", b, old)
			}
		case "box-none":
			if b.LastRecord != nil {
				t.Fatalf("box-none %+v, want no record time", b)
			}
		}
	}
	home := fbRegion(t, v, "")
	if got := fbQuiet(home); !slices.Equal(got, []string{"box-home", "box-unset"}) || home.Classes.Replicated != 1 {
		t.Fatalf("home quiet boxes %v (replicated %d), want box-home and box-unset beside its instance", got, home.Classes.Replicated)
	}
	if !v.Complete {
		t.Fatal("view incomplete")
	}
}

// TestFleetBackupsCountsPrefixRefusals (R3-4): a console whose replica
// prefix differs from the boxes' refuses its own region's verdicts and
// counts them per region; another region's are not checked.
func TestFleetBackupsCountsPrefixRefusals(t *testing.T) {
	f := newFBFx(t)
	f.srv.cfg.HibernateBucket, f.srv.cfg.HibernatePrefix = "data", "instances"
	now := f.clk.now()
	a := f.record(provision.Record{Host: fbHost("pa")})
	b := f.record(provision.Record{Host: fbHost("pb")})
	c := f.record(provision.Record{Host: fbHost("pc")})
	uk := f.record(provision.Record{Host: fbHost("puk"), Region: "uk"})
	other := func(rec provision.Record) dbverify.Verdict {
		v := f.verdict(rec, dbverify.ResultPassed, now.Add(-time.Hour))
		v.Prefix = activator.HibernatePrefix("legacy", rec.Host)
		return v
	}
	good := f.verdict(c, dbverify.ResultPassed, now.Add(-time.Hour))
	good.Prefix = activator.HibernatePrefix("instances", c.Host)
	f.publish("box-p", now, other(a), other(b), good, other(uk))
	f.load()

	v := f.view()
	home := fbRegion(t, v, "")
	if home.PrefixRefused != 2 || home.Tests.NeverTested != 2 || home.Tests.PassedWeek != 1 {
		t.Fatalf("home %+v, want 2 refused by prefix (never tested) and 1 passed", home)
	}
	if r := fbRegion(t, v, "uk"); r.PrefixRefused != 0 || r.Tests.PassedWeek != 1 {
		t.Fatalf("uk %+v, want its test accepted with no prefix check", r)
	}
}

// TestFleetBackupsDarkBoxStillListed (R1-3): a box dark for 37 hours, its
// status and its record both that old, is listed with its status stale; a
// box whose status is 8 days old has left and is not.
func TestFleetBackupsDarkBoxStillListed(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	f.record(provision.Record{Host: fbHost("x")})
	f.statusBox("box-dark", "", 2, 37*time.Hour)
	f.publish("box-dark", now.Add(-37*time.Hour))
	f.statusBox("box-left", "", 2, 8*24*time.Hour)
	f.publish("box-left", now.Add(-8*24*time.Hour))
	f.load()

	home := fbRegion(t, f.view(), "")
	if len(home.QuietBoxes) != 1 || home.QuietBoxes[0].Box != "box-dark" || !home.QuietBoxes[0].StatusStale ||
		home.QuietBoxes[0].LastRecord == nil {
		t.Fatalf("quiet boxes %+v, want box-dark alone, stale, with its record time", home.QuietBoxes)
	}
}

// TestFleetBackupsNoRecordsYet (Review Focus 1): loaded with no records,
// every replicated instance is never tested, with no error, and every box
// with sleeping instances is listed with no record.
func TestFleetBackupsNoRecordsYet(t *testing.T) {
	f := newFBFx(t)
	f.record(provision.Record{Host: fbHost("a")})
	f.record(provision.Record{Host: fbHost("b")})
	f.record(provision.Record{Host: fbHost("c"), Region: "uk"})
	f.statusBox("box-a", "", 2, time.Minute)
	f.load()

	v := f.view()
	if !v.Loaded || !v.Complete || !v.NoRecords {
		t.Fatalf("loaded %v complete %v no records %v, want all three", v.Loaded, v.Complete, v.NoRecords)
	}
	home := fbRegion(t, v, "")
	if home.Tests.NeverTested != 2 || home.Tests.PassedWeek != 0 || home.Tests.Failed != 0 || home.Tests.OldestAt != nil {
		t.Fatalf("home tests %+v, want 2 never tested", home.Tests)
	}
	if fbRegion(t, v, "uk").Tests.NeverTested != 1 {
		t.Fatal("uk: want 1 never tested")
	}
	if len(home.QuietBoxes) != 1 || home.QuietBoxes[0].LastRecord != nil {
		t.Fatalf("quiet boxes %+v, want box-a with no record", home.QuietBoxes)
	}
}

// TestFleetBackupsNotLoaded: before the reader has loaded (or without
// one), the classes are counted and no test count, box or refusal is.
func TestFleetBackupsNotLoaded(t *testing.T) {
	for _, withReader := range []bool{false, true} {
		t.Run(fmt.Sprint("reader=", withReader), func(t *testing.T) {
			f := newFBFx(t)
			rec := f.record(provision.Record{Host: fbHost("a")})
			f.publish("box-a", f.clk.now(), f.verdict(rec, dbverify.ResultFailed, f.clk.now().Add(-time.Hour)))
			f.statusBox("box-q", "", 2, time.Minute)
			if withReader {
				f.st.failList = func(prefix string) error {
					if prefix == verifyScopePrefix {
						return errors.New("listing refused")
					}
					return nil
				}
				r := newVerifyReader(f.st, nil, f.clk.now)
				if err := r.start(f.ctx); err == nil || r.Loaded() {
					t.Fatal("start should fail and leave the reader unloaded")
				}
				f.srv.verify.Store(r)
				f.st.failList = nil
			}
			f.st.reset()
			v := f.view()
			home := fbRegion(t, v, "")
			if v.Loaded || v.NoRecords || home.Classes.Replicated != 1 || home.Tests != (fleetBackupsTests{}) ||
				len(home.QuietBoxes) != 0 || home.PrefixRefused != 0 {
				t.Fatalf("view %+v / home %+v, want not loaded, classes only", v, home)
			}
			if n := f.st.listModsOf("status/boxes/"); n != 0 {
				t.Fatalf("%d status listings, want none while not loaded", n)
			}
		})
	}
}

// TestFleetBackupsPartial: an unreadable record (skipped, or a failed
// re-read keeping the last good copy), a failed status read or an
// incomplete record walk makes the view incomplete; unreadable boxes are
// named in their region, once each: a box both quiet and unreadable is
// one quiet row marked unreadable.
func TestFleetBackupsPartial(t *testing.T) {
	setup := func(t *testing.T) *fbFx {
		f := newFBFx(t)
		rec := f.record(provision.Record{Host: fbHost("a")})
		f.record(provision.Record{Host: fbHost("b"), Region: "uk"})
		f.statusBox("box-a", "", 1, time.Minute)
		f.publish("box-a", f.clk.now(), f.verdict(rec, dbverify.ResultPassed, f.clk.now().Add(-time.Hour)))
		return f
	}
	t.Run("skipped record", func(t *testing.T) {
		f := setup(t)
		f.statusBox("box-bad", "uk", 1, time.Minute)
		f.putRaw("box-bad", []byte(`{"v":1}`))
		f.load()
		v := f.view()
		uk := fbRegion(t, v, "uk")
		if v.Complete || !slices.Equal(uk.UnreadableBoxes, []string{"box-bad"}) || slices.Contains(fbQuiet(uk), "box-bad") {
			t.Fatalf("complete %v, uk %+v, want box-bad unreadable, not quiet", v.Complete, uk)
		}
		if home := fbRegion(t, v, ""); home.Tests.PassedWeek != 1 || len(home.UnreadableBoxes) != 0 {
			t.Fatalf("home %+v, want its pass still shown", home)
		}
	})
	t.Run("failed re-read keeps the last copy", func(t *testing.T) {
		f := setup(t)
		r := f.load()
		f.st.failGet = func(key string) error {
			if key == dbverify.KeyFor("box-a") {
				return errors.New("read refused")
			}
			return nil
		}
		r.relist(f.ctx, f.clk.now())
		f.st.failGet = nil
		v := f.view()
		home := fbRegion(t, v, "")
		if v.Complete || !slices.Equal(home.UnreadableBoxes, []string{"box-a"}) || home.Tests.PassedWeek != 1 {
			t.Fatalf("complete %v, home %+v, want box-a unreadable and its kept pass counted", v.Complete, home)
		}
	})
	t.Run("unreadable record with no status", func(t *testing.T) {
		f := setup(t)
		f.putRaw("box-fleet", []byte(`not json`))
		f.load()
		v := f.view()
		if v.Complete || !slices.Contains(fbRegion(t, v, "").UnreadableBoxes, "box-fleet") {
			t.Fatalf("view %+v, want box-fleet unreadable under the console's own region", v)
		}
	})
	t.Run("failed status read", func(t *testing.T) {
		f := setup(t)
		ukRec := f.record(provision.Record{Host: fbHost("c"), Region: "uk"})
		f.statusBox("box-uk", "uk", 1, time.Minute)
		f.publish("box-uk", f.clk.now(), f.verdict(ukRec, dbverify.ResultPassed, f.clk.now().Add(-time.Hour)))
		f.statusBox("box-lost", "uk", 1, time.Minute)
		if _, err := f.raw.Put(f.ctx, "status/boxes/box-junk.json", []byte("{"), ""); err != nil {
			t.Fatal(err)
		}
		f.load()
		f.st.failGet = func(key string) error {
			if key == "status/boxes/box-a.json" || key == "status/boxes/box-uk.json" || key == "status/boxes/box-lost.json" {
				return errors.New("read refused")
			}
			return nil
		}
		v := f.view()
		home, uk := fbRegion(t, v, ""), fbRegion(t, v, "uk")
		// box-a and box-uk go under their records' verdicts' region;
		// box-lost and box-junk, with neither, under the console's own.
		if v.Complete || !slices.Equal(home.UnreadableBoxes, []string{"box-a", "box-junk", "box-lost"}) ||
			!slices.Equal(uk.UnreadableBoxes, []string{"box-uk"}) || len(home.QuietBoxes)+len(uk.QuietBoxes) != 0 {
			t.Fatalf("complete %v, home %+v, uk %+v; want the unread boxes named", v.Complete, home, uk)
		}
	})
	t.Run("quiet and unreadable is one row", func(t *testing.T) {
		f := setup(t)
		old := f.clk.now().Add(-37 * time.Hour)
		f.statusBox("box-old", "uk", 2, time.Minute)
		f.publish("box-old", old)
		r := f.load()
		f.st.failGet = func(key string) error {
			if key == dbverify.KeyFor("box-old") {
				return errors.New("read refused")
			}
			return nil
		}
		r.relist(f.ctx, f.clk.now())
		f.st.failGet = nil
		v := f.view()
		uk := fbRegion(t, v, "uk")
		if v.Complete || len(uk.UnreadableBoxes) != 0 || len(uk.QuietBoxes) != 1 {
			t.Fatalf("complete %v, uk %+v, want box-old once, as a quiet row", v.Complete, uk)
		}
		if b := uk.QuietBoxes[0]; b.Box != "box-old" || !b.Unreadable || b.LastRecord == nil || !b.LastRecord.Equal(old) {
			t.Fatalf("box-old %+v, want unreadable with its kept record's time %s", b, old)
		}
		if b := fbRegion(t, v, "").QuietBoxes; len(b) != 0 {
			t.Fatalf("home quiet boxes %+v", b)
		}
	})
	t.Run("incomplete record walk", func(t *testing.T) {
		f := setup(t)
		f.load()
		f.st.failGet = func(key string) error {
			if key == provision.RecordKey(release.OpsAccount, "shop", fbHost("b")) {
				return errors.New("read refused")
			}
			return nil
		}
		v := f.view()
		if v.Complete || fbRegion(t, v, "").Tests.PassedWeek != 1 {
			t.Fatalf("view %+v, want incomplete with the readable records counted", v)
		}
	})
	// An instance record that reads but will not decode, or whose body
	// names another host, is skipped by the walk: it drops out of the
	// counts and the denominator, so the view must not say complete.
	for name, body := range map[string][]byte{
		"malformed instance record":       []byte("{"),
		"path-mismatched instance record": fbRecordBody(t, provision.Record{Account: release.OpsAccount, App: "shop", Host: fbHost("elsewhere")}),
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			if _, err := f.raw.Put(f.ctx, provision.RecordKey(release.OpsAccount, "shop", fbHost("bad")), body, ""); err != nil {
				t.Fatal(err)
			}
			f.load()
			v := f.view()
			if home := fbRegion(t, v, ""); v.Complete || home.Classes.Replicated != 1 || home.Tests.PassedWeek != 1 {
				t.Fatalf("complete %v, home %+v, want incomplete with the readable records counted", v.Complete, home)
			}
		})
	}
}

// fbRecordBody is rec as stored.
func fbRecordBody(t *testing.T, rec provision.Record) []byte {
	t.Helper()
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestFleetBackupsMemoised: two calls within five minutes build once; one
// build is in flight however many callers ask; after five minutes the
// next call builds again.
func TestFleetBackupsMemoised(t *testing.T) {
	f := newFBFx(t)
	f.record(provision.Record{Host: fbHost("a")})
	f.statusBox("box-a", "", 1, time.Minute)
	f.load()
	f.st.reset()

	unblock := make(chan struct{})
	var once, opened sync.Once
	open := func() { opened.Do(func() { close(unblock) }) }
	// Registered before the callers start: a failed assertion below
	// still frees the build and its waiters.
	t.Cleanup(open)
	f.st.failList = func(prefix string) error {
		if prefix == "accounts/" {
			once.Do(func() { <-unblock })
		}
		return nil
	}
	now := f.clk.now()
	var wg sync.WaitGroup
	views := make([]fleetBackupsView, 4)
	for i := range views {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := f.srv.fleetBackups(f.ctx, now)
			if err != nil {
				t.Error(err)
			}
			views[i] = v
		}()
	}
	for deadline := time.Now().Add(5 * time.Second); f.srv.backupsFleet.waiting() < 3; {
		if time.Now().After(deadline) {
			t.Fatalf("%d callers waiting, want 3", f.srv.backupsFleet.waiting())
		}
		time.Sleep(time.Millisecond)
	}
	open()
	wg.Wait()
	f.st.failList = nil
	for _, v := range views {
		if fbRegion(t, v, "").Classes.Replicated != 1 {
			t.Fatalf("view %+v", v)
		}
	}
	if n := f.st.listsOf("accounts/"); n != 1 {
		t.Fatalf("%d record walks for four concurrent calls, want 1", n)
	}
	calls := f.st.total()
	if _, err := f.srv.fleetBackups(f.ctx, now.Add(backupsMemoTTL-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := f.st.total(); got != calls {
		t.Fatalf("a call within five minutes made %d requests", got-calls)
	}
	if _, err := f.srv.fleetBackups(f.ctx, now.Add(backupsMemoTTL)); err != nil {
		t.Fatal(err)
	}
	if n := f.st.listsOf("accounts/"); n != 2 {
		t.Fatalf("%d record walks, want a second after five minutes", n)
	}
}

// TestLoadBoxInventory (R1-3): keys modified within 7 days, newest first,
// at most 200; a body over 1 MiB, one that does not parse or one that
// does not read is skipped and makes it incomplete; a store with no
// ListMod keeps every key.
func TestLoadBoxInventory(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	f.statusBox("box-new", "", 1, time.Minute)
	f.statusBox("box-mid", "", 1, 3*24*time.Hour)
	f.statusBox("box-gone", "", 1, 8*24*time.Hour)
	boxes, unread, complete, err := loadBoxInventory(f.ctx, f.st, now)
	if err != nil || !complete || len(unread) != 0 {
		t.Fatalf("complete %v, unreadable %v, %v", complete, unread, err)
	}
	var labels []string
	for _, b := range boxes {
		labels = append(labels, b.Label)
	}
	if !slices.Equal(labels, []string{"box-new", "box-mid"}) {
		t.Fatalf("boxes %v, want box-new then box-mid", labels)
	}

	// Without ListMod every key is kept.
	plain := struct{ release.Store }{f.raw}
	boxes, _, complete, err = loadBoxInventory(f.ctx, plain, now)
	if err != nil || !complete || len(boxes) != 3 {
		t.Fatalf("plain store: %d boxes, complete %v, %v; want all 3", len(boxes), complete, err)
	}

	big := make([]byte, 1<<20+1)
	for i := range big {
		big[i] = ' '
	}
	copy(big, `{"label":"box-big"}`)
	if _, err := f.raw.Put(f.ctx, "status/boxes/box-big.json", big, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.raw.Put(f.ctx, "status/boxes/box-junk.json", []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"box-big", "box-junk"} {
		p := filepath.Join(f.root, "status", "boxes", k+".json")
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
	}
	f.st.failGet = func(key string) error {
		if key == "status/boxes/box-mid.json" {
			return errors.New("read refused")
		}
		return nil
	}
	boxes, unread, complete, err = loadBoxInventory(f.ctx, f.st, now)
	f.st.failGet = nil
	if err != nil || complete || len(boxes) != 1 || boxes[0].Label != "box-new" {
		t.Fatalf("%d boxes, complete %v, %v; want box-new alone, incomplete", len(boxes), complete, err)
	}
	if !slices.Equal(unread, []string{"box-big", "box-junk", "box-mid"}) {
		t.Fatalf("unreadable %v, want box-big, box-junk and box-mid", unread)
	}
}

// TestLoadBoxInventoryCap: past 200 recent keys the newest 200 are read
// and the inventory is incomplete.
func TestLoadBoxInventoryCap(t *testing.T) {
	f := newFBFx(t)
	for i := range fleetBackupsMaxBoxes + 1 {
		f.statusBox(fmt.Sprintf("box-%03d", i), "", 0, time.Duration(i)*time.Minute)
	}
	boxes, unread, complete, err := loadBoxInventory(f.ctx, f.st, f.clk.now())
	if err != nil || complete || len(boxes) != fleetBackupsMaxBoxes || len(unread) != 0 {
		t.Fatalf("%d boxes, complete %v, %v; want %d, incomplete", len(boxes), complete, err, fleetBackupsMaxBoxes)
	}
	if boxes[0].Label != "box-000" || boxes[len(boxes)-1].Label != fmt.Sprintf("box-%03d", fleetBackupsMaxBoxes-1) {
		t.Fatalf("first %s last %s, want the newest kept", boxes[0].Label, boxes[len(boxes)-1].Label)
	}
}
