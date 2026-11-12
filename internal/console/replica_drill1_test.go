package console

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// TestReplicaInstanceRetryCopiesOne (#511 drill 1, R20): `carlos instances
// retry` on an instance at copies 1 whose stateless release failed arms
// the durable RetryOf on its record, as for copies above 1. It refused
// ("not held back by a failed build, as far as its box last reported"):
// with no copy assignment the door asked only the box's failure book,
// which a failed stateless release never enters.
func TestReplicaInstanceRetryCopiesOne(t *testing.T) {
	fx := newIxFx(t, "replica-retry-one")
	b1, _, _ := ixFleetWorld(t, fx, fx.acct)
	rec, _ := ixRecord(t, fx, ixHost)
	if err := provision.SetRecordFleetBox(context.Background(), fx.rel, fx.acct, "shop", ixHost, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
	code, raw := replicaPost(t, fx, base+"/coordinator", "home/b1", b1, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
	if code != 200 {
		t.Fatalf("acquire %d %s", code, raw)
	}
	var reply replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	var d replicas.Deploy
	for _, op := range []string{"begin", "releasing", "failed"} {
		code, raw = replicaPost(t, fx, base+"/release", "home/b1", b1, map[string]any{"incarnation": inc, "op": op, "id": "deploy-1", "term": reply.Lease.Term, "revision": d.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
		if code != 200 {
			t.Fatalf("%s %d %s", op, code, raw)
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := ixRecord(t, fx, ixHost); got.ReplicaAssignment != nil || got.ReplicaDeploy.Phase != "failed" {
		t.Fatalf("not a failed release at copies 1: %+v", got)
	}
	u := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/shop/instances/" + ixHost + "/retry"
	code, _, body := rawReq(t, http.MethodPost, u, fx.owner, `{}`)
	if code != http.StatusOK {
		t.Fatalf("retry of a failed stateless release at copies 1 = %d %s", code, body)
	}
	got, _ := ixRecord(t, fx, ixHost)
	if d := got.ReplicaDeploy; !replicas.RetryRequested(d) || !strings.HasPrefix(d.RetryRequest, "retry:") {
		t.Fatalf("the record's retry was not armed: %+v", d)
	}
}

// smallBoxBeat is box's heartbeat as a 1858 MiB box reports it (the
// drill's t4g.small): standard (512 MiB) is more than a quarter of it.
func smallBoxBeat(t *testing.T, fx *consoleFixture, box string) {
	t.Helper()
	host, ver := "a.example.com", "v1"
	if box == "pi-2" {
		host, ver = "b.example.com", "v2"
	}
	total := int64(1858) << 20
	hosts := map[string]status.HostRollout{host: {Account: fx.sqid, App: "shop", Serving: ver, Installed: ver, Awake: true}}
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: release.StatelessReplicasFloor, PrevRelease: "none", RootfsReady: true, MemTotalBytes: &total, Rollout: &status.RolloutReport{Hosts: hosts}}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// TestCopiesRefusedWithoutRoomForSize (#511 drill 1, F2/R19): the copies
// door refuses copies N when fewer than N boxes are eligible for the
// app's effective size, its default (standard) included, by placement's
// own predicate. In the drill both boxes were 1858 MiB, too small for
// standard, and copies 2 was accepted, then placed on no box. Once the
// app's size is small, the same count is accepted.
func TestCopiesRefusedWithoutRoomForSize(t *testing.T) {
	fx, token := copiesWorld(t)
	for _, box := range []string{"pi-1", "pi-2"} {
		smallBoxBeat(t, fx, box)
	}
	want := "2 copies need 2 boxes with room for size standard. this fleet has 0. choose a smaller size"
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("copies 2 with no box room for standard: %d %s", code, out)
	}
	if m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop"); err != nil || appconfig.CopiesOf(m) != 1 {
		t.Fatalf("the refused count was written: %v", err)
	}
	p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1, SignedAt: time.Now(), DefaultSize: "small"}
	if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, fx.priv, p, ""); err != nil {
		t.Fatal(err)
	}
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusOK {
		t.Fatalf("copies 2 at size small: %d %s", code, out)
	}
}

// TestReplicaPlacementKeepsRunningCopy (#511 drill 1, F2/R19): copies 2
// is set while the boxes' memory is unknown; then both report 1858 MiB,
// too small for standard. Placement would have put each instance's
// running copy in Retiring with no box assigned, and its box removed it.
// Now it writes nothing: each record keeps its FleetBox, and the pass
// reports the placement blocked.
func TestReplicaPlacementKeepsRunningCopy(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	for _, box := range []string{"pi-1", "pi-2"} {
		smallBoxBeat(t, fx, box)
	}
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	err = fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now())
	if err == nil || !strings.Contains(err.Error(), "placement blocked") {
		t.Fatalf("placement did not report itself blocked: %v", err)
	}
	for host, box := range map[string]string{"a.example.com": "pi-1", "b.example.com": "pi-2"} {
		rec := shopRec(t, fx, host)
		if rec.ReplicaAssignment != nil || rec.FleetBox != box {
			t.Fatalf("%s: placement moved the running copy: FleetBox %q, assignment %+v", host, rec.FleetBox, rec.ReplicaAssignment)
		}
	}
}

// sizedBeat is box's heartbeat reporting mib of memory, at the floor,
// serving the copies-1 instance copiesWorld put on it (none for pi-3).
func sizedBeat(t *testing.T, fx *consoleFixture, box string, mib int64) {
	t.Helper()
	hosts := map[string]status.HostRollout{}
	switch box {
	case "pi-1":
		hosts["a.example.com"] = status.HostRollout{Account: fx.sqid, App: "shop", Serving: "v1", Installed: "v1", Awake: true}
	case "pi-2":
		hosts["b.example.com"] = status.HostRollout{Account: fx.sqid, App: "shop", Serving: "v2", Installed: "v2", Awake: true}
	}
	total := mib << 20
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: release.StatelessReplicasFloor, PrevRelease: "none", RootfsReady: true, MemTotalBytes: &total, Rollout: &status.RolloutReport{Hosts: hosts}}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// TestReplicaRaiseKeepsServingBox (#511 drill 1 round 1, Astra A2 and
// Fable M3): a heterogeneous fleet, small pi-1 serving a.example.com at
// copies 1, large pi-2 and pi-3. Raising copies never retires pi-1:
//   - at size standard pi-1 has no room, and the door refuses, naming it,
//     although pi-2 and pi-3 could take the count;
//   - at size small the door admits, and placement keeps pi-1;
//   - when the size grows afterwards, placement reports itself blocked
//     and keeps pi-1, rather than move the copy to pi-3.
func TestReplicaRaiseKeepsServingBox(t *testing.T) {
	fx, token := copiesWorld(t)
	reg := openTestReg(t, fx)
	defer reg.Close()
	registerFleetBox(t, reg, "pi", "pi-3")
	sizedBeat(t, fx, "pi-1", 1858)
	sizedBeat(t, fx, "pi-2", 8192)
	sizedBeat(t, fx, "pi-3", 8192)
	want := "pi-1 serves a copy of a.example.com and has no room for size standard. choose a smaller size or move the instance first"
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("copies 2 with the serving box too small: %d %s", code, out)
	}
	policy := func(rev uint64, size string) {
		t.Helper()
		_, cur, _ := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop"))
		p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: rev, SignedAt: time.Now(), DefaultSize: size}
		if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, fx.priv, p, cur); err != nil {
			t.Fatal(err)
		}
	}
	policy(1, "small")
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusOK {
		t.Fatalf("copies 2 at size small: %d %s", code, out)
	}
	relabelPass(t, fx)
	a := shopRec(t, fx, "a.example.com")
	if a.ReplicaAssignment == nil || !a.ReplicaAssignment.Contains("pi-1") {
		t.Fatalf("placement left out the serving box: %+v", a.ReplicaAssignment)
	}
	policy(2, "large")
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now()); err == nil || !strings.Contains(err.Error(), "placement blocked: pi-1") {
		t.Fatalf("placement did not report pi-1 blocked: %v", err)
	}
	if a := shopRec(t, fx, "a.example.com"); !a.ReplicaAssignment.Contains("pi-1") || slices.Contains(a.ReplicaAssignment.Retiring, "pi-1") {
		t.Fatalf("placement retired the serving box: %+v", a.ReplicaAssignment)
	}
}

// TestLowerCopiesNotRefusedByServingBox (#511 drill 1 round 2): the door's
// serving-box check applies only when copies are raised. At size small
// copies 3 places a.example.com on pi-1, pi-2 and pi-3; the size then
// grows past small pi-1's room. Lowering to 2, and then to 1, is accepted.
func TestLowerCopiesNotRefusedByServingBox(t *testing.T) {
	fx, token := copiesWorld(t)
	reg := openTestReg(t, fx)
	defer reg.Close()
	registerFleetBox(t, reg, "pi", "pi-3")
	sizedBeat(t, fx, "pi-1", 1858)
	sizedBeat(t, fx, "pi-2", 8192)
	sizedBeat(t, fx, "pi-3", 8192)
	policy := func(rev uint64, size string) {
		t.Helper()
		_, cur, _ := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop"))
		p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: rev, SignedAt: time.Now(), DefaultSize: size}
		if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, fx.priv, p, cur); err != nil {
			t.Fatal(err)
		}
	}
	policy(1, "small")
	if code, out := copiesPut(t, fx, token, `{"copies":3}`); code != http.StatusOK {
		t.Fatalf("copies 3 at size small: %d %s", code, out)
	}
	relabelPass(t, fx)
	if a := shopRec(t, fx, "a.example.com"); a.ReplicaAssignment == nil || !a.ReplicaAssignment.Contains("pi-1") {
		t.Fatalf("pi-1 is not a member: %+v", a.ReplicaAssignment)
	}
	policy(2, "large")
	for _, n := range []string{"2", "1"} {
		if code, out := copiesPut(t, fx, token, `{"copies":`+n+`}`); code != http.StatusOK {
			t.Fatalf("lowering to %s with pi-1 out of room: %d %s", n, code, out)
		}
	}
}
