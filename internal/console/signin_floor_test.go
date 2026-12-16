package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The sign-in floor's tests (spec §10 Floor and Cap, Task 11). Edges files
// come from the box agent's own writer (host.WriteEdgesFileFromEnv) and
// heartbeats carry the rollback facts the metrics loop reads
// (host.RollbackFacts over an opt directory), except where a case needs a
// file only another writer could produce (null placement, unknown pools).

const (
	sfBelow       = "v0.51.0" // before #1760 (v0.52.0)
	sfCloudRegion = "eu-west-1"
)

// sfEnvKeys are the environment the edges writer reads that these cases set.
var sfEnvKeys = []string{"CARLOS_REGION", "CARLOS_POOLS", "CARLOS_INBOUND", "CARLOS_AWS_REGION"}

// writeBoxEdges writes box's edges file with the box agent's writer, for a
// box whose environment is env (every fixture in the cloud region
// sfCloudRegion, which differs from any placement) and whose registry holds
// routes. The environment is the test's only while the writer runs.
func writeBoxEdges(t *testing.T, st release.Store, box string, env map[string]string, routes ...registry.Route) {
	t.Helper()
	for _, k := range sfEnvKeys {
		t.Setenv(k, "")
	}
	for _, k := range sfEnvKeys {
		v := env[k]
		if k == "CARLOS_AWS_REGION" && v == "" {
			v = sfCloudRegion
		}
		os.Setenv(k, v)
	}
	defer func() {
		for _, k := range sfEnvKeys {
			os.Unsetenv(k)
		}
	}()
	reg, err := registry.Open(filepath.Join(t.TempDir(), box+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, r := range routes {
		if err := reg.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := host.WriteEdgesFileFromEnv(context.Background(), st, reg, box, ""); err != nil {
		t.Fatal(err)
	}
}

// sfRollback is a box's opt directory: noPrev leaves no carlos.prev, else
// carlos.prev is there and prev is its recorded release ("" records none,
// unknown); journal leaves root's apply journal open.
type sfRollback struct {
	noPrev  bool
	prev    string
	journal bool
}

// sfDone is a box with no carlos.prev and no open apply.
var sfDone = sfRollback{noPrev: true}

// rollbackFacts is what host.RollbackFacts reads over an opt directory
// built as rb says.
func rollbackFacts(t *testing.T, rb sfRollback) (string, bool) {
	t.Helper()
	opt := t.TempDir()
	if !rb.noPrev {
		if err := os.WriteFile(filepath.Join(opt, "carlos.prev"), []byte("binary"), 0o644); err != nil {
			t.Fatal(err)
		}
		if rb.prev != "" {
			if err := os.WriteFile(filepath.Join(opt, moves.PrevVersionFile), []byte(rb.prev+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rb.journal {
		dir := filepath.Join(opt, "system", "router")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "journal.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return host.RollbackFacts(opt)
}

// writeBoxReport writes box's status report at at, running rel, with the
// rollback facts of rb, with the production writer.
func writeBoxReport(t *testing.T, st release.Store, box, rel string, rb sfRollback, at time.Time) {
	t.Helper()
	prev, finished := rollbackFacts(t, rb)
	b := status.Box{Label: box, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: rel, PrevRelease: prev, ApplyFinished: finished}}
	if err := status.WriteBox(context.Background(), st, b); err != nil {
		t.Fatal(err)
	}
}

// box adds a platform box to fx: its edges file from env and routes, and a
// fresh report at the floor with no rollback left.
func (fx *signinFx) box(t *testing.T, box string, env map[string]string, routes ...registry.Route) {
	t.Helper()
	writeBoxEdges(t, fx.rel, box, env, routes...)
	writeBoxReport(t, fx.rel, box, release.SigninGateFloor, sfDone, fx.clock.Now())
}

// rawEdges writes an edges file only a writer other than the box agent
// would: extra's keys over a minimal versioned file.
func rawEdges(t *testing.T, st release.Store, box string, extra map[string]any) {
	t.Helper()
	body := map[string]any{"v": 1, "box": box, "box_id": box, "region": sfCloudRegion, "capabilities": []string{capLifetimes1}, "hosts": map[string]any{}}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	if _, err := st.Put(context.Background(), edgesfile.Prefix+box+".json", raw, ""); err != nil {
		t.Fatal(err)
	}
}

// floorRecord is the fixture app's one record as the floor reads it.
func (fx *signinFx) floorRecord(t *testing.T) (provision.Record, string) {
	t.Helper()
	rec, etag, err := provision.GetRecordETag(context.Background(), fx.rel, fx.acct, fx.app, fx.host)
	if err != nil {
		t.Fatal(err)
	}
	return *rec, etag
}

// homeBoxed is rec as a home-boxed record (an instance, socket-backed) of
// placement region.
func homeBoxed(rec provision.Record, region string) provision.Record {
	rec.Kind, rec.Region = "", region
	return rec
}

// wantFloor runs the floor reads for rec and checks the refusal (nil: none).
func wantFloor(t *testing.T, fx *signinFx, rec provision.Record, code int, msg string) signinFloorView {
	t.Helper()
	view, ref := fx.srv.signinFloorReads(context.Background(), rec, "etag-1")
	switch {
	case code == 0 && ref != nil:
		t.Fatalf("floor refused: %d %q", ref.Status, ref.Msg)
	case code != 0 && ref == nil:
		t.Fatalf("floor passed %+v, want %d %q", view, code, msg)
	case code != 0 && (ref.Status != code || ref.Msg != msg):
		t.Fatalf("floor = %d %q\nwant  %d %q", ref.Status, ref.Msg, code, msg)
	}
	if code == 0 && view.ETag != "etag-1" {
		t.Fatalf("view for ETag %q", view.ETag)
	}
	return view
}

func sfBoxMsg(box, rel string) string {
	return fmt.Sprintf("box %s runs %s, below v0.63.0. every box must run v0.63.0 or later before a sign-in gate can go on", box, rel)
}

func sfChannelMsg(ch, rel string) string {
	return fmt.Sprintf("this deployment's %s channel is on %s, below v0.63.0. sign-in gates wait until every channel is on v0.63.0 or later", ch, rel)
}

const sfUnread = "the boxes' reports could not all be read. try again in a minute"

// sfFault fails List for listPrefix while set.
type sfFault struct {
	release.Store
	listPrefix atomic.Pointer[string]
}

func (f *sfFault) List(ctx context.Context, prefix string) ([]string, error) {
	if p := f.listPrefix.Load(); p != nil && strings.HasPrefix(prefix, *p) {
		return nil, errors.New("listing failed")
	}
	return f.Store.List(ctx, prefix)
}

func faultFloor(fx *signinFx, prefix string) {
	f := &sfFault{Store: fx.srv.cfg.Releases}
	f.listPrefix.Store(&prefix)
	fx.srv.cfg.Releases = f
}

func TestSigninFloorFixturePasses(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	rec, _ := fx.floorRecord(t)
	view := wantFloor(t, fx, rec, 0, "")
	if strings.Join(view.Boxes, ",") != signinFxBox || strings.Join(view.Serving, ",") != signinFxBox || view.Cap[signinFxBox] != 1 || len(view.Cap) != 1 {
		t.Fatalf("view %+v, want box-1 everywhere with one account", view)
	}
	// The floor stays pinned at or above v0.52.0, so a pre-#1760 box
	// refuses wherever it is.
	if !atReleaseFloor(release.SigninGateFloor, "v0.52.0") {
		t.Fatalf("SigninGateFloor %s is below v0.52.0", release.SigninGateFloor)
	}
}

func TestSigninFloorChannels(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, fx *signinFx)
		code    int
		msg     string
	}{
		{"no pointer passes", func(t *testing.T, fx *signinFx) {}, 0, ""},
		{"every channel at the floor", func(t *testing.T, fx *signinFx) {
			fcPublish(t, fx.consoleFixture, "stable", "v0.63.0")
			fcPublish(t, fx.consoleFixture, "canary/feature", "v0.63.1")
		}, 0, ""},
		{"a canary branch below, stable at", func(t *testing.T, fx *signinFx) {
			fcPublish(t, fx.consoleFixture, "stable", "v0.63.0")
			fcPublish(t, fx.consoleFixture, "canary/feature", "v0.61.3")
		}, http.StatusConflict, sfChannelMsg("canary/feature", "v0.61.3")},
		{"published with an override", func(t *testing.T, fx *signinFx) {
			fcPublishWith(t, fx.consoleFixture, "stable", "v0.40.0", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true, AllowBelowRegionalFloor: true, AllowBelowRootfsFloor: true})
		}, http.StatusConflict, sfChannelMsg("stable", "v0.40.0")},
		{"a version that does not parse", func(t *testing.T, fx *signinFx) {
			fcPublish(t, fx.consoleFixture, "canary", "dev-1234")
		}, http.StatusConflict, sfChannelMsg("canary", "dev-1234")},
		{"an unreadable pointer", func(t *testing.T, fx *signinFx) {
			if _, err := fx.rel.Put(t.Context(), release.SystemPointerKey("router", "stable"), []byte("not a pointer"), ""); err != nil {
				t.Fatal(err)
			}
		}, http.StatusServiceUnavailable, consoleFleetCreateUnreadable},
		{"a failed listing", func(t *testing.T, fx *signinFx) {
			faultFloor(fx, "control/system/")
		}, http.StatusServiceUnavailable, consoleFleetCreateUnreadable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			c.arrange(t, fx)
			rec, _ := fx.floorRecord(t)
			wantFloor(t, fx, rec, c.code, c.msg)
		})
	}
}

func TestSigninFloorEveryBox(t *testing.T) {
	// far serves only the acme pool and holds a retained minted canary row
	// of the app in the shared pool, which its writer skips.
	canary := registry.Route{Host: "canary.shop.bah.oncarlos.com", Slug: "shop", Kind: "static", Status: "ready", Pool: "", Account: "bah", App: "shop"}
	far := func(t *testing.T, fx *signinFx, rel string) {
		t.Helper()
		writeBoxEdges(t, fx.rel, "far", map[string]string{"CARLOS_REGION": "ie", "CARLOS_POOLS": "acme"}, canary)
		writeBoxReport(t, fx.rel, "far", rel, sfDone, fx.clock.Now())
		body, _, err := fx.rel.Get(t.Context(), edgesfile.Prefix+"far.json")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "shop.bah") {
			t.Fatalf("far's edges file names the app: %s", body)
		}
	}
	cases := []struct {
		name    string
		arrange func(t *testing.T, fx *signinFx)
		code    int
		msg     string
	}{
		{"a box serving no pool of the app, below", func(t *testing.T, fx *signinFx) { far(t, fx, sfBelow) }, http.StatusConflict, sfBoxMsg("far", sfBelow)},
		{"a box below in another placement", func(t *testing.T, fx *signinFx) {
			writeBoxEdges(t, fx.rel, "uk-1", map[string]string{"CARLOS_REGION": "uk"})
			writeBoxReport(t, fx.rel, "uk-1", sfBelow, sfDone, fx.clock.Now())
		}, http.StatusConflict, sfBoxMsg("uk-1", sfBelow)},
		{"a box serving no pool at all, below", func(t *testing.T, fx *signinFx) {
			writeBoxEdges(t, fx.rel, "none-1", map[string]string{"CARLOS_POOLS": "Not_A_Pool"})
			writeBoxReport(t, fx.rel, "none-1", sfBelow, sfDone, fx.clock.Now())
		}, http.StatusConflict, sfBoxMsg("none-1", sfBelow)},
		{"a report with no release", func(t *testing.T, fx *signinFx) {
			writeBoxReport(t, fx.rel, signinFxBox, "", sfDone, fx.clock.Now())
		}, http.StatusConflict, sfBoxMsg(signinFxBox, "no release")},
		{"a release that does not parse", func(t *testing.T, fx *signinFx) {
			writeBoxReport(t, fx.rel, signinFxBox, "dev-1234", sfDone, fx.clock.Now())
		}, http.StatusConflict, sfBoxMsg(signinFxBox, "no release")},
		{"no report at all", func(t *testing.T, fx *signinFx) {
			writeBoxEdges(t, fx.rel, "quiet", nil)
		}, http.StatusConflict, "box quiet has not reported in 10 minutes"},
		{"a stale report", func(t *testing.T, fx *signinFx) {
			writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, sfDone, fx.clock.Now().Add(-11*time.Minute))
		}, http.StatusConflict, "box box-1 has not reported in 10 minutes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			c.arrange(t, fx)
			rec, _ := fx.floorRecord(t)
			wantFloor(t, fx, rec, c.code, c.msg)
		})
	}
	t.Run("the same box at the floor passes and counts for nothing", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		far(t, fx, release.SigninGateFloor)
		rec, _ := fx.floorRecord(t)
		view := wantFloor(t, fx, rec, 0, "")
		if _, ok := view.Cap["far"]; ok || strings.Join(view.Boxes, ",") != "box-1,far" {
			t.Fatalf("view %+v: far is judged, and not in the cap set", view)
		}
	})
}

func TestSigninFloorRollback(t *testing.T) {
	cases := []struct {
		name string
		rb   sfRollback
		pass bool
	}{
		{"an open apply with carlos.prev below", sfRollback{prev: sfBelow, journal: true}, false},
		{"an open apply with an unknown carlos.prev", sfRollback{journal: true}, false},
		{"a finished apply with carlos.prev below", sfRollback{prev: sfBelow}, true},
		{"an open apply with no carlos.prev", sfRollback{noPrev: true, journal: true}, true},
		{"an open apply with carlos.prev at the floor", sfRollback{prev: release.SigninGateFloor, journal: true}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, c.rb, fx.clock.Now())
			rec, _ := fx.floorRecord(t)
			if c.pass {
				wantFloor(t, fx, rec, 0, "")
				return
			}
			wantFloor(t, fx, rec, http.StatusConflict, "box box-1 is still finishing an update; try again when it has")
		})
	}
}

func TestSigninFloorEvidence(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, fx *signinFx)
		code    int
		msg     string
	}{
		{"an unreadable edges file", func(t *testing.T, fx *signinFx) {
			if _, err := fx.rel.Put(t.Context(), edgesfile.Prefix+"torn.json", []byte("{not json"), ""); err != nil {
				t.Fatal(err)
			}
		}, http.StatusServiceUnavailable, sfUnread},
		{"a failed edges listing", func(t *testing.T, fx *signinFx) { faultFloor(fx, edgesfile.Prefix) }, http.StatusServiceUnavailable, sfUnread},
		{"a failed status listing", func(t *testing.T, fx *signinFx) { faultFloor(fx, "status/boxes/") }, http.StatusServiceUnavailable, sfUnread},
		{"an unreadable status report", func(t *testing.T, fx *signinFx) {
			if _, err := fx.rel.Put(t.Context(), "status/boxes/torn.json", []byte("{not json"), ""); err != nil {
				t.Fatal(err)
			}
		}, http.StatusServiceUnavailable, sfUnread},
		{"a fresh report with no edges file", func(t *testing.T, fx *signinFx) {
			writeBoxReport(t, fx.rel, "ghost", release.SigninGateFloor, sfDone, fx.clock.Now())
		}, http.StatusServiceUnavailable, "box ghost reports in but has no edges file, so where it serves is unknown. try again in a minute"},
		{"two reports with one label", func(t *testing.T, fx *signinFx) {
			b := status.Box{Label: signinFxBox, GeneratedAt: fx.clock.Now(), Metrics: &status.BoxMetrics{Release: release.SigninGateFloor, PrevRelease: "none", ApplyFinished: true}}
			raw, _ := json.Marshal(b)
			if _, err := fx.rel.Put(t.Context(), "status/boxes/box-1-copy.json", raw, ""); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "box box-1 has two reports, so its release is ambiguous. a sign-in gate cannot go on until it has one"},
		{"a report dated ahead", func(t *testing.T, fx *signinFx) {
			writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, sfDone, fx.clock.Now().Add(2*time.Minute))
		}, http.StatusConflict, "box box-1 has not reported in 10 minutes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			c.arrange(t, fx)
			rec, _ := fx.floorRecord(t)
			wantFloor(t, fx, rec, c.code, c.msg)
		})
	}
	// A stale report with no edges file is a retired box: ignored.
	t.Run("a stale report with no edges file", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		writeBoxReport(t, fx.rel, "retired", sfBelow, sfDone, fx.clock.Now().Add(-time.Hour))
		rec, _ := fx.floorRecord(t)
		wantFloor(t, fx, rec, 0, "")
	})
	// The floor reads the lifetimes clock, which advance moves: an hour on,
	// a box that last reported at the start is silent.
	t.Run("the lifetimes clock", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		fx.box(t, "uk-1", map[string]string{"CARLOS_REGION": "uk"})
		fx.advance(t, time.Hour)
		rec, _ := fx.floorRecord(t)
		wantFloor(t, fx, rec, http.StatusConflict, "box uk-1 has not reported in 10 minutes")
	})
}

func TestSigninFloorServingSets(t *testing.T) {
	noServer := func(p string) string {
		return fmt.Sprintf("no box serves the app's placement (%s), so there is nothing to gate", p)
	}
	t.Run("a home-boxed record counts only in its placement", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		fx.box(t, "ie-1", map[string]string{"CARLOS_REGION": "ie"})
		fx.box(t, "uk-1", map[string]string{"CARLOS_REGION": "uk"})
		rec, _ := fx.floorRecord(t)
		view := wantFloor(t, fx, homeBoxed(rec, "ie"), 0, "")
		if strings.Join(view.Serving, ",") != "ie-1" || len(view.Cap) != 1 || view.Cap["ie-1"] != 1 {
			t.Fatalf("view %+v, want ie-1 alone", view)
		}
	})
	t.Run("a static record counts in every placement", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		fx.box(t, "ie-1", map[string]string{"CARLOS_REGION": "ie"})
		fx.box(t, "uk-1", map[string]string{"CARLOS_REGION": "uk"})
		rec, _ := fx.floorRecord(t)
		rec.Region = "ie"
		view := wantFloor(t, fx, rec, 0, "")
		if strings.Join(view.Serving, ",") != "box-1,ie-1,uk-1" || len(view.Cap) != 3 {
			t.Fatalf("view %+v, want every box", view)
		}
	})
	// box-1 (no CARLOS_REGION, no placement key) is in neither set for a
	// home-boxed ie record; each case below adds the only other candidate.
	cases := []struct {
		name   string
		add    func(t *testing.T, fx *signinFx)
		inCap  bool
		static bool // the static record is then served
	}{
		{"placement absent, alone", func(t *testing.T, fx *signinFx) {}, false, true},
		{"unknown pools", func(t *testing.T, fx *signinFx) {
			rawEdges(t, fx.rel, "odd", map[string]any{"placement": "ie", "served_pools": nil, "accepts_inbound": true})
			writeBoxReport(t, fx.rel, "odd", release.SigninGateFloor, sfDone, fx.clock.Now())
		}, true, true},
		{"placement null", func(t *testing.T, fx *signinFx) {
			rawEdges(t, fx.rel, "odd", map[string]any{"placement": nil, "served_pools": []string{""}, "accepts_inbound": true})
			writeBoxReport(t, fx.rel, "odd", release.SigninGateFloor, sfDone, fx.clock.Now())
		}, true, true},
		{"inbound refused", func(t *testing.T, fx *signinFx) {
			fx.box(t, "odd", map[string]string{"CARLOS_REGION": "ie", "CARLOS_INBOUND": "none"})
		}, true, true},
		{"no pool served", func(t *testing.T, fx *signinFx) {
			fx.box(t, "odd", map[string]string{"CARLOS_REGION": "ie", "CARLOS_POOLS": "Not_A_Pool"})
		}, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			c.add(t, fx)
			rec, _ := fx.floorRecord(t)
			wantFloor(t, fx, homeBoxed(rec, "ie"), http.StatusConflict, noServer("ie"))
			// The cap set, read for the static record box-1 does serve.
			static := rec
			static.Region = "ie"
			view := wantFloor(t, fx, static, 0, "")
			if _, ok := view.Cap["odd"]; ok != c.inCap {
				t.Fatalf("odd in the cap set: %v, want %v (view %+v)", ok, c.inCap, view)
			}
			for _, b := range view.Serving {
				if b == "odd" {
					t.Fatalf("odd serves: %+v", view)
				}
			}
		})
	}
	t.Run("the only box serves no pool", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		writeBoxEdges(t, fx.rel, signinFxBox, map[string]string{"CARLOS_POOLS": "Not_A_Pool"})
		rec, _ := fx.floorRecord(t)
		view, ref := fx.srv.signinFloorReads(t.Context(), rec, "")
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != noServer("") || len(view.Cap) != 0 {
			t.Fatalf("floor = %+v %+v, want the empty serving set refused", view, ref)
		}
	})
}

// sfProtect writes a signin_gates row for app of account id.
func sfProtect(t *testing.T, fx *signinFx, id int64, app, state string, gen, done int) {
	t.Helper()
	if _, err := fx.st.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, app, signinTestHost(id, app), state, gen, fmt.Sprintf("gid-%d-%s", id, app), done, fx.owner, 1); err != nil {
		t.Fatal(err)
	}
}

// sfOtherApp gives account id a gated app "app" whose one record is on its
// sqid host, of placement region; static or home-boxed.
func sfOtherApp(t *testing.T, fx *signinFx, id int64, region string, static bool) {
	t.Helper()
	sfOtherAppNamed(t, fx, id, "app", region, static)
}

// sfOtherAppNamed is sfOtherApp for an app named app.
func sfOtherAppNamed(t *testing.T, fx *signinFx, id int64, app, region string, static bool) {
	t.Helper()
	sqid := domains.Sqid(id)
	rec := provision.Record{Schema: 1, Host: app + "." + sqid + "." + fx.appsDomain, Slug: app, App: app, Account: sqid,
		Channel: "stable", Kind: "static", Region: region, CreatedAt: fx.clock.Now(), CreatedBy: fx.owner}
	if !static {
		rec.Kind = ""
	}
	if err := provision.CreateRecord(t.Context(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	sfProtect(t, fx, id, app, "on", 1, 1)
}

func TestSigninFloorCap(t *testing.T) {
	t.Run("the 32nd account passes, the 33rd is refused", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		for id := int64(100); id < 131; id++ {
			sfOtherApp(t, fx, id, "", true)
		}
		rec, _ := fx.floorRecord(t)
		if view := wantFloor(t, fx, rec, 0, ""); view.Cap[signinFxBox] != 32 {
			t.Fatalf("cap %v, want 32 on box-1", view.Cap)
		}
		// A second gated app of an account already counted adds none, and
		// neither does a second app of this one.
		sfOtherAppNamed(t, fx, 100, "two", "", true)
		sfOtherAppNamed(t, fx, signinFxAcctID, "three", "", true)
		if view := wantFloor(t, fx, rec, 0, ""); view.Cap[signinFxBox] != 32 {
			t.Fatalf("cap %v, want 32 on box-1", view.Cap)
		}
		// The 33rd account is refused.
		sfOtherApp(t, fx, 131, "", true)
		wantFloor(t, fx, rec, http.StatusConflict, "box box-1 would serve sign-in apps for more than 32 accounts, the most one box can keep up to date within seconds")
	})
	t.Run("placement decides where a protected row counts", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		fx.box(t, "ie-1", map[string]string{"CARLOS_REGION": "ie"})
		fx.box(t, "uk-1", map[string]string{"CARLOS_REGION": "uk"})
		sfOtherApp(t, fx, 100, "uk", false) // home-boxed in uk: uk-1 only
		sfOtherApp(t, fx, 101, "uk", true)  // static: everywhere
		// Switching off, not finished: still protected, still counted.
		sfOtherApp(t, fx, 102, "ie", false)
		if _, err := fx.st.db.Exec(`UPDATE signin_gates SET state = 'off', gen = 2 WHERE account_id = 102`); err != nil {
			t.Fatal(err)
		}
		// Off and finished: not protected, not counted.
		sfOtherApp(t, fx, 103, "", true)
		if _, err := fx.st.db.Exec(`UPDATE signin_gates SET state = 'off', gen = 2, done_gen = 2 WHERE account_id = 103`); err != nil {
			t.Fatal(err)
		}
		// A row whose record is gone counts nowhere.
		sfProtect(t, fx, 104, "gone", "on", 1, 1)
		rec, _ := fx.floorRecord(t)
		view := wantFloor(t, fx, rec, 0, "")
		want := map[string]int{"box-1": 2, "ie-1": 3, "uk-1": 3}
		for b, n := range want {
			if view.Cap[b] != n {
				t.Fatalf("cap %v, want %v", view.Cap, want)
			}
		}
	})
	t.Run("an unreadable record is a 503", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		sfOtherApp(t, fx, 100, "", true)
		sqid := domains.Sqid(100)
		key := provision.RecordKey(sqid, "app", "app."+sqid+"."+fx.appsDomain)
		_, etag, err := fx.rel.Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(t.Context(), key, []byte("{not json"), etag); err != nil {
			t.Fatal(err)
		}
		rec, _ := fx.floorRecord(t)
		wantFloor(t, fx, rec, http.StatusServiceUnavailable, signinDoorUnreadMsg)
	})
}

// TestSigninChannelJudge: while any row is protected, no channel's pointer
// is published below the floor, override or not; with none protected, or
// to a release at the floor, it is.
func TestSigninChannelJudge(t *testing.T) {
	judge := "%s cannot move to %s: sign-in gates need v0.63.0 or later. clear every sign-in gate first"
	for _, ch := range []string{"stable", "canary", "canary/feature"} {
		for _, allow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/override=%v", ch, allow), func(t *testing.T) {
				fx := newSigninFx(t, signinFxOpts{})
				fcPublish(t, fx.consoleFixture, ch, "v0.61.1")
				fcPublish(t, fx.consoleFixture, ch, "v0.63.0")
				sfProtect(t, fx, signinFxAcctID, fx.app, "on", 1, 1)
				_, err := fx.srv.rollbackHostUpdate(t.Context(), "router", ch, "operator", allow, allow, allow)
				if !errors.Is(err, errSigninFloorPromotion) || err.Error() != fmt.Sprintf(judge, ch, "v0.61.1") {
					t.Fatalf("rollback below the floor = %v, want the judge's refusal", err)
				}
				p, _, err := release.GetSystemPointer(t.Context(), fx.rel, fx.pub, "router", ch)
				if err != nil || p.Current.Version != "v0.63.0" {
					t.Fatalf("pointer after the refusal %+v %v", p, err)
				}
				// Promoting to a release at the floor still goes through.
				if _, err := fx.srv.promoteHostUpdate(t.Context(), fcRelease("v0.64.0"), "router", ch, release.SystemPromoteOptions{}); err != nil {
					t.Fatalf("promotion at the floor: %v", err)
				}
				// Switching off, unfinished, is still protected.
				if _, err := fx.st.db.Exec(`UPDATE signin_gates SET state = 'off', gen = 2`); err != nil {
					t.Fatal(err)
				}
				if _, err := fx.srv.promoteHostUpdate(t.Context(), fcRelease("v0.60.0"), "router", ch, release.SystemPromoteOptions{AllowBelowFleetForwardFloor: allow}); !errors.Is(err, errSigninFloorPromotion) {
					t.Fatalf("promotion below the floor while switching off = %v", err)
				}
				// Finished: nothing is protected, and the move goes through.
				if _, err := fx.st.db.Exec(`UPDATE signin_gates SET done_gen = 2`); err != nil {
					t.Fatal(err)
				}
				if _, err := fx.srv.promoteHostUpdate(t.Context(), fcRelease("v0.60.0"), "router", ch, release.SystemPromoteOptions{AllowBelowFleetForwardFloor: allow}); err != nil {
					t.Fatalf("promotion below the floor with no gate: %v", err)
				}
			})
		}
	}
}

// TestSigninChannelJudgeBeforeReservation: on a deployment with a host
// floor (activation reservations), a downgrade the judge refuses is
// refused before any reservation, by rollback and by promotion, so no
// activation is left held and a later publication goes through. The early
// refusal is the update door's systemFloorGate too.
func TestSigninChannelJudgeBeforeReservation(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	sfProtect(t, fx, signinFxAcctID, fx.app, "on", 1, 1)
	s, d, below := activationFixtureAt(t, "v0.63.0", "v0.61.1", "v0.30.0")
	s.store = fx.st
	held := func() int {
		t.Helper()
		o, err := d.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(o.Roster.Activations)
	}
	if _, err := s.systemFloorGate(t.Context(), "router", "stable", below.Version, true, true, true); !errors.Is(err, errSigninFloorPromotion) {
		t.Fatalf("systemFloorGate below the floor = %v, want the judge's refusal", err)
	}
	if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", true, true, true); !errors.Is(err, errSigninFloorPromotion) {
		t.Fatalf("rollback below the floor = %v, want the judge's refusal", err)
	}
	if _, err := s.promoteHostUpdate(t.Context(), below, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true}); !errors.Is(err, errSigninFloorPromotion) {
		t.Fatalf("promotion below the floor = %v, want the judge's refusal", err)
	}
	if n := held(); n != 0 {
		t.Fatalf("the refused moves left %d activation reservations", n)
	}
	// While the gate stands, a publication at the floor goes through. Its
	// release identity is published first, as a release is.
	at := sfPublishIdentity(t, s, d, fpRelease(below, "v0.64.0"))
	if p, err := s.promoteHostUpdate(t.Context(), at, "router", "stable", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.64.0" {
		t.Fatalf("promotion at the floor after the refusals = %+v, %v", p, err)
	}
}

// TestSigninChannelJudgeRaceLeavesNoReservation: a gate becomes protected
// after a downgrade's early judgement and before its publication takes the
// floors' locks. The locked judgement refuses it, and nothing of it is left
// held: the next publication at the floor, of the same channel, goes through
// with the gate still on. By promotion and by rollback.
func TestSigninChannelJudgeRaceLeavesNoReservation(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			s, d, below := activationFixtureAt(t, "v0.63.0", "v0.61.1", "v0.30.0")
			s.store = fx.st
			raced := false
			s.fleetFloorHooks.beforeLock = func() {
				raced = true
				sfProtect(t, fx, signinFxAcctID, fx.app, "on", 1, 1)
			}
			var err error
			if mode == "rollback" {
				_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", true, true, true)
			} else {
				_, err = s.promoteHostUpdate(t.Context(), below, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true})
			}
			if !raced || !errors.Is(err, errSigninFloorPromotion) {
				t.Fatalf("the downgrade = %v (raced %v), want the locked judge's refusal", err, raced)
			}
			s.fleetFloorHooks.beforeLock = nil
			o, err := d.Read(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if n := len(o.Roster.Activations); n != 0 {
				t.Errorf("the refused %s left %d activation reservations", mode, n)
			}
			at := sfPublishIdentity(t, s, d, fpRelease(below, "v0.64.0"))
			p, err := s.promoteHostUpdate(t.Context(), at, "router", "stable", release.SystemPromoteOptions{})
			if err != nil || p.Current.Version != "v0.64.0" || p.ActivationID == "" {
				t.Fatalf("the promotion at the floor after the refusal = %+v, %v", p, err)
			}
		})
	}
}

// sfPublishIdentity publishes rel's release identity, as a release does
// before any channel can move to it, and returns rel.
func sfPublishIdentity(t *testing.T, s *Server, d hostactors.Directory, rel release.SystemRelease) release.SystemRelease {
	t.Helper()
	scratch := release.NewDirStore(t.TempDir())
	if _, err := release.PromoteSystem(t.Context(), scratch, release.RootSigner(s.cfg.Key), "router", "stable", rel, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	raw, _, err := scratch.Get(t.Context(), release.SystemPointerKey("router", "stable"))
	if err != nil {
		t.Fatal(err)
	}
	if err := release.PublishSystemIdentity(t.Context(), d.Store, d.PublicKey, raw); err != nil {
		t.Fatal(err)
	}
	return rel
}

// capReads is fx's store with f run before each read of another app's record
// or hostname slot, and what it saw.
type capReads struct {
	n, running, most atomic.Int64
}

func (c *capReads) arm(fx *signinFx, f func(ctx context.Context, n int64) error) {
	st := &slowSigninStore{Store: fx.srv.cfg.Releases}
	own := provision.RecordKey(fx.acct, fx.app, fx.host)
	slow := func(ctx context.Context, key string) error {
		if key == own || !provision.IsRecordKey(key) && !strings.Contains(key, "app.") {
			return nil
		}
		now := c.running.Add(1)
		defer c.running.Add(-1)
		for most := c.most.Load(); now > most && !c.most.CompareAndSwap(most, now); most = c.most.Load() {
		}
		return f(ctx, c.n.Add(1))
	}
	st.slow.Store(&slow)
	fx.srv.cfg.Releases = st
}

// after waits d, or until ctx ends.
func after(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestSigninFloorCapSlowStore: as set runs it, on the lifetimes, the cap
// reads each of 31 other apps' records and slots once, 62 GETs, at most
// eight at a time. At 350 ms each they would take 21.7 s in a row, past set's
// 20 s. A read that fails, or ctx ending, stops the rest, and none is left
// running when the cap answers.
func TestSigninFloorCapSlowStore(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	for id := int64(100); id < 131; id++ {
		sfOtherApp(t, fx, id, "", true)
	}
	rec, etag := fx.floorRecord(t)
	on := onCtx(t, fx.srv)
	plain := fx.srv.cfg.Releases

	var c capReads
	c.arm(fx, func(ctx context.Context, _ int64) error { return after(ctx, 350*time.Millisecond) })
	ctx, cancel := context.WithTimeout(on, signinSetWithin)
	defer cancel()
	began := time.Now()
	view, ref := fx.srv.signinFloorReads(ctx, rec, etag)
	if ref != nil || view.Cap[signinFxBox] != 32 {
		t.Fatalf("31 other apps on a slow store: %+v, cap %v", ref, view.Cap)
	}
	if took := time.Since(began); took > 12*time.Second {
		t.Errorf("the floor reads took %v, want well inside 20 s", took)
	}
	if n := c.n.Load(); n != 62 {
		t.Errorf("%d GETs for 31 records, want 62", n)
	}
	if most := c.most.Load(); most < 2 || most > signinCapReads {
		t.Errorf("%d reads at a time, want 2 to %d", most, signinCapReads)
	}

	// The fifth read fails while every other waits for its context.
	fx.srv.cfg.Releases = plain
	var bad capReads
	bad.arm(fx, func(ctx context.Context, n int64) error {
		if n == 5 {
			return errors.New("the bucket refused")
		}
		<-ctx.Done()
		return ctx.Err()
	})
	began = time.Now()
	if _, ref := fx.srv.signinFloorReads(on, rec, etag); ref == nil || ref.Status != http.StatusServiceUnavailable || ref.Msg != signinDoorUnreadMsg {
		t.Fatalf("one failed read: %+v", ref)
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("one failed read ended the others after %v, want at once", took)
	}
	if n, left := bad.n.Load(), bad.running.Load(); n > signinCapReads || left != 0 {
		t.Errorf("after a failed read: %d reads begun and %d still running", n, left)
	}

	// The caller's context ends between reads: an error, never a short count.
	fx.srv.cfg.Releases = plain
	ended, stop := context.WithCancel(on)
	var cut capReads
	cut.arm(fx, func(_ context.Context, n int64) error {
		if n == 20 {
			stop()
		}
		return nil
	})
	if _, ref := fx.srv.signinFloorReads(ended, rec, etag); ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("a context that ended: %+v", ref)
	}
	if left := cut.running.Load(); left != 0 {
		t.Errorf("%d reads still running", left)
	}
}
