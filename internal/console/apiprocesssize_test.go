package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The process-size door (#1743, plan 2026-12-07 Task 14; spec
// 2026-12-06-process-formation-design.md §6.1, §6.2, §6.8): PUT
// /api/cli/apps/{account}/{app}/policy/process-size. App shop on fleet pi,
// workers sidekiq and mail-jobs, host shop-a.example.com.

const (
	pzHost = "shop-a.example.com"
	pzList = "4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g"
	// pzC40 is PZ-40.
	pzC40 = "the process size is saved, but the console floor is not confirmed yet. run the same command again"
)

func pzC05(host string) string {
	return host + " is not a rootfs instance. process sizes work only for rootfs apps"
}

func pzC06(host string) string {
	return host + " runs on a platform box. process sizes work only for apps on your own fleet"
}

func pzC07(box string) string {
	return box + " runs with host claims or gVisor, where workers do not run. process sizes need every box of the fleet to run without them"
}

func pzC08(worker, workers string) string {
	return worker + " is not a worker of shop's serving release. its workers: " + workers
}

func pzC09(process string) string {
	return process + " cannot have a process size. web takes the app's size, and release and console run in the copy's slice. name a worker"
}

func pzC10(size string) string {
	return size + " is a size for a whole instance. a process size is one of " + pzList
}

func pzC32(host string) string {
	return host + " is not labelled to a box or assigned as copies, so any box of the fleet could take it, with no room checked for its process sizes. label it first with carlos instances label"
}

// pzC50 is PZ-50, the door on a host-claim console.
const pzC50 = "this console runs with host claims, so it refuses to set or clear process sizes: no worker runs under host claims"

func pzC51(worker string) string {
	return worker + " is not a worker of shop's serving release, which declares no workers. set its process size only after the serving release declares it"
}

// pzC53 is PZ-53 for shop at release.MaxWorkers (4).
const pzC53 = "shop already has process sizes for 4 workers, the most an app can have. clear one before setting another"

// pzC54 and pzC55 are PZ-54 and PZ-55 for shop.
const (
	pzC54 = "could not read every instance and box of shop, so the process size was not set. try again later"
	pzC55 = "shop's fleet has no active box, so there is no box to check the process size against. add a box to the fleet, then set it again"
)

func pzC56(host string) string {
	return "shop has a process size, so " + host + " must be placed on one box or assigned as copies when created; the console normally chooses the box, but `carlos instances create` has no option to choose one. nothing was created. the boxes changed or could not all be read, or the console found no box to place it on; try again in those cases. with `--addr`, the console never places the instance on a box, so trying again will never work. clear the size with `carlos apps set shop --process <worker> --size \"\"`."
}

func pzC57(host string) string {
	return "shop has a process size, and its fleet has no active box to place " + host + " on. the instance was not created. add a box to the fleet, or clear the process size first"
}

func pzC58(host, reason string) string {
	return "shop has a process size, so " + host + " must be placed on a box when it is created, and it cannot be: " + reason + ". the instance was not created"
}

// pzC59 is PZ-59 for shop.
const pzC59 = "shop's policy changed twice while this ran, during a check or republish, so the process size was not set. run the same command again"

func pzC42(worker string) string {
	return worker + " is not a worker name: lower-case letters, digits and -, up to 16 characters, starting with a letter"
}

func pzC43(size string) string {
	return size + " is not a size. a process size is one of " + pzList
}

func pzC44(worker, from, to string) string {
	return "process size of " + worker + ": " + from + " -> " + to + " (cli)"
}

// pzShip ships rootfs release version of shop declaring workers, and points
// channel at it.
func pzShip(t *testing.T, fx *consoleFixture, channel, version string, workers ...string) {
	t.Helper()
	procs := map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}}
	for _, w := range workers {
		procs[w] = release.Process{Command: []string{"/rails/bin/" + w}}
	}
	m := release.Manifest{Schema: 1, App: "shop", Version: version, Kind: release.KindRootfs, BuiltAt: "2026-12-07T10:00:00Z",
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}}, Processes: procs}
	if err := release.Ship(context.Background(), fx.rel, fx.sqid, m,
		map[string][]byte{release.RootfsArtifactKey: []byte("hsqs" + version)}); err != nil {
		t.Fatal(err)
	}
	seedChannel(t, fx, "shop", channel, version)
}

// pzRecord writes a rootfs record of shop at host on fleet pi, labelled to
// box ("" leaves it unlabelled), with mut applied.
func pzRecord(t *testing.T, fx *consoleFixture, host, box string, mut func(*provision.Record)) {
	t.Helper()
	putFleetRecord(t, fx, "shop", host, func(r *provision.Record) {
		r.Runtime, r.FleetBox = provision.RuntimeRootfsV1, box
		if mut != nil {
			mut(r)
		}
	})
}

// pzDoorWorld is shop on fleet pi with boxes, each at the process sizes
// floor on systemd with 32 GiB, the console at the floor with the signing
// key, and rootfs release r1 on edge declaring sidekiq and mail-jobs. It
// has no record.
func pzDoorWorld(t *testing.T, code string, boxes ...string) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := fleetBoxWorld(t, code, boxes...)
	pzConsole(fx)
	for _, b := range boxes {
		pzBeat(t, fx, "pi", b, 32768, nil)
	}
	pzShip(t, fx, "edge", "r1", "sidekiq", "mail-jobs")
	return fx, token
}

// pzReadyWorld is pzDoorWorld with one box and shop-a labelled to it: a
// world the door accepts sidekiq=12g in.
func pzReadyWorld(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, token := pzDoorWorld(t, code, "pi-1")
	pzRecord(t, fx, pzHost, "pi-1", nil)
	return fx, token
}

func pzDoorURL(fx *consoleFixture, app string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/" + app + "/policy/process-size"
}

// pzDoor sends one request to shop's process-size door.
func pzDoor(t *testing.T, fx *consoleFixture, token, typ, size string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"type": typ, "size": size})
	code, _, out := rawReq(t, http.MethodPut, pzDoorURL(fx, "shop"), token, string(body))
	return code, out
}

// pzDoorOK is pzDoor that must answer 200, decoded.
func pzDoorOK(t *testing.T, fx *consoleFixture, token, typ, size string) policyReply {
	t.Helper()
	code, out := pzDoor(t, fx, token, typ, size)
	if code != http.StatusOK {
		t.Fatalf("process size %s=%q = %d %s", typ, size, code, out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("reply %q: %v", out, err)
	}
	return r
}

// pzState is everything the door can leave behind.
type pzState struct {
	table      map[string]string
	pub        psPublication
	revision   uint64
	audits     []string
	obligation [2]bool // exists, confirmed
	floorKey   bool
	published  map[string]string // the bucket policy's process sizes; nil with no object too
	object     bool
}

func pzRead(t *testing.T, fx *consoleFixture) pzState {
	t.Helper()
	ctx := context.Background()
	var st pzState
	life, sizes, err := fx.st.AppProcessSizes(ctx, OpsAccountID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	st.table = sizes
	if life != "" {
		if st.pub, err = fx.st.ProcessSizePublication(ctx, life); err != nil {
			t.Fatal(err)
		}
	}
	row, err := fx.st.AppPolicyRecordContext(ctx, OpsAccountID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	st.revision = row.Revision
	events, err := fx.st.Events(OpsAccountID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Action == policyAuditAction && strings.HasPrefix(e.Detail, "process size of ") {
			st.audits = append(st.audits, e.Detail)
		}
	}
	slices.Reverse(st.audits) // oldest first
	exists, confirmed, err := fx.st.FloorObligation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.obligation = [2]bool{exists, confirmed}
	_, _, err = fx.rel.Get(ctx, release.ConsoleProcessSizesFloorKey)
	st.floorKey = err == nil
	if p, _, _, err := apppolicy.GetForUpdate(ctx, fx.rel, fx.pub, fx.sqid, "shop"); err == nil {
		st.object, st.published = true, p.ProcessSizes
	}
	return st
}

// pzWantNothing fails unless the door left nothing behind.
func pzWantNothing(t *testing.T, fx *consoleFixture, what string) {
	t.Helper()
	st := pzRead(t, fx)
	if len(st.table) != 0 || st.pub.State != psStateNone || len(st.audits) != 0 || st.obligation[0] || st.floorKey || len(st.published) != 0 {
		t.Fatalf("%s left something behind: %+v", what, st)
	}
}

// pzStore is the deployment bucket with a policy put or a floor put that
// can be made to fail, and a callback after a policy put that landed.
type pzStore struct {
	release.Store
	mu                    sync.Mutex
	failPolicy, failFloor bool
	// casPolicy makes every policy put lose its compare-and-swap.
	casPolicy bool
	// beforePolicyPut runs before a policy put reaches the bucket.
	beforePolicyPut func()
	afterPolicyPut  func()
	floorPuts       int
	// policyPuts counts the policy puts tried; puts counts every put.
	policyPuts, puts int
	// afterPolicyGet runs after a read of a policy object, before the
	// reader has its answer.
	afterPolicyGet func()
	// floorDeletes is every delete tried under control/console-floors/,
	// each refused as the bucket policy refuses it.
	floorDeletes []string
}

func (f *pzStore) Delete(ctx context.Context, key string) error {
	if strings.HasPrefix(key, psfFloors) {
		f.mu.Lock()
		f.floorDeletes = append(f.floorDeletes, key)
		f.mu.Unlock()
		return fmt.Errorf("AccessDenied: delete %s", key)
	}
	return f.Store.Delete(ctx, key)
}

func (f *pzStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := f.Store.Get(ctx, key)
	f.mu.Lock()
	after := f.afterPolicyGet
	f.mu.Unlock()
	if after != nil && strings.HasPrefix(key, apppolicy.Prefix) {
		after()
	}
	return body, etag, err
}

func (f *pzStore) set(policy, floor bool) {
	f.mu.Lock()
	f.failPolicy, f.failFloor = policy, floor
	f.mu.Unlock()
}

func (f *pzStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	policy := strings.HasPrefix(key, apppolicy.Prefix)
	floor := key == release.ConsoleProcessSizesFloorKey
	f.mu.Lock()
	failPolicy, failFloor, after := f.failPolicy, f.failFloor, f.afterPolicyPut
	casPolicy, before := f.casPolicy, f.beforePolicyPut
	f.puts++
	if floor {
		f.floorPuts++
	}
	if policy {
		f.policyPuts++
	}
	f.mu.Unlock()
	if policy && before != nil {
		before()
	}
	if (policy && failPolicy) || (floor && failFloor) {
		return "", errors.New("pz: the bucket refused the put")
	}
	if policy && casPolicy {
		return "", fmt.Errorf("pz: %w", release.ErrCASConflict)
	}
	etag, err := f.Store.Put(ctx, key, body, ifMatch)
	if policy && err == nil && after != nil {
		after()
	}
	return etag, err
}

func pzFailing(fx *consoleFixture) *pzStore {
	f := &pzStore{Store: fx.rel}
	fx.srv.cfg.Releases = f
	return f
}

// TestProcessSizeRefusals: every refusal, in the door's order, with its
// status and approved line, and nothing written by any of them.
func TestProcessSizeRefusals(t *testing.T) {
	t.Run("the request", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-ref-req")
		for _, c := range []struct {
			typ, size string
			code      int
			msg       string
		}{
			{"web", "12g", http.StatusBadRequest, pzC09("web")},
			{"release", "12g", http.StatusBadRequest, pzC09("release")},
			{"console", "", http.StatusBadRequest, pzC09("console")},
			{"Sidekiq", "12g", http.StatusBadRequest, pzC42("Sidekiq")},
			{"seed", "12g", http.StatusBadRequest, pzC42("seed")},
			{"a-very-long-worker-name", "12g", http.StatusBadRequest, pzC42("a-very-long-worker-name")},
			{"sidekiq", "plenty", http.StatusBadRequest, pzC43("plenty")},
			{"sidekiq", "10g", http.StatusBadRequest, pzC43("10g")},
			{"sidekiq", "xlarge", http.StatusConflict, pzC10("xlarge")},
			{"sidekiq", "small", http.StatusConflict, pzC10("small")},
			// Declared by no serving release: PZ-08 lists the workers.
			{"cron", "12g", http.StatusConflict, pzC08("cron", "mail-jobs, sidekiq")},
		} {
			code, out := pzDoor(t, fx, token, c.typ, c.size)
			fsWant(t, c.typ+"="+c.size, code, out, c.code, c.msg)
		}
		pzWantNothing(t, fx, "a refused request")
	})
	t.Run("not rootfs", func(t *testing.T) {
		fx, token := pzDoorWorld(t, "code-pz-ref-kind", "pi-1")
		putFleetRecord(t, fx, "shop", pzHost, func(r *provision.Record) { r.FleetBox = "pi-1" })
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a record that is not rootfs", code, out, http.StatusConflict, pzC05(pzHost))
		pzWantNothing(t, fx, "the refusal")
	})
	t.Run("a platform box", func(t *testing.T) {
		fx, token := pzDoorWorld(t, "code-pz-ref-plat", "pi-1")
		pzRecord(t, fx, pzHost, "pi-1", nil)
		pzRecord(t, fx, "shop-b.example.com", "", func(r *provision.Record) { r.Region = "" })
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a record on the platform", code, out, http.StatusConflict, pzC06("shop-b.example.com"))
		pzWantNothing(t, fx, "the refusal")
	})
	// Carry 7: the copies door judges a worker-only app box by box, which
	// is whole only because no record of a sized app may be unlabelled and
	// unassigned: this refusal is what makes that true.
	t.Run("an unlabelled record", func(t *testing.T) {
		fx, token := pzDoorWorld(t, "code-pz-ref-label", "pi-1")
		pzRecord(t, fx, pzHost, "pi-1", nil)
		pzRecord(t, fx, "shop-b.example.com", "", nil)
		putFleetRecord(t, fx, "shop", "shop-s.example.com", func(r *provision.Record) { r.Kind = "static" })
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "an unlabelled record", code, out, http.StatusConflict, pzC32("shop-b.example.com"))
		pzWantNothing(t, fx, "the refusal")
		// Assigned as copies is enough, and the static record beside it
		// never counts.
		rfRecord(t, fx, "shop-b.example.com", func(r *provision.Record) {
			r.ReplicaAssignment = &replicas.Assignment{Desired: 1, Boxes: []string{"pi-1"}}
		})
		pzDoorOK(t, fx, token, "sidekiq", "12g")
	})
	t.Run("no active box", func(t *testing.T) {
		fx, token := pzDoorWorld(t, "code-pz-ref-nobox")
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a fleet with no active box", code, out, http.StatusConflict, pzC55)
		// An incomplete box read is PZ-54: trying again can work.
		acct := pzAccount(t, fx)
		size, _ := cgroup.SizeByName("12g")
		ref := fx.srv.processSizeRefusal(context.Background(), acct, "shop", "sidekiq", size, nil,
			[]sizeBox{{Box: "pi-1", fleet: "pi", TotalMiB: 32768}}, false, true)
		wantFleetRefusal(t, "an incomplete read", ref, http.StatusServiceUnavailable, pzC54)
		pzWantNothing(t, fx, "the refusal")
	})
	t.Run("the floor", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-ref-floor")
		fx.srv.consoleBuild = psfBelow
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "the console below the floor", code, out, http.StatusConflict, psfC12)
		pzConsole(fx)

		pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) { m.Release = psfBelow })
		code, out = pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a box below the floor", code, out, http.StatusConflict, psfC12)
		// Below the floor wins over the box's other facts, which such a box
		// may not report.
		pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) { m.Release, m.Layout = psfBelow, nil })
		code, out = pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a box below the floor with no sandbox report", code, out, http.StatusConflict, psfC12)
		pzBeat(t, fx, "pi", "pi-1", 32768, nil)

		rfPublish(t, fx, "stable", psfBelow)
		code, out = pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a followed channel below the floor", code, out, http.StatusConflict, psfC12)
		pzWantNothing(t, fx, "the refusals")
	})
	t.Run("host claims and gVisor", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-ref-mode")
		for name, mut := range map[string]func(*status.BoxMetrics){
			"host claims": func(m *status.BoxMetrics) { m.HostClaimEnabled = true },
			"gVisor": func(m *status.BoxMetrics) {
				m.Layout.ExecSandbox.Effective = string(execsandbox.EffectiveGVisor)
			},
			// An unknown sandbox fails closed (carry 8).
			"no sandbox report": func(m *status.BoxMetrics) { m.Layout.ExecSandbox = nil },
		} {
			pzBeat(t, fx, "pi", "pi-1", 32768, mut)
			code, out := pzDoor(t, fx, token, "sidekiq", "12g")
			fsWant(t, "a box with "+name, code, out, http.StatusConflict, pzC07("pi-1"))
		}
		pzWantNothing(t, fx, "the refusals")
	})
	t.Run("room", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-ref-room")
		pzBeat(t, fx, "pi", "pi-1", 8192, nil)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "12g on an 8 GiB box", code, out, http.StatusConflict, fmt.Sprintf(c01, "12g", "pi-1"))
		pzWantNothing(t, fx, "the refusal")
	})
}

// TestProcessSizeSetIsOneTransaction: a set leaves the wanted row, the
// recorded revision (the old one plus one), the state published, exactly
// one audit row, the obligation, the published policy and the floor key,
// and its warnings are fleetSizeWarnings' lines.
func TestProcessSizeSetIsOneTransaction(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-set")
	committed := int64(20480)
	pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) { m.SizeCommittedMiB = &committed })
	if code, out := fsPolicyPut(t, fx, token, `{"egress_allow":["10.0.5.20"]}`); code != http.StatusOK {
		t.Fatalf("the egress PUT = %d %s", code, out)
	}
	before := pzRead(t, fx)

	r := pzDoorOK(t, fx, token, "sidekiq", "12g")
	st := pzRead(t, fx)
	if !maps.Equal(st.table, map[string]string{"sidekiq": "12g"}) {
		t.Fatalf("table = %v", st.table)
	}
	if st.revision != before.revision+1 || r.Policy.Revision != st.revision {
		t.Fatalf("revision %d (reply %d); want %d", st.revision, r.Policy.Revision, before.revision+1)
	}
	if st.pub.State != psStatePublished || st.pub.Revision != st.revision || st.pub.ConfirmedAt.IsZero() {
		t.Fatalf("publication = %+v; want published at %d", st.pub, st.revision)
	}
	if !slices.Equal(st.audits, []string{pzC44("sidekiq", "none", "12g")}) {
		t.Fatalf("audit rows = %q", st.audits)
	}
	if st.obligation != [2]bool{true, true} || !st.floorKey {
		t.Fatalf("obligation %v, floor key %v; want both and confirmed", st.obligation, st.floorKey)
	}
	if !maps.Equal(st.published, map[string]string{"sidekiq": "12g"}) || !maps.Equal(r.Policy.ProcessSizes, st.published) {
		t.Fatalf("published %v, reply %v", st.published, r.Policy.ProcessSizes)
	}
	if !slices.Equal(r.Policy.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("the set dropped the egress allow: %v", r.Policy.EgressAllow)
	}
	if !r.FirstProcessSize || !maps.Equal(r.WantedProcessSizes, st.table) || r.ProcessSizePublication != nil {
		t.Fatalf("reply first %v, wanted %v, publication %+v", r.FirstProcessSize, r.WantedProcessSizes, r.ProcessSizePublication)
	}
	// The warning is fleetSizeWarnings' own line for the same read.
	acct := pzAccount(t, fx)
	recs := []provision.Record{*shopRec(t, fx, pzHost)}
	boxes, _, _, err := fx.srv.sizeBoxes(context.Background(), acct, recs, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	want := fleetSizeWarnings(boxes, recs, r.Policy)
	if len(want) != 1 || !strings.HasPrefix(want[0], "warning: during a deploy, web twice and the process sizes on pi-1 may add up to ") {
		t.Fatalf("fleetSizeWarnings = %q; the fixture should cross the budget", want)
	}
	if !slices.Equal(r.Warnings, want) {
		t.Fatalf("warnings = %q; want %q", r.Warnings, want)
	}

	// A second worker: not first, one more revision and audit row.
	r = pzDoorOK(t, fx, token, "mail-jobs", "8g")
	st = pzRead(t, fx)
	if r.FirstProcessSize || st.revision != before.revision+2 || len(st.audits) != 2 || st.pub.State != psStatePublished ||
		!maps.Equal(st.published, map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}) {
		t.Fatalf("after the second worker: first %v, %+v", r.FirstProcessSize, st)
	}
	// A change of size, then a clear.
	pzDoorOK(t, fx, token, "sidekiq", "16g")
	r = pzDoorOK(t, fx, token, "sidekiq", "")
	st = pzRead(t, fx)
	wantAudits := []string{pzC44("sidekiq", "none", "12g"), pzC44("mail-jobs", "none", "8g"), pzC44("sidekiq", "12g", "16g"), pzC44("sidekiq", "16g", "none")}
	if !slices.Equal(st.audits, wantAudits) || !maps.Equal(st.published, map[string]string{"mail-jobs": "8g"}) ||
		!maps.Equal(st.table, st.published) || st.pub.State != psStatePublished || st.revision != before.revision+4 || len(r.Warnings) != 0 {
		t.Fatalf("after the clear: %+v, warnings %q", st, r.Warnings)
	}
	if !st.floorKey || st.obligation != [2]bool{true, true} {
		t.Fatal("a clear touched the floor")
	}
}

// TestProcessSizeSignFailureLeavesNothing: the signature fails (the table
// holds an entry under a reserved name, which no policy validates): an
// error reply and nothing written. Its re-sign clause is Task 15's
// (pre-flight ruling C13). A fifth size no longer reaches the signature
// (TestFifthProcessSizeRefusedBeforeSigning).
func TestProcessSizeSignFailureLeavesNothing(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-sign")
	stale := map[string]string{"seed": "4g"}
	for w, size := range stale {
		pzSet(t, fx, w, size)
	}
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a set that cannot be signed", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
	st := pzRead(t, fx)
	if !maps.Equal(st.table, stale) || st.revision != 0 || st.pub.State != psStateNone || len(st.audits) != 0 || st.obligation[0] || st.floorKey || st.object {
		t.Fatalf("the failed set left something behind: %+v", st)
	}
}

// TestFifthProcessSizeRefusedBeforeSigning (PZ-53): a set that would give
// the app process sizes for more than release.MaxWorkers workers is
// refused with 409 before anything is checked, signed or written. A new
// size for a worker that has one, and a clear, still pass.
func TestFifthProcessSizeRefusedBeforeSigning(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-fifth")
	full := map[string]string{"old-a": "4g", "old-b": "4g", "old-c": "4g", "old-d": "4g"}
	if len(full) != release.MaxWorkers {
		t.Fatalf("the fixture holds %d sizes; release.MaxWorkers is %d", len(full), release.MaxWorkers)
	}
	for w, size := range full {
		pzSet(t, fx, w, size)
	}
	signed := false
	fx.srv.processSizeHooks.doorBeforeRecord = func(string, string) { signed = true }
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a fifth process size", code, out, http.StatusConflict, pzC53)
	st := pzRead(t, fx)
	if signed || !maps.Equal(st.table, full) || st.revision != 0 || st.pub.State != psStateNone || len(st.audits) != 0 || st.obligation[0] || st.floorKey || st.object {
		t.Fatalf("the refused fifth size left something behind (signed %v): %+v", signed, st)
	}
	// A clear of a worker with no size is the idempotent answer, not a
	// refusal, and so is a clear of one with a size.
	pzDoorOK(t, fx, token, "sidekiq", "")
	fx.srv.processSizeHooks.doorBeforeRecord = nil
	pzDoorOK(t, fx, token, "old-a", "")
	// With one cleared, the fourth goes through.
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	if st := pzRead(t, fx); len(st.table) != release.MaxWorkers || st.table["sidekiq"] != "12g" {
		t.Fatalf("after a clear and a set: %v", st.table)
	}
}

// TestProcessSizeRecordFailureLeavesNothing (Astra P2): the transaction
// fails at its last statement: an error reply, no wanted row, no
// publication row, no audit row, no obligation and no floor key.
func TestProcessSizeRecordFailureLeavesNothing(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-record")
	// Another writer takes a higher revision between the door's base read
	// and its transaction, so the revision record refuses.
	fx.srv.processSizeHooks.doorBeforeRecord = func(string, string) {
		if err := fx.st.RecordAppPolicyContext(context.Background(), OpsAccountID, "shop", 40, []byte(`{"other":"writer"}`)); err != nil {
			t.Error(err)
		}
	}
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a set whose transaction fails", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
	st := pzRead(t, fx)
	if len(st.table) != 0 || st.revision != 40 || st.pub.State != psStateNone || len(st.audits) != 0 || st.obligation[0] || st.floorKey || st.object {
		t.Fatalf("the failed set left something behind: %+v", st)
	}
}

// TestProcessSizePublishFailureIsOwed: the publish fails after the commit,
// over a verified object: the door stores owed, and the same command again
// publishes the recorded revision with no new revision and no audit row
// (ruling C15). The re-sign clauses are Task 15's (ruling C13).
func TestProcessSizePublishFailureIsOwed(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-owed")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	// The console adopts the object first: the door adopts none (ruling F3).
	przPass(fx)
	bucket := pzFailing(fx)
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a set whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	st := pzRead(t, fx)
	if !maps.Equal(st.table, map[string]string{"sidekiq": "12g"}) || st.revision != 2 || len(st.audits) != 1 ||
		st.pub.State != psStateOwed || st.pub.Revision != 2 || st.pub.Absent || len(st.published) != 0 || !st.obligation[0] {
		t.Fatalf("after the failed publish: %+v", st)
	}
	// The GET reports owed, never a drop.
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateOwed) || v.Absent || v.Revision != 2 {
		t.Fatalf("GET publication = %+v; want owed at 2", v)
	}
	// Still failing: the same command stays owed and adds nothing.
	code, out = pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "the same command while the bucket fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	if st = pzRead(t, fx); st.pub.State != psStateOwed || st.revision != 2 || len(st.audits) != 1 {
		t.Fatalf("the retry changed the record: %+v", st)
	}
	bucket.set(false, false)
	r := pzDoorOK(t, fx, token, "sidekiq", "12g")
	st = pzRead(t, fx)
	if st.pub.State != psStatePublished || st.pub.Revision != 2 || st.revision != 2 || len(st.audits) != 1 ||
		!maps.Equal(st.published, st.table) || r.Policy.Revision != 2 || r.ProcessSizePublication != nil {
		t.Fatalf("after the same command again: %+v, reply %+v", st, r)
	}
}

// TestSyncMarkFailureIsNotPublished: the publish lands and the synced mark
// fails: the state is owed, not published. The observation that settles it
// is Task 15's (ruling C13).
func TestSyncMarkFailureIsNotPublished(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-sync")
	bucket := pzFailing(fx)
	// The recorded revision moves under the mark, so the mark refuses.
	bucket.afterPolicyPut = func() {
		if err := fx.st.RecordAppPolicyContext(context.Background(), OpsAccountID, "shop", 9, []byte(`{"other":"writer"}`)); err != nil {
			t.Error(err)
		}
	}
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	if code != http.StatusOK {
		t.Fatalf("a set whose mark fails = %d %s; the policy is in the bucket", code, out)
	}
	st := pzRead(t, fx)
	if st.pub.State != psStateOwed || st.pub.Revision != 1 || !maps.Equal(st.published, map[string]string{"sidekiq": "12g"}) {
		t.Fatalf("after the failed mark: %+v; want owed at 1 with the policy published", st)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.ProcessSizePublication == nil || r.ProcessSizePublication.State != string(psStateOwed) {
		t.Fatalf("reply publication = %+v (%v); want owed", r.ProcessSizePublication, err)
	}
}

func pzGet(t *testing.T, fx *consoleFixture, token string) policyReply {
	t.Helper()
	code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET = %d %s", code, out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestFirstPublicationFailsWithNoObject: a first publication that fails
// with no bucket object is owed with absent; the GET shows it; the same
// command again publishes it; a purge removes the rows. That the re-sign
// creates nothing is Task 15's (ruling C13).
func TestFirstPublicationFailsWithNoObject(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-absent")
	bucket := pzFailing(fx)
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a first publication that fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	st := pzRead(t, fx)
	if st.pub.State != psStateOwed || !st.pub.Absent || st.pub.Revision != 1 || st.object || !maps.Equal(st.table, map[string]string{"sidekiq": "12g"}) {
		t.Fatalf("after the failed first publication: %+v; want owed, absent, at 1", st)
	}
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateOwed) || !v.Absent {
		t.Fatalf("GET publication = %+v; want owed and absent", v)
	}
	bucket.set(false, false)
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	st = pzRead(t, fx)
	if st.pub.State != psStatePublished || st.pub.Revision != 1 || st.pub.Absent || !maps.Equal(st.published, st.table) || len(st.audits) != 1 {
		t.Fatalf("after the same command again: %+v", st)
	}

	life := mustLife(t, fx.st, OpsAccountID, "shop").Lifetime
	if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
		t.Fatal(err)
	}
	var sizes, pubs int
	if err := fx.st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM app_process_sizes WHERE lifetime = ?),
(SELECT COUNT(*) FROM app_process_size_publication WHERE lifetime = ?)`, life, life).Scan(&sizes, &pubs); err != nil {
		t.Fatal(err)
	}
	if sizes != 0 || pubs != 0 {
		t.Fatalf("the purge left %d size rows and %d publication rows", sizes, pubs)
	}
}

// TestFirstSetWaitsForTheFloor (Astra P1-1): the floor put fails after the
// commit: 503 with PZ-40, the setting committed and the obligation
// unconfirmed. The same command again adds no revision and no audit row,
// and once the put lands it answers 200 with first_process_size. A third
// call is 200 and not first.
func TestFirstSetWaitsForTheFloor(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-floor")
	bucket := pzFailing(fx)
	bucket.set(false, true)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a first set whose floor put fails", code, out, http.StatusServiceUnavailable, pzC40)
	st := pzRead(t, fx)
	if !maps.Equal(st.table, map[string]string{"sidekiq": "12g"}) || st.revision != 1 || len(st.audits) != 1 ||
		st.pub.State != psStatePublished || st.obligation != [2]bool{true, false} || st.floorKey {
		t.Fatalf("after the failed floor put: %+v", st)
	}
	code, out = pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "the same command while the floor put fails", code, out, http.StatusServiceUnavailable, pzC40)
	bucket.set(false, false)
	r := pzDoorOK(t, fx, token, "sidekiq", "12g")
	st = pzRead(t, fx)
	if !r.FirstProcessSize || st.revision != 1 || len(st.audits) != 1 || st.obligation != [2]bool{true, true} || !st.floorKey {
		t.Fatalf("after the put landed: first %v, %+v", r.FirstProcessSize, st)
	}
	puts := bucket.floorPuts
	r = pzDoorOK(t, fx, token, "sidekiq", "12g")
	if st = pzRead(t, fx); r.FirstProcessSize || st.revision != 1 || len(st.audits) != 1 || bucket.floorPuts != puts {
		t.Fatalf("a third call: first %v, floor puts %d -> %d, %+v", r.FirstProcessSize, puts, bucket.floorPuts, st)
	}
}

// TestFailedPutThenClearThenRestart, the door's half (ruling C13): the
// floor put fails; clearing the size, or purging the app, does not forget
// the obligation, and the clear answers PZ-40 while the put still fails.
// The restart and the re-sign pass that then puts the key are Task 15's.
func TestFailedPutThenClearThenRestart(t *testing.T) {
	t.Run("clear", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-floor-clear")
		bucket := pzFailing(fx)
		bucket.set(false, true)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "the set", code, out, http.StatusServiceUnavailable, pzC40)
		code, out = pzDoor(t, fx, token, "sidekiq", "")
		fsWant(t, "the clear", code, out, http.StatusServiceUnavailable, pzC40)
		st := pzRead(t, fx)
		if len(st.table) != 0 || len(st.published) != 0 || st.obligation != [2]bool{true, false} || st.floorKey || len(st.audits) != 2 {
			t.Fatalf("after the clear: %+v; want an empty table and an unconfirmed obligation", st)
		}
	})
	t.Run("purge", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-floor-purge")
		bucket := pzFailing(fx)
		bucket.set(false, true)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "the set", code, out, http.StatusServiceUnavailable, pzC40)
		if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
			t.Fatal(err)
		}
		if exists, confirmed, err := fx.st.FloorObligation(context.Background()); err != nil || !exists || confirmed {
			t.Fatalf("obligation after the purge = %v, %v, %v; want it kept and unconfirmed", exists, confirmed, err)
		}
	})
}

// TestProcessSizeDoorNeverDeletesTheFloor is the door's leg of Task 12's
// TestConsoleFloorIsNeverDeleted (pre-flight ruling C12): through a set, a
// change, a clear of every size and a set again, nothing tries a delete
// under control/console-floors/, and the key and the confirmed obligation
// stay. The re-sign's leg is Task 15's.
func TestProcessSizeDoorNeverDeletesTheFloor(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-floor-keep")
	bucket := pzFailing(fx)
	for _, c := range [][2]string{{"sidekiq", "12g"}, {"mail-jobs", "8g"}, {"sidekiq", "16g"}, {"sidekiq", ""}, {"mail-jobs", ""}, {"sidekiq", "12g"}, {"sidekiq", ""}} {
		pzDoorOK(t, fx, token, c[0], c[1])
	}
	st := pzRead(t, fx)
	if len(st.table) != 0 || len(st.published) != 0 || !st.floorKey || st.obligation != [2]bool{true, true} {
		t.Fatalf("after clearing every size: %+v; want the floor key and the obligation kept", st)
	}
	if len(bucket.floorDeletes) != 0 || bucket.floorPuts != 1 {
		t.Fatalf("deletes under %s: %v; floor puts %d, want none and one", psfFloors, bucket.floorDeletes, bucket.floorPuts)
	}
}

// TestProcessSizeClearWorksForAnUndeclaredType: an entry whose worker no
// release declares any more can always be cleared, whatever the fleet
// looks like.
func TestProcessSizeClearWorksForAnUndeclaredType(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-clear")
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	pzSet(t, fx, "old-worker", "8g")
	// Nothing the set would be refused for holds a clear back.
	fx.srv.consoleBuild = psfBelow
	pzBeat(t, fx, "pi", "pi-1", 4096, func(m *status.BoxMetrics) { m.Release = psfBelow })
	code, out := pzDoor(t, fx, token, "old-worker", "12g")
	fsWant(t, "setting it", code, out, http.StatusConflict, psfC12)
	r := pzDoorOK(t, fx, token, "old-worker", "")
	st := pzRead(t, fx)
	if !maps.Equal(st.table, map[string]string{"sidekiq": "12g"}) || !maps.Equal(st.published, st.table) || st.pub.State != psStatePublished ||
		!slices.Equal(st.audits, []string{pzC44("sidekiq", "none", "12g"), pzC44("old-worker", "8g", "none")}) {
		t.Fatalf("after the clear: %+v", st)
	}
	if !maps.Equal(r.WantedProcessSizes, st.table) {
		t.Fatalf("reply wanted = %v", r.WantedProcessSizes)
	}
	// Clearing what is not there is the idempotent answer: nothing new.
	pzDoorOK(t, fx, token, "never-set", "")
	if again := pzRead(t, fx); again.revision != st.revision || len(again.audits) != 2 {
		t.Fatalf("clearing an absent entry wrote: %+v", again)
	}
}

// TestProcessSizeDeclaredByAnyServingRelease (Review Focus 5): instances of
// one app serve different releases, and one of them declares the worker.
func TestProcessSizeDeclaredByAnyServingRelease(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-pz-any", "pi-1")
	pzConsole(fx)
	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	pzShip(t, fx, "edge", "r1")
	pzShip(t, fx, "stable", "r2")
	pzRecord(t, fx, pzHost, "pi-1", nil)
	pzRecord(t, fx, "shop-b.example.com", "pi-1", func(r *provision.Record) { r.Channel = "stable" })
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	// No serving release declares any worker: PZ-51, not a list of none.
	fsWant(t, "a worker no serving release declares", code, out, http.StatusConflict, pzC51("sidekiq"))
	pzShip(t, fx, "stable", "r3", "sidekiq")
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	// mail-jobs is still declared by neither.
	code, out = pzDoor(t, fx, token, "mail-jobs", "8g")
	fsWant(t, "another undeclared worker", code, out, http.StatusConflict, pzC08("mail-jobs", "sidekiq"))
}

// TestProcessSizeUndeclaredListed: the GET lists the wanted sizes and the
// entries no serving release declares.
func TestProcessSizeUndeclaredListed(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-undeclared")
	if r := pzGet(t, fx, token); r.WantedProcessSizes != nil || r.UndeclaredProcessSizes != nil || r.ProcessSizePublication != nil {
		t.Fatalf("GET of an unsized app = %+v", r)
	}
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	pzSet(t, fx, "old-worker", "8g")
	r := pzGet(t, fx, token)
	if !maps.Equal(r.WantedProcessSizes, map[string]string{"sidekiq": "12g", "old-worker": "8g"}) ||
		!slices.Equal(r.UndeclaredProcessSizes, []string{"old-worker"}) {
		t.Fatalf("GET wanted %v, undeclared %v", r.WantedProcessSizes, r.UndeclaredProcessSizes)
	}
}

// TestEgressWriteKeepsProcessSizes: every policy write carries the table's
// sizes, and its publication goes through the same state. An app with no
// process size answers the PUT with the bytes it always did.
func TestEgressWriteKeepsProcessSizes(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-egress")
	set := pzDoorOK(t, fx, token, "sidekiq", "12g")
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(set.ETag))
	if code != http.StatusOK {
		t.Fatalf("the egress PUT = %d %s", code, out)
	}
	st := pzRead(t, fx)
	if !maps.Equal(st.published, map[string]string{"sidekiq": "12g"}) || st.pub.State != psStatePublished || st.pub.Revision != 2 || st.revision != 2 || len(st.audits) != 1 {
		t.Fatalf("after the egress PUT: %+v", st)
	}

	// The plain case: the reply has exactly the keys it had.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, _, out = policyReq(t, fx, http.MethodPut, "blog", token, `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("blog's PUT = %d %s", code, out)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &keys); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(keys))
	for k := range keys {
		got = append(got, k)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"etag", "not_checked", "policy"}) || strings.Contains(string(keys["policy"]), "process_sizes") {
		t.Fatalf("the plain PUT reply = %s", out)
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM app_process_size_publication p JOIN apps a ON a.lifetime = p.lifetime WHERE a.app = 'blog'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the plain PUT wrote %d publication rows (%v)", n, err)
	}
}

// TestProcessSizeDoorIsOperatorOnly: anyone but a system operator gets the
// bare 404 an unknown app gets, and so does an unknown app.
func TestProcessSizeDoorIsOperatorOnly(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-operator")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "alice@keymail.dev", "code-pz-member")
	want := canonicalNotFound(t)
	body := `{"type":"sidekiq","size":"12g"}`
	for name, c := range map[string][2]string{
		"a member":       {member, "shop"},
		"an unknown app": {token, "nope"},
	} {
		code, h, out := rawReq(t, http.MethodPut, pzDoorURL(fx, c[1]), c[0], body)
		if code != want.Status || out != want.Body || h.Get("Content-Type") != want.Type {
			t.Errorf("%s = %d %q; want the bare 404", name, code, out)
		}
	}
	if code, _, _ := rawReq(t, http.MethodPut, pzDoorURL(fx, "shop"), "", body); code != http.StatusUnauthorized {
		t.Errorf("no credential = %d; want 401", code)
	}
	pzWantNothing(t, fx, "a request that was not an operator's")
}

// TestProcessSizeDoorRefusedOnAHostClaimConsole (controller carry 1): the
// door, set and clear, refuses on a console with host claims or the claim
// SQL gate armed, before any write.
func TestProcessSizeDoorRefusedOnAHostClaimConsole(t *testing.T) {
	want := pzC50
	t.Run("host claims", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-claims")
		fx.srv.cfg.HostClaim = true
		for _, size := range []string{"12g", ""} {
			code, out := pzDoor(t, fx, token, "sidekiq", size)
			fsWant(t, "size "+size+" with host claims", code, out, http.StatusConflict, want)
		}
		fx.srv.cfg.HostClaim = false
		pzWantNothing(t, fx, "the refused requests")
	})
	t.Run("the gated store", func(t *testing.T) {
		st := openGatedStore(t)
		s := &Server{store: st, cfg: Config{SystemOperators: []string{"op@example.com"}, Releases: release.NewDirStore(t.TempDir())}}
		tables := func() [3]int {
			var n [3]int
			for i, table := range []string{"app_process_sizes", "app_process_size_publication", "console_obligations"} {
				if err := st.bootDB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n[i]); err != nil {
					t.Fatal(err)
				}
			}
			return n
		}
		before := tables()
		for _, size := range []string{"12g", ""} {
			req := httptest.NewRequest(http.MethodPut, "/api/cli/apps/bab/shop/policy/process-size",
				strings.NewReader(`{"type":"sidekiq","size":"`+size+`"}`))
			req.SetPathValue("account", "bab")
			req.SetPathValue("app", "shop")
			req = req.WithContext(context.WithValue(req.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "op@example.com"}))
			w := httptest.NewRecorder()
			s.handleAPIProcessSizePut(w, req)
			fsWant(t, "size "+size+" on a gated store", w.Code, w.Body.String(), http.StatusConflict, want)
		}
		if after := tables(); after != before {
			t.Fatalf("the refused requests changed the tables: %v -> %v", before, after)
		}
	})
}

// TestNoPolicyWriteCarriesProcessSizesOnAHostClaimConsole (carry 2): a
// policy write on a host-claim console publishes no process size, whatever
// its table holds.
func TestNoPolicyWriteCarriesProcessSizesOnAHostClaimConsole(t *testing.T) {
	fx, _ := pzReadyWorld(t, "code-pz-claims-write")
	pzSet(t, fx, "sidekiq", "12g")
	fx.srv.cfg.HostClaim = true
	acct := pzAccount(t, fx)
	sizes, _, err := fx.srv.policyProcessSizes(context.Background(), acct, "shop")
	if err != nil || sizes != nil {
		t.Fatalf("sizes to publish on a host-claim console = %v, %v; want none", sizes, err)
	}
}

// TestProcessSizeDoorAndPolicyPutDoNotDeadlock: the policy PUT and the
// process-size door on one app take the app's policy lock one after the
// other, whichever comes first, and the door holds the fleet lock, which
// another app's fleet-size PUT waits for and nothing else.
func TestProcessSizeDoorAndPolicyPutDoNotDeadlock(t *testing.T) {
	type result struct {
		code int
		out  string
	}
	put := func(fx *consoleFixture, token, app string) chan result {
		done := make(chan result, 1)
		go func() {
			code, _, out := policyReq(t, fx, http.MethodPut, app, token, `{"default_size":"12g"}`, policyCreate)
			done <- result{code, out}
		}()
		return done
	}
	door := func(fx *consoleFixture, token string) chan result {
		done := make(chan result, 1)
		go func() { code, out := pzDoor(t, fx, token, "sidekiq", "12g"); done <- result{code, out} }()
		return done
	}

	t.Run("the PUT first", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-lock-put")
		s := fx.srv
		parked, resume := make(chan struct{}), make(chan struct{})
		s.policyAfterBase = func(string, string) { close(parked); <-resume }
		putDone := put(fx, token, "shop")
		<-parked
		s.policyAfterBase = nil
		waiting, entered := make(chan struct{}), make(chan struct{})
		fx.st.setAppNameWaiting(func(_ int64, app string) {
			if app == "shop" {
				close(waiting)
			}
		})
		t.Cleanup(func() { fx.st.setAppNameWaiting(nil) })
		s.processSizeHooks.doorNameLocked = func(string, string) { close(entered) }
		doorDone := door(fx, token)
		<-waiting // the door holds the app lock and wants the policy lock
		select {
		case <-entered:
			close(resume)
			t.Fatal("the door passed the policy lock the PUT holds")
		default:
		}
		close(resume)
		if r := <-putDone; r.code != http.StatusOK {
			t.Fatalf("the PUT = %d %s", r.code, r.out)
		}
		if r := <-doorDone; r.code != http.StatusOK {
			t.Fatalf("the door = %d %s", r.code, r.out)
		}
		<-entered
		if st := pzRead(t, fx); !maps.Equal(st.published, map[string]string{"sidekiq": "12g"}) || st.revision != 2 {
			t.Fatalf("after both: %+v", st)
		}
	})
	t.Run("the door first", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-lock-door")
		s := fx.srv
		parked, resume := make(chan struct{}), make(chan struct{})
		s.processSizeHooks.doorNameLocked = func(string, string) { close(parked); <-resume }
		doorDone := door(fx, token)
		<-parked
		reached, entered := make(chan struct{}), make(chan struct{})
		s.policyBeforeLock = func(string, string) { close(reached) }
		s.policyAfterBase = func(string, string) { close(entered) }
		putDone := put(fx, token, "shop")
		<-reached
		select {
		case <-entered:
			close(resume)
			t.Fatal("the PUT passed the policy lock the door holds")
		default:
		}
		close(resume)
		if r := <-doorDone; r.code != http.StatusOK {
			t.Fatalf("the door = %d %s", r.code, r.out)
		}
		// The PUT was sent as a create and the door's object is there now.
		if r := <-putDone; r.code != http.StatusPreconditionFailed {
			t.Fatalf("the PUT = %d %s; want 412", r.code, r.out)
		}
		<-entered
	})
	t.Run("another app waits on the fleet lock only", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-pz-lock-fleet")
		placeBlog(t, fx)
		s := fx.srv
		parked, resume := make(chan struct{}), make(chan struct{})
		s.processSizeHooks.doorFleetLocked = func(string, string) {
			if !pzAppLockHeld(fx) || !pzNameLockHeld(fx) || !fpHeld(&s.replicaFloorMu) {
				t.Error("the door does not hold the app lock, the policy lock and the fleet lock")
			}
			close(parked)
			<-resume
		}
		doorDone := door(fx, token)
		<-parked
		wanted, passed := make(chan struct{}), make(chan struct{})
		s.replicaFloorHooks.sizeBeforeLock = func() { close(wanted) }
		s.replicaFloorHooks.sizeLocked = func() { close(passed) }
		blogBase := make(chan struct{})
		s.policyAfterBase = func(_, app string) {
			if app == "blog" {
				close(blogBase)
			}
		}
		putDone := put(fx, token, "blog")
		<-blogBase // blog's own policy lock was free
		<-wanted   // and its fleet-size PUT reached the fleet lock
		select {
		case <-passed:
			close(resume)
			t.Fatal("blog's fleet-size PUT passed the fleet lock the door holds")
		default:
		}
		close(resume)
		if r := <-doorDone; r.code != http.StatusOK {
			t.Fatalf("the door = %d %s", r.code, r.out)
		}
		if r := <-putDone; r.code != http.StatusOK {
			t.Fatalf("blog's PUT = %d %s", r.code, r.out)
		}
		<-passed
		if pzAppLockHeld(fx) || pzNameLockHeld(fx) || fpHeld(&s.replicaFloorMu) {
			t.Fatal("a lock is still held")
		}
	})
}

// TestProcessSizeFloorAndPromotionNeverBothPass (carry 3): the door holds
// the fleet lock from its floor barrier through its table write, so a
// publication below the floor either lands first and refuses the door, or
// is judged after the obligation is written and is refused.
func TestProcessSizeFloorAndPromotionNeverBothPass(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-lock-promo")
	s := fx.srv
	parked, resume := make(chan struct{}), make(chan struct{})
	// After the refusals (the barrier among them), before the transaction.
	s.processSizeHooks.doorBeforeRecord = func(string, string) {
		if !fpHeld(&s.replicaFloorMu) {
			t.Error("the door reached its write without the fleet lock")
		}
		close(parked)
		<-resume
	}
	doorDone := make(chan int, 1)
	go func() { code, _ := pzDoor(t, fx, token, "sidekiq", "12g"); doorDone <- code }()
	<-parked
	reached := make(chan struct{})
	s.replicaFloorHooks.beforeLock = func() { close(reached) }
	pubDone := make(chan error, 1)
	go func() {
		_, err := s.promoteHostUpdate(context.Background(), fcRelease(psfBelow), "router", "stable", release.SystemPromoteOptions{})
		pubDone <- err
	}()
	<-reached // the publication waits for the fleet lock
	select {
	case err := <-pubDone:
		close(resume)
		t.Fatalf("the publication did not wait for the door: %v", err)
	default:
	}
	close(resume)
	if code := <-doorDone; code != http.StatusOK {
		t.Fatalf("the door = %d", code)
	}
	if err := <-pubDone; !errors.Is(err, errReplicaFloorPromotion) || err.Error() != psfC49 {
		t.Fatalf("the publication after the door = %v; want PZ-49", err)
	}
	if v := rfPointer(t, fx, "stable"); v != "" {
		t.Fatalf("stable points at %q", v)
	}
}

// TestCopiesDoorBelowFloorAnswersTheFloor (carry 6): for a worker-only app
// with the console below the process sizes floor, the copies door answers
// PZ-12, not a count of boxes with room.
func TestCopiesDoorBelowFloorAnswersTheFloor(t *testing.T) {
	fx, token := copiesWorld(t)
	for _, b := range []string{"pi-1", "pi-2"} {
		pzBeat(t, fx, "pi", b, 32768, nil)
	}
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	pzSet(t, fx, "sidekiq", "12g")
	fx.srv.cfg.Key = fx.priv
	fx.srv.consoleBuild = psfBelow
	code, out := copiesPut(t, fx, token, `{"copies":2}`)
	fsWant(t, "copies 2 with the console below the floor", code, out, http.StatusConflict, psfC12)
}
