package console

// The live copy view (stateless replicas Plan 4, Task 3 as trimmed by R17):
// per-copy rows on the list door, the app overview's "N of M copies
// running", a run and a session that start exactly once with two assigned
// boxes, and a restart that refuses an app with more than one copy. Every
// test goes through the real console (the interactive fixture's NewServer)
// with bah's shop.example.com on bah's fleet home (ixFleetWorld), b1 and b2
// both active. The hub's live table is the test hook replicaHealth.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/status"
)

// replicaViewFx is bah's shop with shop.example.com assigned to b1 and b2
// of fleet home (desired copies desired), both boxes active and reporting
// the host awake with both copies running, as the five-minute report would
// say. It returns the fixture, the boxes' bearers, and the record.
func replicaViewFx(t *testing.T, code string, desired int) (*interactiveFx, string, string, provision.Record) {
	t.Helper()
	fx := newIxFx(t, code)
	b1, b2, _ := ixFleetWorld(t, fx, fx.acct)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	replaceRecord(t, fx, func(r *provision.Record) {
		r.RecordSeq++
		r.ReplicaAssignment = &replicas.Assignment{Revision: r.RecordSeq, Desired: desired, Boxes: []string{"b1", "b2"}}
	})
	rec, _ := ixRecord(t, fx, ixHost)
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	// The status report claims both copies running and the host awake on
	// both boxes. Nothing below may believe it over the hub.
	for _, box := range []string{"b1", "b2"} {
		b := status.Box{GeneratedAt: time.Now().Add(time.Second), Label: box,
			Metrics: &status.BoxMetrics{Release: "v" + release.RootfsLifecycleFloor.String(),
				Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
					ixHost: {Account: fx.acct, App: "shop", Installed: "v1", Serving: "v1", Awake: true}}},
				ReplicaCopies: map[string][]replicas.Copy{ixHost: {
					{Host: ixHost, Account: fx.acct, App: "shop", Fleet: "home", Box: "b1", Incarnation: inc, AssignmentRevision: rec.ReplicaAssignment.Revision, State: "running", Healthy: true},
					{Host: ixHost, Account: fx.acct, App: "shop", Fleet: "home", Box: "b2", Incarnation: inc, AssignmentRevision: rec.ReplicaAssignment.Revision, State: "running", Healthy: true},
				}}}}
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/home/"), b); err != nil {
			t.Fatal(err)
		}
	}
	return fx, b1, b2, rec
}

// hubCopy is the hub's reading of rec's copy on box.
func hubCopy(rec provision.Record, box, state string, healthy bool, version string, running, declared int) replicas.Copy {
	inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	return replicas.Copy{Host: rec.Host, Account: rec.Account, App: rec.App, Fleet: "home", Box: box, BootID: "boot-" + box,
		Incarnation: inc, AssignmentRevision: rec.ReplicaAssignment.Revision, Generation: 3, Version: version,
		Digest: strings.Repeat("ab", 32), State: state, Healthy: healthy, ObservedAt: time.Now(),
		WorkersRunning: running, WorkersDeclared: declared, Socket: "/run/carlos/sockets/x.sock"}
}

// hubSays makes the hub's live table copies of rec, or err.
func hubSays(fx *interactiveFx, rec provision.Record, err error, copies ...replicas.Copy) {
	inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	fx.srv.replicaHealth = func(context.Context) (map[string]replicas.Snapshot, error) {
		if err != nil {
			return nil, err
		}
		return map[string]replicas.Snapshot{rec.Host: {Host: rec.Host, Account: rec.Account, App: rec.App, Incarnation: inc,
			Revision: rec.ReplicaAssignment.Revision, Desired: rec.ReplicaAssignment.Desired, Copies: copies}}, nil
	}
}

// listedCopy is the wire shape of one copy on the list door.
type listedCopy struct {
	Box             string `json:"box"`
	Version         string `json:"version"`
	State           string `json:"state"`
	Healthy         bool   `json:"healthy"`
	WorkersRunning  int    `json:"workers_running"`
	WorkersDeclared int    `json:"workers_declared"`
	BootID          string `json:"boot_id"`
}

type listedInstance struct {
	Host          string          `json:"host"`
	Health        string          `json:"health"`
	DesiredCopies int             `json:"desired_copies"`
	Copies        []listedCopy    `json:"copies"`
	Raw           json.RawMessage `json:"-"`
}

// listShop lists shop through the list door as alice, with query q.
func listShop(t *testing.T, fx *interactiveFx, q string) (rows []listedInstance, raw string) {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodGet, instancesURL(fx.consoleFixture, fx.acct, "shop")+q, fx.alice, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, raw)
	}
	var out struct {
		Instances []listedInstance `json:"instances"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("list body %s: %v", raw, err)
	}
	return out.Instances, raw
}

// onlyShopHost is the one listed object for ixHost.
func onlyShopHost(t *testing.T, rows []listedInstance) listedInstance {
	t.Helper()
	var found []listedInstance
	for _, r := range rows {
		if r.Host == ixHost {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d objects for %s, want one host object: %+v", len(found), ixHost, rows)
	}
	return found[0]
}

// copiesLine is the overview's copies line for shop, as paul sees it.
func copiesLine(t *testing.T, fx *interactiveFx, browser *http.Client) string {
	t.Helper()
	fx.srv.boxReports.invalidate()
	status, loc, body := get(t, browser, fx.ts.URL+"/a/"+fx.acct+"/apps/shop")
	if status != http.StatusOK {
		t.Fatalf("overview = %d -> %q\n%s", status, loc, body)
	}
	return runningTile(t, body)
}

func TestReplicaVisibilityPrefersLiveHealth(t *testing.T) {
	fx, _, _, rec := replicaViewFx(t, "code-rv-live", 2)
	browser := signInPaul(t, fx.consoleFixture)

	// The report says two running; the hub says b2 is down.
	hubSays(fx, rec, nil,
		hubCopy(rec, "b1", "running", true, "v2", 2, 2),
		hubCopy(rec, "b2", "down", false, "v1", 0, 2))
	got := onlyShopHost(t, mustList(t, fx))
	if got.DesiredCopies != 2 || len(got.Copies) != 2 {
		t.Fatalf("listed %+v, want two copies of two", got)
	}
	if c := got.Copies[0]; c.Box != "b1" || c.State != "running" || !c.Healthy || c.Version != "v2" || c.BootID != "" {
		t.Fatalf("b1 %+v, want running and healthy on v2, with no boot id", c)
	}
	if c := got.Copies[1]; c.Box != "b2" || c.State != "down" || c.Healthy {
		t.Fatalf("b2 %+v, want down and not healthy, whatever the report says", c)
	}
	if got.Health != "Running" {
		t.Fatalf("health %q, want Running while one copy is", got.Health)
	}
	if tile := copiesLine(t, fx, browser); !strings.Contains(tile, "1 of 2 copies running") {
		t.Fatalf("overview tile, want 1 of 2 copies running:\n%s", tile)
	}

	// No hub reading: every copy unknown, never two healthy.
	hubSays(fx, rec, errNoHubReading)
	got = onlyShopHost(t, mustList(t, fx))
	for _, c := range got.Copies {
		if c.State != "unknown" || c.Healthy {
			t.Fatalf("copy %+v with no hub reading, want unknown and not healthy", c)
		}
	}
	if got.Health != healthUnknown {
		t.Fatalf("health %q with no hub reading, want %q", got.Health, healthUnknown)
	}
	tile := copiesLine(t, fx, browser)
	if strings.Contains(tile, "copies running") || !strings.Contains(tile, "2 of 2 copies have unknown status; 0 are known to be running") {
		t.Fatalf("overview tile with no hub reading, want every copy unknown and no running count:\n%s", tile)
	}

	// One copy read, one not: the known one is counted, the other unknown.
	hubSays(fx, rec, nil, hubCopy(rec, "b1", "running", true, "v2", 2, 2))
	if tile := copiesLine(t, fx, browser); strings.Contains(tile, "copies running") || !strings.Contains(tile, "1 of 2 copies have unknown status; 1 are known to be running") {
		t.Fatalf("overview tile with one copy unread:\n%s", tile)
	}

	// A reading for another lifetime, revision, account or fleet is not
	// this record's: unknown again.
	for name, mutate := range map[string]func(*replicas.Copy){
		"lifetime": func(c *replicas.Copy) { c.Incarnation = strings.Repeat("0", 64) },
		"revision": func(c *replicas.Copy) { c.AssignmentRevision++ },
		"account":  func(c *replicas.Copy) { c.Account = "baj" },
		"fleet":    func(c *replicas.Copy) { c.Fleet = "away" },
		"box":      func(c *replicas.Copy) { c.Box = "b9" },
	} {
		a, b := hubCopy(rec, "b1", "running", true, "v2", 2, 2), hubCopy(rec, "b2", "running", true, "v2", 2, 2)
		mutate(&a)
		mutate(&b)
		hubSays(fx, rec, nil, a, b)
		got = onlyShopHost(t, mustList(t, fx))
		for _, c := range got.Copies {
			if c.Healthy || c.State != "unknown" {
				t.Fatalf("%s: copy %+v from a reading that is not this record's", name, c)
			}
		}
	}
}

// A copy the hub reads starting (never passed, inside its cap; #1061) is
// listed as starting and counts as an unknown copy, never a failed one: an
// instance whose other copy failed reads that it cannot tell, not Not
// responding, and the overview says the copy's status is unknown.
func TestReplicaVisibilityStartingIsNotFailed(t *testing.T) {
	fx, _, _, rec := replicaViewFx(t, "code-rv-starting", 2)
	browser := signInPaul(t, fx.consoleFixture)

	hubSays(fx, rec, nil,
		hubCopy(rec, "b1", "running", true, "v2", 2, 2),
		hubCopy(rec, "b2", "starting", true, "v2", 0, 2))
	got := onlyShopHost(t, mustList(t, fx))
	if c := got.Copies[1]; c.Box != "b2" || c.State != "starting" || c.Healthy {
		t.Fatalf("b2 %+v, want starting and not healthy", c)
	}
	if got.Health != "Running" {
		t.Fatalf("health %q, want Running while one copy is", got.Health)
	}
	if tile := copiesLine(t, fx, browser); !strings.Contains(tile, "1 of 2 copies have unknown status; 1 are known to be running") {
		t.Fatalf("overview tile with one copy starting:\n%s", tile)
	}

	hubSays(fx, rec, nil,
		hubCopy(rec, "b1", "failed", false, "v2", 0, 2),
		hubCopy(rec, "b2", "starting", false, "v2", 0, 2))
	got = onlyShopHost(t, mustList(t, fx))
	if c := got.Copies[1]; c.State != "starting" {
		t.Fatalf("b2 %+v, want starting", c)
	}
	if got.Health != healthUnknown {
		t.Fatalf("health %q with one copy failed and one starting, want %q", got.Health, healthUnknown)
	}
	if tile := copiesLine(t, fx, browser); !strings.Contains(tile, "1 of 2 copies have unknown status; 0 are known to be running") {
		t.Fatalf("overview tile with one copy failed and one starting:\n%s", tile)
	}
}

// mustList lists shop with no query.
func mustList(t *testing.T, fx *interactiveFx) []listedInstance {
	t.Helper()
	rows, _ := listShop(t, fx, "")
	return rows
}

// A slot no box holds is a missing copy with no box label, and the running
// count is desired minus missing and unhealthy.
func TestReplicaVisibilityShowsMissingSlots(t *testing.T) {
	fx, _, _, rec := replicaViewFx(t, "code-rv-missing", 3)
	browser := signInPaul(t, fx.consoleFixture)
	hubSays(fx, rec, nil,
		hubCopy(rec, "b1", "running", true, "v2", 1, 1),
		hubCopy(rec, "b2", "running", true, "v2", 1, 1))
	got := onlyShopHost(t, mustList(t, fx))
	if got.DesiredCopies != 3 || len(got.Copies) != 3 {
		t.Fatalf("listed %+v, want three copies", got)
	}
	if c := got.Copies[2]; c.Box != "" || c.State != "missing" || c.Healthy {
		t.Fatalf("third copy %+v, want missing with no box", c)
	}
	if tile := copiesLine(t, fx, browser); !strings.Contains(tile, "2 of 3 copies running") {
		t.Fatalf("overview tile, want 2 of 3 copies running:\n%s", tile)
	}
}

// One copy keeps its legacy view: no copies, no socket read.
func TestReplicaVisibilityOneCopyUnchanged(t *testing.T) {
	fx, _, _, _ := replicaViewFx(t, "code-rv-one", 2)
	replaceRecord(t, fx, func(r *provision.Record) { r.ReplicaAssignment = nil })
	read := false
	fx.srv.replicaHealth = func(context.Context) (map[string]replicas.Snapshot, error) {
		read = true
		return nil, nil
	}
	_, raw := listShop(t, fx, "")
	if strings.Contains(raw, `"copies"`) || strings.Contains(raw, `"desired_copies"`) {
		t.Fatalf("a one-copy record lists copies: %s", raw)
	}
	if read {
		t.Fatal("a list with no replicated record read the hub")
	}
}

func TestReplicaCopyListHasOneRowPerBox(t *testing.T) {
	fx, _, _, rec := replicaViewFx(t, "code-rv-rows", 2)
	hubSays(fx, rec, nil,
		hubCopy(rec, "b1", "running", true, "v2", 2, 2),
		hubCopy(rec, "b2", "failed", false, "v1", 1, 2))
	got := onlyShopHost(t, mustList(t, fx))
	if len(got.Copies) != 2 {
		t.Fatalf("listed %+v, want two copies", got)
	}
	a, b := got.Copies[0], got.Copies[1]
	if a.Box != "b1" || a.Version != "v2" || a.State != "running" || !a.Healthy || a.WorkersRunning != 2 || a.WorkersDeclared != 2 {
		t.Fatalf("b1 row %+v", a)
	}
	if b.Box != "b2" || b.Version != "v1" || b.State != "failed" || b.Healthy || b.WorkersRunning != 1 || b.WorkersDeclared != 2 {
		t.Fatalf("b2 row %+v", b)
	}
	// A health filter answers the host once, never once per copy.
	rows, raw := listShop(t, fx, "?health=running")
	if len(rows) != 1 {
		t.Fatalf("health filter: %d objects, want the one host: %s", len(rows), raw)
	}
	onlyShopHost(t, rows)
	if !strings.Contains(raw, `"total":1`) || !strings.Contains(raw, `"counts":{"Running":1}`) {
		t.Fatalf("health filter counts a copy as an instance: %s", raw)
	}
	if strings.Contains(raw, "/run/carlos/sockets") {
		t.Fatalf("a socket path left the console: %s", raw)
	}
}

// TestReplicaRunAndTTYStartOnce pins what already makes a command exclusive
// with two assigned boxes: the run door's claim and the session door's
// attach each let exactly one box through, and the one that runs is the
// one recorded.
func TestReplicaRunAndTTYStartOnce(t *testing.T) {
	fx, b1, b2, rec := replicaViewFx(t, "code-rv-once", 2)
	t.Cleanup(func() { fx.srv.runRelays.relays.Wait() })
	hubSays(fx, rec, nil, hubCopy(rec, "b1", "running", true, "v1", 0, 0), hubCopy(rec, "b2", "running", true, "v1", 0, 0))
	bearers := map[string]string{"b1": b1, "b2": b2}

	// Both boxes dial the run door at once.
	id := postFleetRun(t, fx, okMeta())
	g := runGrant(t, fx, id)
	type dialed struct {
		box string
		ws  *websocket.Conn
	}
	race := func(dial func(box string) (*websocket.Conn, error)) []dialed {
		var mu sync.Mutex
		var won []dialed
		var wg sync.WaitGroup
		for _, box := range []string{"b1", "b2"} {
			wg.Go(func() {
				if ws, err := dial(box); err == nil {
					mu.Lock()
					won = append(won, dialed{box, ws})
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		return won
	}
	won := race(func(box string) (*websocket.Conn, error) {
		return runBoxDial(t, fx, id, fleetHeader(g.Token, "home/"+box, bearers[box]))
	})
	runStarts := len(won)
	if runStarts != 1 {
		t.Fatalf("%d boxes took the run, want exactly 1", runStarts)
	}
	runner := won[0]
	runHello(t, runner.ws, interactive.RunHello{Schema: 1, Run: id, Box: runner.box, Boot: "b00t"})
	if p := runPicked(t, runner.ws); p.State != interactive.RunStatePicked || p.Box != runner.box {
		t.Fatalf("RunPicked %+v, want picked by %s", p, runner.box)
	}
	runEndAck(t, runner.ws, runs.Result{Exit: 0, Box: runner.box})
	if r := runState(t, fx, provision.RunDone); r.Box != runner.box {
		t.Fatalf("the record says %q ran it, want %s", r.Box, runner.box)
	}

	// Both boxes dial the session door at once.
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	sid, sg := ixSessionGrant(t, fx, ixHost)
	won = race(func(box string) (*websocket.Conn, error) {
		return boxDial(t, fx, sid, fleetHeader(sg.Token, "home/"+box, bearers[box]))
	})
	ttyStarts := len(won)
	if ttyStarts != 1 {
		t.Fatalf("%d boxes attached the session, want exactly 1", ttyStarts)
	}
	tty := won[0]
	boxWant(t, tty.ws, interactive.KindOpen)
	boxEnd(t, tty.ws, interactive.End{Reason: interactive.EndExited})
	executorBox := endOf(t, boxWant(t, cli, interactive.KindEnd)).Box
	if runStarts != 1 || ttyStarts != 1 || executorBox != tty.box {
		t.Fatal("command targeting was not exclusive")
	}
}

// restartShop asks for shop's app-wide restart as alice.
func restartShop(t *testing.T, fx *interactiveFx) (int, string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/restart", fx.alice, "")
	return code, body
}

// restartTouched reports whether shop's restart generation exists.
func restartTouched(t *testing.T, fx *interactiveFx) bool {
	t.Helper()
	_, _, err := fx.rel.Get(context.Background(), release.RestartGenKey(fx.acct, "shop"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// F2: an app-wide restart reaches every box serving the app on the same
// serial move, so it would cycle every copy at once. It refuses while the
// app has more than one copy of an instance, and writes nothing.
func TestReplicaRestartRefusesCopies(t *testing.T) {
	fx, _, _, _ := replicaViewFx(t, "code-rv-restart", 2)
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.acct, "shop", 2); err != nil {
		t.Fatal(err)
	}
	if code, body := restartShop(t, fx); code != http.StatusConflict || errorOf(t, body) != restartCopiesRefusal {
		t.Fatalf("copies 2: %d %s, want 409 %q", code, body, restartCopiesRefusal)
	}
	// Scaling down: the count is 1 but the record still has two copies.
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.acct, "shop", 1); err != nil {
		t.Fatal(err)
	}
	if code, body := restartShop(t, fx); code != http.StatusConflict || errorOf(t, body) != restartCopiesRefusal {
		t.Fatalf("two copies at count 1: %d %s, want 409", code, body)
	}
	if restartTouched(t, fx) {
		t.Fatal("a refused restart touched the restart generation")
	}
	// A restart by environment is matched by every box, the copies' too.
	fx.addRoute(t, registry.Route{Host: "relay.example.com", Kind: "instance", App: "shop", Account: fx.acct,
		Channel: "stable", Provisioned: true, Status: "ready", Environment: "relay"})
	code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/restart/scope", fx.alice, `{"environment":"relay"}`)
	if code != http.StatusConflict || errorOf(t, body) != restartCopiesRefusal {
		t.Fatalf("restart --environment with two copies: %d %s, want 409", code, body)
	}
	if code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/restart/scope", fx.alice, `{"environment":"relay","dry_run":true}`); code != http.StatusOK {
		t.Fatalf("a dry run writes nothing and is not refused: %d %s", code, body)
	}
	// One copy left: the restart is requested as before.
	replaceRecord(t, fx, func(r *provision.Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: r.ReplicaAssignment.Revision + 1, Desired: 1, Boxes: []string{"b1"}}
	})
	if code, body := restartShop(t, fx); code != http.StatusOK {
		t.Fatalf("one copy: %d %s, want 200", code, body)
	}
	if !restartTouched(t, fx) {
		t.Fatal("the restart was not requested")
	}
}

// Fix round 1: a restart holds the copies exclusion from its copies check
// to its publication. A copies change that arrives in between waits until
// the restart is published, so the check it passed still describes the app
// when the restart lands; a restart arriving after the change sees it.
func TestReplicaRestartHoldsTheCopiesExclusion(t *testing.T) {
	fx := newIxFx(t, "code-rv-restart-lock")
	ixFleetWorld(t, fx, fx.acct)
	held, release := make(chan struct{}), make(chan struct{})
	// Released at the latest when the test ends, so a failure never leaves
	// the restart parked and the server's close waiting on it.
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	fx.srv.restartHeld = func() {
		close(held)
		<-release
	}
	restarted := make(chan int, 1)
	go func() {
		code, _, _ := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/restart", fx.alice, "")
		restarted <- code
	}()
	<-held
	fx.srv.restartHeld = nil
	copiesDone := make(chan int, 1)
	go func() {
		code, _, _ := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/copies", fx.owner, `{"copies":2}`)
		copiesDone <- code
	}()
	select {
	case code := <-copiesDone:
		t.Fatalf("a copies change finished (%d) while a restart held its check", code)
	case <-time.After(300 * time.Millisecond):
	}
	if restartTouched(t, fx) {
		t.Fatal("the restart published before its hold ended")
	}
	free()
	if code := <-restarted; code != http.StatusOK {
		t.Fatalf("restart = %d, want 200", code)
	}
	if !restartTouched(t, fx) {
		t.Fatal("the restart was not published")
	}
	select {
	case <-copiesDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the copies change never ran after the restart released the exclusion")
	}
}
