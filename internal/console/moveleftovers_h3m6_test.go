package console

// Hunt H3-M6, the move route. An instance never woken and moved lands on
// whatever a deleted record of the same host left at the destination: its
// source has nothing to stage, so the target's first wake restores the
// target's own prefix (activator
// TestH3M6MoveOfANeverWokenHostLandsOnTheTargetsLeftover). Every move door
// asks the shared data-transfer rule (datatransfer.go): out of sight, an
// active history that examined the destination and still covers it; in
// sight, the bucket check. The tests go through the production doors.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

func moveWhat(host, place string) string { return host + " can't move to " + place }

// msgStagedUnchecked is moveTransferRefusal's refusal of a staged move with
// no StageChecked stamp.
func msgStagedUnchecked(host, place string) string {
	return host + " was staged for " + place + " before this console checked " + place + " for data left under it. Abort the move and stage it again."
}

// moveFixture is leftoverFixture (a data bucket, this console in ie) with
// titogo's acme created in ie, where the rail checked it clean.
func moveFixture(t *testing.T, code string) (*leftoverFx, string) {
	t.Helper()
	fx := leftoverFixture(t, code)
	u := instancesURL(fx.consoleFixture, "bab", "titogo")
	m := titoManifest()
	m.Regions, m.Pool = nil, ""
	enableInstances(t, fx.consoleFixture, "titogo", m)
	if c, _, out := rawReq(t, http.MethodPost, u, fx.token, `{"host":"acme.go.tito.io","region":"ie"}`); c != http.StatusCreated {
		t.Fatalf("create = %d %s", c, out)
	}
	return fx, u + "/acme.go.tito.io/move"
}

func noMoveOnRecord(t *testing.T, fx *leftoverFx) {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move != nil {
		t.Fatalf("a refused move wrote %+v", rec.Move)
	}
}

func activeHistory(t *testing.T, fx *leftoverFx) {
	t.Helper()
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}})
}

const ukEdges = `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"data-uk","data_bucket_region":"eu-west-2","hosts":{}}`

// Active history is not enough by itself (round 2, Astra P1-2): a region
// added after activation was never examined, and a region whose data
// bucket changed since is not covered as recorded. Both are refused, with
// nothing written.
func TestH3M6ActiveHistoryMoveNeedsTheDestinationCovered(t *testing.T) {
	for _, c := range []struct {
		name string
		st   provision.HostsState
	}{
		{"region added after activation", provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie"},
			RegionTargets: []string{"box:ie-box"}}},
		{"bucket changed since", provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"},
			RegionTargets: []string{"box:uk-box", "bucket:data-uk-old"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOfflineWorld(t, oneEach...)
			w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-ie", "ie"
			forceHostsState(t, w.fx.srv, c.st)
			w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msgTransferUncovered(moveWhat(offlineHost, "uk"), "uk"))
		})
	}
}

func TestH3M6Phase1MoveOutOfSightIsRefused(t *testing.T) {
	fx, moveURL := moveFixture(t, "code-h3m6-move-p1")
	if err := fx.st.SetOperator("alice@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	enableMovesPhase1(fx.consoleFixture)
	armMoveFleet(t, fx.consoleFixture, ieBox("ie-box"), ukBox("uk-box"))
	claimFor(t, fx.consoleFixture, "acme.go.tito.io", "ie-box", "ie")
	// Phase 1 is on, so the history can never be completed here.
	want := msgTransferNeverChecked(moveWhat("acme.go.tito.io", "uk"), "uk", "acme.go.tito.io")
	code, _, out := rawReq(t, http.MethodPost, moveURL, fx.token, `{"region":"uk"}`)
	if code != http.StatusConflict || errorText(out) != want {
		t.Fatalf("move to uk = %d %s, want 409 %q", code, out, want)
	}
	noMoveOnRecord(t, fx)
	activeHistory(t, fx)
	if code, _, out := rawReq(t, http.MethodPost, moveURL, fx.token, `{"region":"uk"}`); code != http.StatusAccepted {
		t.Fatalf("move with the history active = %d %s, want 202", code, out)
	}
}

// The offline doors, start and stage: refused out of sight with nothing
// written, and admitted once the history is active and covers uk.
func TestH3M6OfflineMoveOutOfSightIsRefused(t *testing.T) {
	for _, path := range []string{"", "/stage"} {
		t.Run("door"+path, func(t *testing.T) {
			w := newOfflineWorld(t, oneEach...)
			w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-ie", "ie"
			w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusConflict,
				msgTransferUnchecked(moveWhat(offlineHost, "uk"), "uk", offlineHost))
			forceHostsState(t, w.fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}})
			w.stage()
			if path == "" {
				w.stageAnswered()
				w.ok("", `{"region":"uk"}`, provision.OfflineStopping)
			}
		})
	}
}

// fileReplicas points srv's replica reader at a directory, as
// leftoverFixture does, and returns it.
func fileReplicas(t *testing.T, srv *Server) string {
	t.Helper()
	root := t.TempDir()
	srv.cfg.HibernatePrefix = "instances"
	srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
	})
	return root
}

// A move into this console's own region gets the bucket check a create
// gets: a clean prefix admits it, a deleted record's replica refuses it.
func TestH3M6MoveIntoTheConsolesRegionIsChecked(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	dbdoortest.Replicate(t, filepath.Join(root, activator.HibernatePrefix("instances", offlineHost)), 1)
	w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict,
		msgTransferHeld(moveWhat(offlineHost, "uk"), offlineHost, "uk"))

	clean := newOfflineWorld(t, oneEach...)
	clean.fx.srv.cfg.HibernateBucket, clean.fx.srv.cfg.Region = "data-uk", "uk"
	fileReplicas(t, clean.fx.srv)
	clean.start()
}

// Which destinations are out of the rail's sight.
func TestMoveOutOfSight(t *testing.T) {
	s := &Server{}
	for _, c := range []struct {
		to, console, bucket string
		want                bool
	}{
		{"uk", "ie", "data-test", true},
		{"", "ie", "data-test", true},
		{"ie", "ie", "data-test", false},
		{"", "", "data-test", false},
		{"uk", "", "data-test", true},
		{"uk", "ie", "", false},
	} {
		s.cfg.Region, s.cfg.HibernateBucket = c.console, c.bucket
		if got := s.leftoverOutOfSight(c.to, ""); got != c.want {
			t.Errorf("move to %q on console %q (bucket %q) = %v, want %v", c.to, c.console, c.bucket, got, c.want)
		}
	}
}

// leaveStaged writes LTX files where the offline stager of move id
// pre-copies the host's replica in the target's (here, this console's)
// bucket. leaveMoves writes them at moves/<host>/, where no offline move does.
func leaveStaged(t *testing.T, root, host, id string) {
	t.Helper()
	dbdoortest.Replicate(t, filepath.Join(root, moves.OfflineReplicaPrefix(host, id)), 1)
}

func leaveMoves(t *testing.T, root, host string) {
	t.Helper()
	dbdoortest.Replicate(t, filepath.Join(root, activator.MovesPrefix(host)), 1)
}

// Round 3 (Astra P1-1, Fable P1): an offline move staged into this
// console's region finds its own pre-copy under moves/@offline/<host>/.
// Restage and start for that same staged move are admitted: only the offline
// staging is exempt. A deleted record's replica at instances/<host>, and a
// copy at moves/<host>/, which no offline move writes, still refuse.
func TestH3M6StagedMoveIntoTheConsolesRegionIsNotItsOwnLeftover(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.stage()
	leaveStaged(t, root, offlineHost, w.id) // the stager's first round
	w.ok("/stage", `{"region":"uk"}`, provision.OfflineStaging)
	w.stageAnswered()
	w.ok("", `{"region":"uk"}`, provision.OfflineStopping)
}

func TestH3M6StagedMoveStillRefusesAReplicaLeftover(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.stage()
	leaveStaged(t, root, offlineHost, w.id)
	dbdoortest.Replicate(t, filepath.Join(root, activator.HibernatePrefix("instances", offlineHost)), 1)
	w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict,
		msgTransferHeld(moveWhat(offlineHost, "uk"), offlineHost, "uk"))
}

// The exemption is the staged move's own replica and no other: one another
// move of the same host left refuses its start and its restage.
func TestStagedMoveRefusesAnotherMovesReplica(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.stage()
	leaveStaged(t, root, offlineHost, w.id)
	leaveStaged(t, root, offlineHost, "mv_zz")
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusConflict,
			msgTransferHeld(moveWhat(offlineHost, "uk"), offlineHost, "uk"))
	}
}

// brokenProbe is a file replica whose bucket cannot be listed for offline
// moves' replicas.
type brokenProbe struct{ fileProbe }

func (brokenProbe) holdsOfflineReplica(context.Context, string, string) (bool, error) {
	return false, errors.New("listing refused")
}

// A staged move whose bucket could not be listed is not admitted on what the
// rest of the check found.
func TestStagedMoveRefusesWhenItsBucketCannotBeListed(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.stage()
	w.fx.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return brokenProbe{fileProbe{lsfile.NewReplicaClient(filepath.Join(root, prefix))}}, nil
	})
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusServiceUnavailable, moveWhat(offlineHost, "uk")+": the data in uk could not be checked. Try again.")
	}
}

func TestStagedMoveStillRefusesACopyAtMovesHost(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.stage()
	leaveMoves(t, root, offlineHost)
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusConflict,
			msgTransferHeld(moveWhat(offlineHost, "uk"), offlineHost, "uk"))
	}
}

// Staging with no matching staged move on the record (an abandoned move's
// copy) is not exempt.
func TestH3M6StagingWithoutAStagedMoveRefuses(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	leaveStaged(t, root, offlineHost, "mv_x")
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusConflict,
			msgTransferHeld(moveWhat(offlineHost, "uk"), offlineHost, "uk"))
	}
}

// A staged move with no StageChecked stamp (staged by a console from before
// the rule) may sit on a deleted record's staging: its restage and start
// are refused with the abort-and-stage-again sentence, nothing written. A
// fresh stage carries the stamp (TestH3M6StagedMoveIntoTheConsolesRegionIsNotItsOwnLeftover).
func TestH3M6UnstampedStagedMoveIsRefused(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-uk", "uk"
	root := fileReplicas(t, w.fx.srv)
	w.ok("/stage", `{"region":"uk"}`, provision.OfflineStaging)
	if got := w.record().Move.StageChecked; got != provision.StageCheckedFor("uk") {
		t.Fatalf("a fresh stage stamped %q, want %q", got, provision.StageCheckedFor("uk"))
	}
	w.edit(func(rec *provision.Record) error { rec.Move.StageChecked = ""; return nil })
	leaveMoves(t, root, offlineHost) // the older stage's copy, or a deleted record's
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusConflict, msgStagedUnchecked(offlineHost, "uk"))
	}
}

// homeStageWorld is the flagship's shape (TestOfflineHomeRegion's): the
// console is the home, named ie, with a data bucket it reads, and the
// instance is in uk; the move goes into home, the record's "".
func homeStageWorld(t *testing.T) (*offlineWorld, string) {
	t.Helper()
	w := newOfflineWorldIn(t, "ie", "uk", offlineBox{Box: "home-box", Bucket: "data-ie"}, ukOff("uk-box"))
	w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-ie", ""
	return w, fileReplicas(t, w.fx.srv)
}

// treeState is every file under root with its size, for "storage unchanged".
func treeState(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if fi, err := d.Info(); err == nil && !d.IsDir() {
			fmt.Fprintf(&b, "%s %d\n", p, fi.Size())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The home region is "" on the record, and so was an absent stamp when the
// stamp was the bare destination (Astra census round 2): an unstamped
// staged move into home over leftover staging is refused with the bucket
// unchanged. A fresh home stage carries a non-empty stamp.
func TestH3M6UnstampedStagedMoveIntoHomeIsRefused(t *testing.T) {
	w, root := homeStageWorld(t)
	w.ok("/stage", `{"region":"ie"}`, provision.OfflineStaging)
	if got := w.record().Move.StageChecked; got == "" || got != provision.StageCheckedFor("") {
		t.Fatalf("a fresh home stage stamped %q, want %q", got, provision.StageCheckedFor(""))
	}
	w.edit(func(rec *provision.Record) error { rec.Move.StageChecked = ""; return nil })
	leaveMoves(t, root, offlineHost)
	before := treeState(t, root)
	for _, path := range []string{"", "/stage"} {
		w.refused(http.MethodPost, path, `{"region":"ie"}`, http.StatusConflict, msgStagedUnchecked(offlineHost, w.fx.srv.offlinePlace("")))
	}
	if treeState(t, root) != before {
		t.Fatal("a refused start or restage changed the data bucket")
	}
}

func TestH3M6FreshHomeStageStagesRestagesAndStarts(t *testing.T) {
	w, root := homeStageWorld(t)
	w.ok("/stage", `{"region":"ie"}`, provision.OfflineStaging)
	leaveStaged(t, root, offlineHost, w.record().Move.ID)
	w.id = w.ok("/stage", `{"region":"ie"}`, provision.OfflineStaging).ID
	w.stageAnswered()
	w.ok("", `{"region":"ie"}`, provision.OfflineStopping)
}
