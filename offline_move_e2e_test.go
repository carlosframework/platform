package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// offlineE2E is a real console.Server with one hibernating instance of the
// app shop in ie, an operator's CLI login, and the ie and uk boxes
// published with caps. run is moveMain for `carlos move offline <args>`
// against it; put writes a box's report where the real box writes it.
type offlineE2E struct {
	t    *testing.T
	host string
	rel  release.Store
	run  func(c context.Context, args ...string) (int, string)
	put  func(id, box, role, phase string, edit func(*moves.OfflineReport))
	// srv is the real console, for a test that reads its region names.
	srv *console.Server
	// publish writes one more box's edges file and status snapshot;
	// shared false is a box that serves only a named pool.
	publish func(box, placement, aws, bucket string, shared bool)
	// tap, when set, sees every request the console gets, its body read,
	// before the console serves it.
	tap func(method, path string, body []byte)
	// token is the operator's CLI token.
	token, url string
}

// landedAs plays a current target agent's landing: its admission record
// for the move and the seal whose evidence is evidence (written
// create-only, as the agent writes it), then its landed report with every
// landing item OK, naming that admission as the one its items were
// checked under. The open door wants both.
func (e *offlineE2E) landedAs(t *testing.T, id, box, evidence string) {
	t.Helper()
	body, err := json.Marshal(moves.OfflineAdmission{V: moves.OfflineAdmissionVersion, Host: e.host, Op: id, Box: box, Seal: evidence})
	if err != nil {
		t.Fatal(err)
	}
	// Create-only, as the agent writes it: a record already there must be
	// this very admission, or the agent withholds its report.
	key := moves.OfflineAdmissionKey(e.host, id, box)
	if _, err := e.rel.Put(context.Background(), key, body, ""); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			t.Fatal(err)
		}
		stored, _, err := e.rel.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(stored, body) {
			t.Fatalf("%s holds another admission; a current agent would withhold its landed report", key)
		}
	}
	e.put(id, box, moves.OfflineRoleTarget, moves.OfflinePhaseLanded, func(r *moves.OfflineReport) {
		r.Items = map[string]moves.Check{}
		for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
			r.Items[it.ID] = moves.Check{OK: true, Reason: "ok"}
		}
		r.Admission = evidence
	})
}

func newOfflineE2E(t *testing.T, caps []string) *offlineE2E {
	const (
		host = "acme.shop.example.com"
		addr = "paul@keymail.dev"
	)
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	if err := cst.SetOperator(addr, true); err != nil {
		t.Fatal(err)
	}
	secrets, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fp := appconfig.KeyFingerprint(secrets.PublicKey())

	var srv *console.Server
	var e *offlineE2E
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e != nil && e.tap != nil {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			e.tap(r.Method, r.URL.Path, body)
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   rel,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
		SecretsPub: base64.StdEncoding.EncodeToString(secrets.PublicKey().Bytes()),
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, _ := e2eDeviceLogin(t, ts.URL, cst, addr, "offline@laptop")
	ctx := context.Background()

	// A hibernating instance in ie, and the two regions' boxes published.
	if err := provision.PutManifest(ctx, rel, release.OpsAccount, "shop",
		provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/cli/apps/"+release.OpsAccount+"/shop/instances",
		strings.NewReader(`{"host":"`+host+`","region":"ie"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create the instance = %d", res.StatusCode)
	}
	publish := func(box, placement, aws, bucket string, shared bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"v": 1, "box": box, "box_id": box, "eip": "1.2.3.4", "region": aws, "placement": placement,
			"data_bucket": bucket, "hibernation_configured": true, "serves_shared_pool": shared,
			"accepts_inbound": true, "secrets_key_fp": fp,
			"capabilities": caps, "hosts": map[string]any{},
		})
		if _, err := rel.Put(ctx, "control/edges/"+box+".json", body, ""); err != nil {
			t.Fatal(err)
		}
		if err := status.WriteBox(ctx, rel, status.Box{Label: box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{}}); err != nil {
			t.Fatal(err)
		}
	}
	publish("ie-box", "ie", "eu-west-1", "data-ie", true)
	publish("uk-box", "uk", "eu-west-2", "data-uk", true)

	run := func(c context.Context, args ...string) (int, string) {
		var out bytes.Buffer
		deps := moveDeps{
			session: func(string) (*apiSession, error) {
				return &apiSession{c: newConsoleClient(ts.URL, token), console: ts.URL, address: addr}, nil
			},
			euid: func() int { return 1000 },
			poll: 20 * time.Millisecond,
		}
		args = append(append([]string{"offline"}, args...), "--host", host, "--account", release.OpsAccount, "--app", "shop")
		code := moveMain(c, args, &out, deps)
		return code, out.String()
	}
	put := func(id, box, role, phase string, edit func(*moves.OfflineReport)) {
		t.Helper()
		r := moves.OfflineReport{V: moves.OfflineReportVersion, Op: id, Host: host, Box: box, Role: role, Phase: phase,
			At: time.Now().UTC(), Held: true, Fenced: true, Quiesced: true}
		if edit != nil {
			edit(&r)
		}
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		key := moves.OfflineReportKey(host, id, role, box)
		_, etag, _ := rel.Get(ctx, key)
		if _, err := rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}

	e = &offlineE2E{t: t, host: host, rel: rel, run: run, put: put, srv: srv, publish: publish, token: token, url: ts.URL}
	return e
}

// offlineResult is one `carlos move offline` run: its exit code and output.
type offlineResult struct {
	code int
	out  string
}

// record is the instance's record, as the store holds it now.
func (e *offlineE2E) record() *provision.Record {
	e.t.Helper()
	rec, err := provision.GetRecord(context.Background(), e.rel, release.OpsAccount, "shop", e.host)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// stage runs `stage`, which waits for its round, and plays the stager once
// the record carries a request later than after: one good round, answering
// that request.
func (e *offlineE2E) stage(after time.Time) (string, offlineResult) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan offlineResult, 1)
	go func() {
		code, out := e.run(ctx, "stage", "--to", "uk")
		done <- offlineResult{code, out}
	}()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	var id string
	for id == "" {
		select {
		case <-poll.C:
			if m := e.record().Move; m != nil && m.StagedAt != nil && m.StagedAt.After(after) {
				id = m.ID
			}
		case r := <-done:
			e.t.Fatalf("stage ended before its request, exit %d:\n%s", r.code, r.out)
		}
	}
	e.put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseStaged, func(r *moves.OfflineReport) {
		r.Held, r.Fenced, r.Quiesced = false, false, false
		r.StageRequest = *e.record().Move.StagedAt
		r.ReplicaObjects, r.ReplicaBytes, r.StagedObjects, r.StagedBytes = 288, 72_000_000, 288, 72_000_000
	})
	select {
	case r := <-done:
		return id, r
	case <-time.After(20 * time.Second):
		e.t.Fatal("stage never finished")
	}
	return "", offlineResult{}
}

// TestMoveOfflineAgainstTheRealDoors drives `carlos move offline start` and
// `status` through moveMain against a real console.Server: the stub tests
// type the status view by hand, and this one ties the CLI's view structs to
// the JSON the console writes (next, waiting, failed, items, reports, left).
// The boxes are played by reports written where the real boxes write them.
func TestMoveOfflineAgainstTheRealDoors(t *testing.T) {
	e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
	host, run, put := e.host, e.run, e.put
	ctx := context.Background()

	// The start needs a good stage.
	id, st := e.stage(time.Time{})
	if st.code != 0 {
		t.Fatalf("stage exit %d:\n%s", st.code, st.out)
	}

	// start waits for the source box; it runs on while the test plays it.
	ctxStart, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := make(chan offlineResult, 1)
	go func() {
		code, out := run(ctxStart, "start", "--to", "uk")
		started <- offlineResult{code, out}
	}()
	stopping := false
	for deadline := time.Now().Add(20 * time.Second); !stopping && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		stopping = e.record().Move.State == provision.OfflineStopping
	}
	if !stopping {
		t.Fatal("start never moved the record")
	}

	// status, before the box has reported: the state first, then the
	// block with the console's own waiting sentence, then the items.
	code, out := run(ctx, "status")
	wantWait := "Waiting for ie-box in ie to confirm it has stopped " + host + ". " + host + " is offline."
	if !strings.HasPrefix(out, "Stopping\n  move        "+id+", ie to uk\n  offline     ") {
		t.Errorf("status does not lead with the state and the move:\n%s", out)
	}
	wantLines(t, out, "  waiting     "+wantWait, "  forward     carlos move offline seal --host "+host+", when ready",
		"  back        carlos move offline abort --host "+host, "Item class is ok.", "Item db is waiting.")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}

	// The box reports, as the source and as the stager; start's next poll
	// sees next == seal.
	put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseStopped, nil)
	put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseStopped, nil)
	select {
	case r := <-started:
		if r.code != 0 {
			t.Fatalf("start exit %d:\n%s", r.code, r.out)
		}
		wantLines(t, r.out, "Moving "+host+" from ie to uk.", host+" is offline from now until the move opens or is aborted.",
			"Every box in ie has stopped "+host+". Run carlos move offline seal --host "+host+" to copy it.")
	case <-time.After(20 * time.Second):
		t.Fatal("start never finished")
	}
	code, out = run(ctx, "status")
	wantLines(t, out, "  forward     carlos move offline seal --host "+host, "ie-box is stopped as the source.")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}

	// A target that says it failed sets the view's failed flag and its check.
	put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseFailed, func(r *moves.OfflineReport) {
		r.Items = map[string]moves.Check{"config": {OK: false, Reason: "the app settings differ"}}
	})
	code, out = run(ctx, "status")
	if code != 4 {
		t.Fatalf("status of a failed move exit %d, want 4:\n%s", code, out)
	}
	wantLines(t, out, "uk could not take "+host+": the app settings differ. Run carlos move offline abort --host "+host+" to move it back.")

	// A source box that left a path in place says so, with its reason.
	put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseParked, func(r *moves.OfflineReport) {
		r.Retired = []moves.RetiredPath{{Path: "/opt/carlos/live/" + host, Action: moves.RetiredLeft, Reason: "a root-owned directory"}}
	})
	_, out = run(ctx, "status")
	wantLines(t, out, "ie-box left /opt/carlos/live/"+host+" in place: a root-owned directory.")
}

// TestMoveOfflineStageAgainstTheRealDoors drives stage, status, start and
// abort of a staged move through moveMain against a real console.Server,
// tying the CLI's stage view to the JSON the console writes. The stager is
// played by its report, written for the stage request the record carries.
func TestMoveOfflineStageAgainstTheRealDoors(t *testing.T) {
	e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
	host, ctx := e.host, context.Background()
	record := e.record
	stage := e.stage
	staging := "Staging " + host + " in uk. " + host + " keeps serving while the data is copied."
	ready := host + " keeps serving. Run carlos move offline start --host " + host + " --to uk when you are ready to take it offline."
	id, r := stage(time.Time{})
	if r.code != 0 {
		t.Fatalf("stage exit %d:\n%s", r.code, r.out)
	}
	wantLines(t, r.out, staging, ready)
	if !strings.Contains(r.out, "Staged 288 of 288 objects for "+host+" in uk (72.0 of 72.0 MB) at ") {
		t.Fatalf("stage output lacks the progress line:\n%s", r.out)
	}
	// Again: a new request, answered by a new round.
	first := *record().Move.StagedAt
	if id2, r := stage(first); r.code != 0 || id2 != id {
		t.Fatalf("second stage exit %d (move %s, want %s):\n%s", r.code, id2, id, r.out)
	}
	code, out := e.run(ctx, "status")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}
	wantLines(t, out, "Staging", "  forward     carlos move offline start --host "+host+" --to uk")
	wantNoLine(t, out, staging, ready, "  offline ")

	// abort from staging: the staged copy goes, then finish.
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	aborted := make(chan offlineResult, 1)
	go func() {
		code, out := e.run(actx, "abort")
		aborted <- offlineResult{code, out}
	}()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && record().Move.State != provision.OfflineReverting; time.Sleep(10 * time.Millisecond) {
	}
	e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseReverted, func(r *moves.OfflineReport) { r.Held = false })
	// The pinned stager says the staged copy is gone: the finish waits for it.
	e.put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseReverted, func(r *moves.OfflineReport) { r.Held, r.Fenced, r.Quiesced = false, false, false })
	select {
	case r := <-aborted:
		if r.code != 3 {
			t.Fatalf("abort exit %d:\n%s", r.code, r.out)
		}
		wantLines(t, r.out, "Removing the staged copy of "+host+" from uk.",
			"The staged copy of "+host+" is removed. Run carlos move offline finish --host "+host+" to end the move.")
	case <-time.After(20 * time.Second):
		t.Fatal("abort never finished")
	}
	if code, out := e.run(ctx, "finish"); code != 3 {
		t.Fatalf("finish exit %d:\n%s", code, out)
	}
	if rec := record(); rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != provision.OfflineOutcomeAborted || rec.LastMove.OfflineS != 0 {
		t.Fatalf("after finish: %+v %+v", rec.Move, rec.LastMove)
	}
}

// TestMoveOfflineNamesRegionsThroughTheRealDoors (spec rev 5 §5 row 26;
// Astra plan finding 4): with the real console's name map read, the CLI's
// own sentence and the console's waiting sentence, which the CLI prints as
// the console wrote it, both name the regions by label.
func TestMoveOfflineNamesRegionsThroughTheRealDoors(t *testing.T) {
	e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
	ctx := context.Background()
	if !e.srv.LoadRegionNames(ctx) {
		t.Fatal("the console did not read its region names")
	}
	if _, r := e.stage(time.Time{}); r.code != 0 {
		t.Fatalf("stage exit %d:\n%s", r.code, r.out)
	}
	ctxStart, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		e.run(ctxStart, "start", "--to", "uk") // waits for the source box; stopped below
		close(done)
	}()
	moved := false
	for deadline := time.Now().Add(20 * time.Second); !moved && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		moved = e.record().Move.State == provision.OfflineStopping
	}
	if !moved {
		t.Fatal("start never moved the record")
	}
	code, out := e.run(ctx, "status")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}
	wantLines(t, out,
		"Stopping",
		"  waiting     Waiting for ie-box in Dublin (IE) to confirm it has stopped "+e.host+". "+e.host+" is offline.")
	if !strings.Contains(out, ", Dublin (IE) to London (UK)\n") {
		t.Errorf("the move row does not name the regions by label:\n%s", out)
	}
	cancel()
	<-done
}

// TestMoveOfflineFlipStepsOverAPoolBox (amadan #413, Astra round 1 finding
// 2): uk also holds uk-a-pool, a box that serves only a named pool, and its
// target report says it failed (it never gets the row). Through moveMain
// against the real console, flip follows the landing past that report to
// next == open and exits 0, and status says the move is ready to open: the
// console returns only the reports of targets that can hold the row, so the
// CLI, old or new, never reads the pool box's. The sealer, the source and
// the target are played by their reports, and the target's landed
// transition is written while flip polls.
func TestMoveOfflineFlipStepsOverAPoolBox(t *testing.T) {
	e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
	e.publish("uk-a-pool", "uk", "eu-west-2", "data-uk", false)
	host, rel, ctx := e.host, e.rel, context.Background()
	const id = "mv_abcdefghijklmnopqrstuvwxyz"
	move := func(mut func(*provision.Record) error) {
		t.Helper()
		if _, err := provision.SetRecordMove(ctx, rel, release.OpsAccount, "shop", host, mut); err != nil {
			t.Fatal(err)
		}
	}
	sealed := map[string]moves.Check{}
	for _, it := range moves.OfflineSourced() {
		sealed[it.ID] = moves.Check{OK: true, Reason: "ok"}
	}
	move(provision.OfflineStart(id, "ie", "uk", "paul@keymail.dev", time.Now()))
	move(provision.OfflineSeal(id, "ie-box", []string{"ie-box"}))
	seal, err := json.Marshal(moves.OfflineReport{V: moves.OfflineReportVersion, Op: id, Host: host, Box: "ie-box", Role: moves.OfflineRoleSealer,
		Phase: moves.OfflinePhaseSealed, At: time.Now().UTC(), Items: sealed, FinalTXID: 7, TombstoneOwner: moves.TombstoneOwner(id)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Put(ctx, moves.OfflineSealKey(host, id), seal, ""); err != nil {
		t.Fatal(err)
	}
	evidence := moves.OfflineSealEvidence(host, id, seal)
	move(provision.OfflineSealedBy(id, "ie-box", provision.MoveSource{FinalTXID: 7, Evidence: evidence}))
	e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseStopped, nil)
	e.put(id, "ie-box", moves.OfflineRoleSealer, moves.OfflinePhaseSealed, func(r *moves.OfflineReport) {
		r.Items, r.TombstoneOwner, r.TombstoneUntil = sealed, moves.TombstoneOwner(id), time.Now().Add(moves.TombstoneTTL)
	})
	e.landedAs(t, id, "uk-box", evidence)
	e.put(id, "uk-a-pool", moves.OfflineRoleTarget, moves.OfflinePhaseFailed, func(r *moves.OfflineReport) {
		r.Held, r.Fenced, r.Quiesced = false, false, false
		r.Items = map[string]moves.Check{}
		for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
			r.Items[it.ID] = moves.Check{Reason: "not checked: the row is not held for this move"}
		}
	})

	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type result struct {
		code int
		out  string
	}
	flipped := make(chan result, 1)
	go func() {
		code, out := e.run(fctx, "flip")
		flipped <- result{code, out}
	}()
	// flip polls the landing; a few polls later the target says landed.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		rec, err := provision.GetRecord(ctx, rel, release.OpsAccount, "shop", host)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Move != nil && rec.Move.State == provision.OfflineLanding {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("flip never moved the record")
		}
	}
	time.Sleep(100 * time.Millisecond)
	move(provision.OfflineLandedBy(id, "uk"))
	ready := "uk holds everything " + host + " needs. Nothing is served yet. Run carlos move offline open --host " + host + " to serve it from uk."
	select {
	case r := <-flipped:
		if r.code != 0 {
			t.Fatalf("flip exit %d:\n%s", r.code, r.out)
		}
		wantLines(t, r.out, ready)
		wantNoLine(t, r.out, "could not take")
	case <-time.After(25 * time.Second):
		t.Fatal("flip never finished")
	}
	code, out := e.run(ctx, "status")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}
	wantLines(t, out, "Ready to open", "  forward     carlos move offline open --host "+host)
	wantNoLine(t, out, "could not take", "uk-a-pool")
}

// offlineBoxScript plays ie-box (source, stager and sealer) and uk-box
// (target) for `carlos move offline run` against the real console: on each
// serial bump the console makes, it does the boxes' work for the record's
// state once, writing the reports and the box transitions (sealed, landed)
// where and how the real boxes write them. Nothing else wakes it, so a
// move only goes on when a door announced it.
type offlineBoxScript struct {
	t      *testing.T
	e      *offlineE2E
	failIn string // the state whose box work reports failed
	serial int64  // the serial the boxes last acted on
	// targetDies: uk-box is lost once the move goes back. It never undoes its
	// landing, and its last reports are an hour old.
	targetDies bool
	wakes      int
}

func (b *offlineBoxScript) record() *provision.Record {
	b.t.Helper()
	rec, err := provision.GetRecord(context.Background(), b.e.rel, release.OpsAccount, "shop", b.e.host)
	if err != nil {
		b.t.Fatal(err)
	}
	return rec
}

// poll is the boxes' fast-converge read of the serial: a bump since the
// last one runs their work once.
func (b *offlineBoxScript) poll() {
	b.t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), b.e.rel)
	if err != nil {
		b.t.Fatal(err)
	}
	if doc.Serial == b.serial {
		return
	}
	b.serial = doc.Serial
	b.wakes++
	b.work()
}

// work is one pass of both boxes over the record as it stands.
func (b *offlineBoxScript) work() {
	t := b.t
	t.Helper()
	ctx := context.Background()
	rec := b.record()
	mv := rec.Move
	if mv == nil {
		return
	}
	id, host := mv.ID, b.e.host
	failed := mv.State == b.failIn
	sealed := map[string]moves.Check{}
	for _, it := range moves.OfflineSourced() {
		sealed[it.ID] = moves.Check{OK: true, Reason: "ok"}
	}
	landed := map[string]moves.Check{}
	for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
		landed[it.ID] = moves.Check{OK: true, Reason: "ok"}
	}
	notHeld := func(r *moves.OfflineReport) { r.Held, r.Fenced, r.Quiesced = false, false, false }
	switch mv.State {
	case provision.OfflineStaging:
		b.e.put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseStaged, func(r *moves.OfflineReport) {
			notHeld(r)
			r.StageRequest = *mv.StagedAt
			r.ReplicaObjects, r.ReplicaBytes, r.StagedObjects, r.StagedBytes, r.RoundObjects, r.RoundBytes = 288, 72_000_000, 288, 72_000_000, 3, 4096
			if failed {
				r.Phase, r.StageError = moves.OfflinePhaseFailed, "the replica could not be listed"
			}
		})
	case provision.OfflineStopping:
		b.e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseStopped, nil)
		if mv.StagedAt != nil {
			b.e.put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseStopped, notHeld)
		}
	case provision.OfflineSealing:
		if failed {
			b.e.put(id, "ie-box", moves.OfflineRoleSealer, moves.OfflinePhaseFailed, func(r *moves.OfflineReport) {
				r.Items = map[string]moves.Check{"db": {Reason: "the final copy did not verify"}}
			})
			return
		}
		seal, err := json.Marshal(moves.OfflineReport{V: moves.OfflineReportVersion, Op: id, Host: host, Box: "ie-box", Role: moves.OfflineRoleSealer,
			Phase: moves.OfflinePhaseSealed, At: time.Now().UTC(), Items: sealed, FinalTXID: 7, TombstoneOwner: moves.TombstoneOwner(id)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.e.rel.Put(ctx, moves.OfflineSealKey(host, id), seal, ""); err != nil {
			t.Fatal(err)
		}
		b.e.put(id, "ie-box", moves.OfflineRoleSealer, moves.OfflinePhaseSealed, func(r *moves.OfflineReport) {
			r.Items, r.TombstoneOwner, r.TombstoneUntil = sealed, moves.TombstoneOwner(id), time.Now().Add(moves.TombstoneTTL)
		})
		b.e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseStopped, nil)
		if _, err := provision.SetRecordMove(ctx, b.e.rel, release.OpsAccount, "shop", host,
			provision.OfflineSealedBy(id, "ie-box", provision.MoveSource{FinalTXID: 7, Evidence: moves.OfflineSealEvidence(host, id, seal)})); err != nil {
			t.Fatal(err)
		}
	case provision.OfflineLanding:
		if failed {
			b.e.put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseFailed, func(r *moves.OfflineReport) {
				r.Items = map[string]moves.Check{"config": {OK: false, Reason: "the app settings differ"}}
			})
			return
		}
		if mv.Source == nil || mv.Source.Evidence == "" {
			t.Fatal("fixture: landing with no seal evidence on the record")
		}
		b.e.landedAs(t, id, "uk-box", mv.Source.Evidence)
		if _, err := provision.SetRecordMove(ctx, b.e.rel, release.OpsAccount, "shop", host, provision.OfflineLandedBy(id, "uk")); err != nil {
			t.Fatal(err)
		}
	case provision.OfflineOpen:
		b.e.put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseOpened, func(r *moves.OfflineReport) { notHeld(r); r.Items = landed })
		b.e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseParked, nil)
	case provision.OfflineFinishing:
		b.e.put(id, "ie-box", moves.OfflineRoleSealer, moves.OfflinePhaseLifted, notHeld)
		b.e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseGone, notHeld)
	case provision.OfflineReverting:
		b.e.put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseReverted, notHeld)
		// A target that reported undoes its landing too, and the finish
		// waits for it (amadan #2197).
		if b.targetDies {
			long := time.Now().Add(-time.Hour)
			b.e.put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseLanded, func(r *moves.OfflineReport) { r.At, r.Lands = long, []string{"/data/" + host} })
			if err := status.WriteBox(ctx, b.e.rel, status.Box{Label: "uk-box", GeneratedAt: long, Metrics: &status.BoxMetrics{}}); err != nil {
				t.Fatal(err)
			}
		} else if _, _, err := b.e.rel.Get(ctx, moves.OfflineReportKey(host, id, moves.OfflineRoleTarget, "uk-box")); err == nil {
			b.e.put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseReverted, notHeld)
		}
		if mv.Sealer != "" {
			b.e.put(id, "ie-box", moves.OfflineRoleSealer, moves.OfflinePhaseReverted, notHeld)
		}
		if mv.StagedAt != nil {
			b.e.put(id, "ie-box", moves.OfflineRoleStager, moves.OfflinePhaseReverted, notHeld)
		}
	}
}

// runOffline runs `carlos move offline run --to uk <args>` through moveMain
// against the real console, the boxes woken by its serial between polls.
// The run's clock is virtual: each poll is 2 s of it and no wall time.
func (e *offlineE2E) runOffline(t *testing.T, boxes *offlineBoxScript, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	clock := time.Now()
	deps := moveDeps{
		session: func(string) (*apiSession, error) {
			return &apiSession{c: newConsoleClient(e.url, e.token), console: e.url, address: "paul@keymail.dev"}, nil
		},
		euid: func() int { return 1000 },
		poll: time.Millisecond,
		now:  func() time.Time { return clock },
		after: func(d time.Duration) <-chan time.Time {
			clock = clock.Add(d)
			boxes.poll()
			fired := make(chan time.Time, 1)
			fired <- clock
			return fired
		},
		probe: func(_ context.Context, url string) (int, bool) {
			if url != "https://"+e.host+"/" {
				t.Errorf("probed %q", url)
			}
			return 200, true
		},
		interrupts: func(func()) func() { return func() {} },
	}
	args = append(append([]string{"offline", "run", "--to", "uk"}, args...), "--host", e.host, "--account", release.OpsAccount, "--app", "shop")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	code := moveMain(ctx, args, &out, deps)
	return code, out.String()
}

// offlineRunPosts taps the console for the POSTs the run sends, as
// "<door> <id>" (door "start" for the offline door itself).
func offlineRunPosts(e *offlineE2E) *[]string {
	var posts []string
	base := "/api/cli/apps/" + release.OpsAccount + "/shop/instances/" + e.host + "/move/offline"
	e.tap = func(method, path string, body []byte) {
		if method != http.MethodPost || !strings.HasPrefix(path, base) {
			return
		}
		door := strings.TrimPrefix(strings.TrimPrefix(path, base), "/")
		if door == "" {
			door = "start"
		}
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(body, &b)
		posts = append(posts, strings.TrimSpace(door+" "+b.ID))
	}
	return &posts
}

// TestMoveOfflineRunAgainstTheRealDoors (plan 2026-11-15-offline-move-run,
// Task 7): `carlos move offline run` through moveMain carries a move from
// nothing to done against a real console.Server, the boxes played by the
// reports they write and woken only by the doors' serial bumps. A failure
// the target reports before open ends in abort, finish and exit 3, with
// open never sent.
func TestMoveOfflineRunAgainstTheRealDoors(t *testing.T) {
	ctx := context.Background()
	t.Run("done", func(t *testing.T) {
		e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
		posts := offlineRunPosts(e)
		boxes := &offlineBoxScript{t: t, e: e}
		code, out := e.runOffline(t, boxes)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		rec, err := provision.GetRecord(ctx, e.rel, release.OpsAccount, "shop", e.host)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != provision.OfflineOutcomeDone || rec.Region != "uk" {
			t.Fatalf("after the run: region %q, move %+v, last %+v", rec.Region, rec.Move, rec.LastMove)
		}
		id := rec.LastMove.ID
		want := []string{"stage", "start " + id, "seal " + id, "flip " + id, "open " + id, "finish " + id, "finish " + id}
		if strings.Join(*posts, ",") != strings.Join(want, ",") {
			t.Fatalf("POSTs %q, want %q\n%s", *posts, want, out)
		}
		wantLines(t, out, "Moving "+e.host+" from ie to uk. Move "+id+".")
		if !strings.Contains(out, "Moved. "+e.host+" is served from uk.") {
			t.Fatalf("no moved line:\n%s", out)
		}
		for _, verb := range []string{"stage", "start", "seal", "flip", "open", "finish"} {
			if !strings.Contains(out, "  "+verb+strings.Repeat(" ", 7-len(verb))+"  sent, accepted") {
				t.Errorf("no %s line:\n%s", verb, out)
			}
		}
		if _, _, err := e.rel.Get(ctx, moves.OfflineActiveKey); err == nil {
			t.Error("the one-move lock is still held after finish")
		}
	})
	// A box that reports failed before open: the stager's round, the
	// sealer's copy, the target's landing.
	for _, c := range []struct {
		state, said string
		doors       []string
	}{
		{provision.OfflineStaging, "", []string{"stage", "abort", "finish"}},
		{provision.OfflineSealing, "", []string{"stage", "start", "seal", "abort", "finish"}},
		{provision.OfflineLanding, "  abort    uk could not start " + "acme.shop.example.com" + ": the app settings differ. Moving it back to ie.", []string{"stage", "start", "seal", "flip", "abort", "finish"}},
	} {
		t.Run("a box fails in "+c.state, func(t *testing.T) {
			e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
			posts := offlineRunPosts(e)
			boxes := &offlineBoxScript{t: t, e: e, failIn: c.state}
			code, out := e.runOffline(t, boxes)
			if code != 3 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			rec, err := provision.GetRecord(ctx, e.rel, release.OpsAccount, "shop", e.host)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != provision.OfflineOutcomeAborted || rec.Region != "ie" {
				t.Fatalf("after the run: region %q, move %+v, last %+v", rec.Region, rec.Move, rec.LastMove)
			}
			id := rec.LastMove.ID
			want := []string{"stage"}
			for _, d := range c.doors[1:] {
				want = append(want, d+" "+id)
			}
			if strings.Join(*posts, ",") != strings.Join(want, ",") {
				t.Fatalf("POSTs %q, want %q\n%s", *posts, want, out)
			}
			wantLines(t, out, e.host+" is back in ie and serving. Nothing was lost.")
			if c.state == provision.OfflineSealing {
				wantLines(t, out, "  abort    Moving it back to ie.")
			}
			if strings.Contains(out, "Run carlos move offline abort") || strings.Contains(out, "Run carlos move offline stage") {
				t.Fatalf("run told the operator to do what it does itself:\n%s", out)
			}
			if c.said != "" && !strings.Contains(out, c.said) {
				t.Fatalf("the box's reason is not said:\n%s", out)
			}
		})
	}
}

// amadan #2197: the target dies during its landing and `run` brings the move
// back by itself. It ends saying what the box may still hold, whether the
// answer to its finish reached it or not, and status says it afterwards.
func TestMoveOfflineRunNamesWhatADeadTargetMayHold(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("finish reply lost %v", lost), func(t *testing.T) {
			e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-3", "offline-stage-3"})
			dropped := 0
			if lost {
				real, err := url.Parse(e.url)
				if err != nil {
					t.Fatal(err)
				}
				proxy := httputil.NewSingleHostReverseProxy(real)
				proxy.ModifyResponse = func(r *http.Response) error {
					if strings.HasSuffix(r.Request.URL.Path, "/finish") && r.StatusCode == http.StatusAccepted {
						dropped++
						return errors.New("lost")
					}
					return nil
				}
				proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
				srv := httptest.NewServer(proxy)
				t.Cleanup(srv.Close)
				e.url = srv.URL
			}
			code, out := e.runOffline(t, &offlineBoxScript{t: t, e: e, failIn: provision.OfflineLanding, targetDies: true})
			_, id, _ := strings.Cut(out, "Move mv_")
			id, _, _ = strings.Cut(id, ".")
			want := "uk-box may still hold /data/" + e.host + " from move mv_" + id + ": the box did not confirm the abort, so check it by hand."
			if code != moveExitRolled || id == "" || strings.Count(out, want) != 1 || (dropped != 0) != lost {
				t.Fatalf("exit %d, %d replies dropped:\n%s", code, dropped, out)
			}
			if _, out := e.run(context.Background(), "status"); !strings.Contains(out, want) {
				t.Fatalf("status afterwards:\n%s", out)
			}
		})
	}
}
