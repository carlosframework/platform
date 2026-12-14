package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// replicaDeployFixture is the fleet API fixture with shop's record assigned
// to b1 and b2, both active, b1 coordinating, and deploy-1's release passed.
func replicaDeployFixture(t *testing.T) (fx *interactiveFx, b1, b2, inc, term string) {
	t.Helper()
	fx = newIxFx(t, "replica-deploy")
	b1, b2, _ = ixFleetWorld(t, fx, fx.acct)
	rec, _ := ixRecord(t, fx, ixHost)
	if err := provision.SetRecordFleetBox(context.Background(), fx.rel, fx.acct, "shop", ixHost, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	replicaBeat(t, fx, "b1", time.Now())
	replicaBeat(t, fx, "b2", time.Now())
	replaceRecord(t, fx, func(r *provision.Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: r.RecordSeq, Desired: 2, Boxes: []string{"b1", "b2"}}
	})
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
	code, raw := replicaPost(t, fx, base+"/coordinator", "home/b1", b1, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
	if code != 200 {
		t.Fatalf("acquire %d %s", code, raw)
	}
	var reply replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	term = reply.Lease.Term
	var d replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		code, raw = replicaPost(t, fx, base+"/release", "home/b1", b1, map[string]any{"incarnation": inc, "op": op, "id": "deploy-1", "term": term, "revision": d.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
		if code != 200 {
			t.Fatalf("%s %d %s", op, code, raw)
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
	}
	return fx, b1, b2, inc, term
}

// replicaBeat writes box's heartbeat in fleet home, generated at.
func replicaBeat(t *testing.T, fx *interactiveFx, box string, at time.Time) {
	t.Helper()
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/home/"), status.Box{Label: box, GeneratedAt: at}); err != nil {
		t.Fatal(err)
	}
}

func replaceRecord(t *testing.T, fx *interactiveFx, f func(*provision.Record)) {
	t.Helper()
	key := provision.RecordKey(fx.acct, "shop", ixHost)
	raw, etag, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	var rec provision.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	f(&rec)
	raw, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
}

// TestReplicaDeployFleetAPIConsole: POST .../deploy carries the swap. The
// console orders the active assigned boxes itself, the coordinator grants
// one permit at a time under its term, only the permit's box acknowledges
// it, and the deploy closes once every ordered box switched.
func TestReplicaDeployFleetAPIConsole(t *testing.T) {
	fx, b1, b2, inc, term := replicaDeployFixture(t)
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost + "/deploy"
	var d replicas.Deploy
	post := func(identity, token string, p map[string]any) (int, []byte) {
		p["incarnation"], p["id"], p["target"] = inc, "deploy-1", replicas.Build{Version: "v1", Digest: "digest"}
		if _, ok := p["revision"]; !ok {
			p["revision"] = d.Revision
		}
		code, raw := replicaPost(t, fx, base, identity, token, p)
		if code == 200 {
			d = replicas.Deploy{}
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
		}
		return code, raw
	}
	rec, _ := ixRecord(t, fx, ixHost)
	d = *rec.ReplicaDeploy
	// The payload never chooses the order, and the box is its tunnel identity.
	for _, spoof := range []map[string]any{
		{"op": "order", "term": term, "order": []string{"b2"}},
		{"op": "order", "term": term, "bootstrap": true},
		{"op": "order", "term": term, "box": "b2"},
	} {
		if code, raw := post("home/b1", b1, spoof); code != 404 {
			t.Fatalf("spoofed order: %d %s", code, raw)
		}
	}
	if code, raw := post("home/b2", b2, map[string]any{"op": "order", "term": term}); code != 409 {
		t.Fatalf("non-coordinator ordered: %d %s", code, raw)
	}
	if code, raw := post("home/b1", b1, map[string]any{"op": "order", "term": term}); code != 200 || !slices.Equal(d.Swap.Order, []string{"b1", "b2"}) || d.Swap.Bootstrap {
		t.Fatalf("order: %d %s", code, raw)
	}
	for _, box := range []struct{ label, token string }{{"b1", b1}, {"b2", b2}} {
		if code, raw := post("home/b1", b1, map[string]any{"op": "permit", "term": term, "grant": box.label}); code != 200 || d.Swap.ActiveBox != box.label {
			t.Fatalf("permit %s: %d %s", box.label, code, raw)
		}
		other := map[string]string{"b1": "b2", "b2": "b1"}[box.label]
		otherToken := map[string]string{"b1": b2, "b2": b1}[box.label]
		if code, _ := post("home/"+other, otherToken, map[string]any{"op": "ack", "permit": d.Swap.Permit, "switched": true}); code != 409 {
			t.Fatalf("%s acked %s's permit", other, box.label)
		}
		if code, _ := post("home/"+box.label, box.token, map[string]any{"op": "ack", "permit": d.Swap.Permit - 1, "switched": true}); code != 409 {
			t.Fatal("ack of another permit revision")
		}
		if code, _ := post("home/"+box.label, box.token, map[string]any{"op": "permit", "term": term, "grant": box.label}); code != 409 {
			t.Fatal("a box granted itself a permit")
		}
		if code, raw := post("home/"+box.label, box.token, map[string]any{"op": "ack", "permit": d.Swap.Permit, "switched": true}); code != 200 || d.Swap.ActiveBox != "" {
			t.Fatalf("ack %s: %d %s", box.label, code, raw)
		}
	}
	if code, raw := post("home/b1", b1, map[string]any{"op": "done", "term": term}); code != 200 || d.Phase != "done" {
		t.Fatalf("done: %d %s", code, raw)
	}
	got, _ := ixRecord(t, fx, ixHost)
	if got.ReplicaDeploy.Phase != "done" || !slices.Equal(got.ReplicaDeploy.Swap.Completed, []string{"b1", "b2"}) {
		t.Fatalf("record: %+v", got.ReplicaDeploy)
	}
	if replicaDeployStatus(got) != replicaDeployDone {
		t.Fatalf("status %q", replicaDeployStatus(got))
	}
}

// TestReplicaDeployOrderOmitsDownBoxes: a box the roster no longer lists
// as active, or one still active whose heartbeat went stale, is left out of
// the order and gets no permit; with none up the coordinator's own copy
// starts alone and is reported as a bootstrap, through the API.
func TestReplicaDeployOrderOmitsDownBoxes(t *testing.T) {
	for _, down := range []string{"detached", "stale"} {
		t.Run(down, func(t *testing.T) {
			fx, b1, _, inc, term := replicaDeployFixture(t)
			reg, err := openRegistry(fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			if down == "detached" {
				if err := reg.SetFleetBoxStatus("home", "b2", "detached"); err != nil {
					t.Fatal(err)
				}
			} else {
				replicaBeat(t, fx, "b2", time.Now().Add(-time.Hour))
			}
			rec, _ := ixRecord(t, fx, ixHost)
			order, bootstrap, err := fx.srv.replicaDeployOrder(context.Background(), rec, "b1")
			if err != nil || bootstrap || !slices.Equal(order, []string{"b1"}) {
				t.Fatalf("down box ordered: %v %t %v", order, bootstrap, err)
			}
			// Nothing is up: the coordinator's copy bootstraps alone.
			replicaBeat(t, fx, "b1", time.Now().Add(-time.Hour))
			code, raw := replicaPost(t, fx, "/api/fleet/replicas/"+fx.acct+"/shop/"+ixHost+"/deploy", "home/b1", b1, map[string]any{"incarnation": inc, "op": "order", "id": "deploy-1", "term": term, "revision": rec.ReplicaDeploy.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
			var d replicas.Deploy
			if code != 200 || json.Unmarshal(raw, &d) != nil || !d.Swap.Bootstrap || !slices.Equal(d.Swap.Order, []string{"b1"}) {
				t.Fatalf("bootstrap: %d %s", code, raw)
			}
			got, _ := ixRecord(t, fx, ixHost)
			if replicaDeployStatus(got) != replicaDeployBootstrap {
				t.Fatal("bootstrap reported as a rolling deploy")
			}
		})
	}
}

// TestReplicaReleaseOldBoxFreshIDRefusedConsole (R9 at the v0.34 door): a
// box running Plans 1-3 code posts a plain begin with a fresh ID for the
// unchanged target; after released, failed or unknown it is refused unless
// the console recorded an explicit retry of that attempt.
func TestReplicaReleaseOldBoxFreshIDRefusedConsole(t *testing.T) {
	for _, end := range []string{"released", "failed", "unknown"} {
		t.Run(end, func(t *testing.T) {
			fx, token, inc := replicaAPIFixture(t)
			base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
			code, raw := replicaPost(t, fx, base+"/coordinator", "home/b1", token, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
			if code != 200 {
				t.Fatalf("%d %s", code, raw)
			}
			var reply replicas.CoordinatorReply
			_ = json.Unmarshal(raw, &reply)
			target := replicas.Build{Version: "v1", Digest: "digest"}
			var d replicas.Deploy
			for _, op := range []string{"begin", "releasing", end} {
				code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, map[string]any{"incarnation": inc, "op": op, "id": "deploy-1", "term": reply.Lease.Term, "revision": d.Revision, "target": target})
				if code != 200 {
					t.Fatalf("%s %d %s", op, code, raw)
				}
				_ = json.Unmarshal(raw, &d)
			}
			fresh := map[string]any{"incarnation": inc, "op": "begin", "id": "deploy-fresh", "term": reply.Lease.Term, "revision": d.Revision, "target": target}
			if code, raw := replicaPost(t, fx, base+"/release", "home/b1", token, fresh); code != 409 {
				t.Fatalf("old box started a second run: %d %s", code, raw)
			}
			rec, _ := ixRecord(t, fx, ixHost)
			_, err := fx.srv.requestHostRetry(context.Background(), fx.acct, "shop", ixHost, heldRestriction{build: "v1", book: "book", epoch: 1})
			if end == "released" {
				after, _ := ixRecord(t, fx, ixHost)
				if err != nil || after.RecordSeq != rec.RecordSeq {
					t.Fatalf("passed release retried: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rec, _ = ixRecord(t, fx, ixHost)
			fresh["revision"] = rec.ReplicaDeploy.Revision
			if code, _ := replicaPost(t, fx, base+"/release", "home/b1", token, fresh); code != 409 {
				t.Fatal("a plain begin consumed the retry")
			}
			fresh["retry_of"] = "deploy-1"
			if code, raw := replicaPost(t, fx, base+"/release", "home/b1", token, fresh); code != 200 {
				t.Fatalf("retry begin: %d %s", code, raw)
			}
		})
	}
}

// TestReplicaRetryRefusedWhileSwitchOpen: an explicit retry, host or
// app-wide, is refused with SR-4-C31 while a copy's switch is unresolved,
// and writes nothing: no retry intent, no signed grant, no pointer.
func TestReplicaRetryRefusedWhileSwitchOpen(t *testing.T) {
	fx, _, _, _, _ := replicaDeployFixture(t)
	replaceRecord(t, fx, func(r *provision.Record) {
		r.ReplicaDeploy.Swap = replicas.Swap{Order: []string{"b1", "b2"}, ActiveBox: "b2", Permit: r.ReplicaDeploy.Revision, Halted: true}
	})
	before, _ := ixRecord(t, fx, ixHost)
	bucket := bucketSnapshot(t, fx.rel)
	_, err := fx.srv.requestHostRetry(context.Background(), fx.acct, "shop", ixHost, heldRestriction{build: "v1", book: "book", epoch: 1})
	if !errors.Is(err, provision.ErrReplicaSwitchOpen) || !strings.Contains(err.Error(), "another deploy is still finishing a copy's switch") {
		t.Fatalf("host retry: %v", err)
	}
	unlock := fx.srv.lockApp(fx.acct, "shop")
	_, err = fx.srv.channelReplicaRetryTargets(context.Background(), fx.acct, "shop", before.Channel, "v1", "request-1")
	unlock()
	if !errors.Is(err, provision.ErrReplicaSwitchOpen) {
		t.Fatalf("promote retry: %v", err)
	}
	if after := bucketSnapshot(t, fx.rel); !reflect.DeepEqual(after, bucket) {
		t.Fatal("refused retry wrote")
	}
	if !strings.Contains(replicaDeployStatus(before), "not been confirmed") {
		t.Fatalf("halted status %q", replicaDeployStatus(before))
	}
}

// TestReplicaDeployWritesHoldTheAppLock is the API lock witness for the
// two new console record writers: every record write the swap door and the
// retry request make lands while the writing goroutine holds the app lock.
func TestReplicaDeployWritesHoldTheAppLock(t *testing.T) {
	fx, b1, _, inc, term := replicaDeployFixture(t)
	ds, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T", fx.rel)
	}
	key := provision.RecordKey(fx.acct, "shop", ixHost)
	var writes, unlocked atomic.Int32
	prev := ds.putWitness.Load() // the fixture's witnesses, kept running
	w := func(k string, body, before []byte) {
		if prev != nil && *prev != nil {
			(*prev)(k, body, before)
		}
		if k != key {
			return
		}
		if _, console := consoleCaller(); !console {
			return
		}
		writes.Add(1)
		if !fx.srv.appLocks.held(fx.acct+"/shop") || !stackHoldsAppLock(t) {
			unlocked.Add(1)
		}
	}
	ds.putWitness.Store(&w)
	defer ds.putWitness.Store(prev)
	rec, _ := ixRecord(t, fx, ixHost)
	code, raw := replicaPost(t, fx, "/api/fleet/replicas/"+fx.acct+"/shop/"+ixHost+"/deploy", "home/b1", b1, map[string]any{"incarnation": inc, "op": "order", "id": "deploy-1", "term": term, "revision": rec.ReplicaDeploy.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
	if code != 200 {
		t.Fatalf("order: %d %s", code, raw)
	}
	replaceRecord(t, fx, func(r *provision.Record) { r.ReplicaDeploy.Phase = "failed"; r.ReplicaDeploy.Swap = replicas.Swap{} })
	if _, err := fx.srv.requestHostRetry(context.Background(), fx.acct, "shop", ixHost, heldRestriction{build: "v1", book: "book", epoch: 1}); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 2 || unlocked.Load() != 0 {
		t.Fatalf("writes %d, without the app lock %d", writes.Load(), unlocked.Load())
	}
}

// promoteRetryWorld is titogo with abc1234 on canary/x and two instances on
// that channel whose replicated attempts for abc1234 are a and b.
func promoteRetryWorld(t *testing.T) (fx *consoleFixture, token, url string, put func(host string, d replicas.Deploy)) {
	t.Helper()
	fx = newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	shipVersion(t, fx, "titogo", "def5678")
	token = cliToken(t, fx, "paul@keymail.dev", "code-replica-promote-retry")
	url = fx.ts.URL + "/api/cli/apps/bab/titogo/promote"
	if status, out := postJSON(t, url, map[string]string{"version": "abc1234", "channel": "canary/x"}, token); status != http.StatusOK {
		t.Fatalf("promote = %d %v", status, out)
	}
	put = func(host string, d replicas.Deploy) {
		t.Helper()
		ctx := context.Background()
		key := provision.RecordKey(release.OpsAccount, "titogo", host)
		raw, etag, err := fx.rel.Get(ctx, key)
		if err != nil {
			rec := provision.Record{Schema: 1, Account: release.OpsAccount, App: "titogo", Host: host, Slug: strings.SplitN(host, ".", 2)[0], Channel: "canary/x", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
			if err := provision.CreateRecord(provision.WithRecordSequence(ctx), fx.rel, rec); err != nil {
				t.Fatal(err)
			}
			raw, etag, err = fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
		}
		var rec provision.Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		d.Incarnation, _ = provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		rec.ReplicaDeploy = &d
		raw, _ = json.Marshal(rec)
		if _, err := fx.rel.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	return fx, token, url, put
}

// TestReplicaPromoteRetryRefusalWritesNothing: `carlos promote --retry`
// judges every affected instance and the ladder before it arms any retry.
// An open switch on one instance, or a renewal the ladder refuses, leaves
// the bucket exactly as it was; an accepted retry arms every failed
// attempt on the channel before the serial is bumped.
func TestReplicaPromoteRetryRefusalWritesNothing(t *testing.T) {
	fx, token, url, put := promoteRetryWorld(t)
	failed := replicas.Deploy{ID: "deploy-a", Target: replicas.Build{Version: "abc1234", Digest: "d"}, Phase: "failed", Term: "t", Revision: 3}
	put("a.titogo.example.com", failed)
	open := failed
	open.ID, open.Phase, open.Swap = "deploy-b", "released", replicas.Swap{Order: []string{"pi-1"}, ActiveBox: "pi-1", Permit: 3}
	put("b.titogo.example.com", open)
	before := bucketSnapshot(t, fx.rel)
	status, out := postJSON(t, url, map[string]any{"version": "abc1234", "channel": "canary/x", "retry": true}, token)
	if status != http.StatusConflict || !strings.Contains(str(t, out, "error"), "another deploy is still finishing a copy's switch") {
		t.Fatalf("open switch: %d %v", status, out)
	}
	if !reflect.DeepEqual(bucketSnapshot(t, fx.rel), before) {
		t.Fatal("a refused retry armed an instance or moved the pointer")
	}
	// The ladder refuses a renewal of a version the channel does not name.
	put("b.titogo.example.com", replicas.Deploy{ID: "deploy-b", Target: replicas.Build{Version: "def5678", Digest: "d"}, Phase: "failed", Term: "t", Revision: 3})
	put("a.titogo.example.com", failed)
	before = bucketSnapshot(t, fx.rel)
	status, out = postJSON(t, url, map[string]any{"version": "def5678", "channel": "canary/x", "retry": true}, token)
	if status == http.StatusOK {
		t.Fatalf("ladder accepted a renewal of a version the channel does not name: %v", out)
	}
	if !reflect.DeepEqual(bucketSnapshot(t, fx.rel), before) {
		t.Fatal("a ladder refusal armed a retry")
	}
	// Accepted: the failed attempt on the channel is armed, the other build's is not.
	status, out = postJSON(t, url, map[string]any{"version": "abc1234", "channel": "canary/x", "retry": true}, token)
	if status != http.StatusOK {
		t.Fatalf("retry = %d %v", status, out)
	}
	a, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", "a.titogo.example.com")
	if err != nil || !replicas.RetryRequested(a.ReplicaDeploy) {
		t.Fatalf("accepted retry did not arm a: %+v %v", a, err)
	}
	b, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", "b.titogo.example.com")
	if err != nil || replicas.RetryRequested(b.ReplicaDeploy) {
		t.Fatalf("another build was armed: %+v %v", b, err)
	}
}

// TestReplicaPromoteRetryUnreadableWritesNothing: a record of the app that
// cannot be decoded could hold an open switch, so `promote --retry` refuses
// with SR-4-C41 and the bucket is left exactly as it was.
func TestReplicaPromoteRetryUnreadableWritesNothing(t *testing.T) {
	fx, token, url, put := promoteRetryWorld(t)
	put("a.titogo.example.com", replicas.Deploy{ID: "deploy-a", Target: replicas.Build{Version: "abc1234", Digest: "d"}, Phase: "failed", Term: "t", Revision: 3})
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(release.OpsAccount, "titogo", "c.titogo.example.com"), []byte("{not a record"), ""); err != nil {
		t.Fatal(err)
	}
	before := bucketSnapshot(t, fx.rel)
	status, out := postJSON(t, url, map[string]any{"version": "abc1234", "channel": "canary/x", "retry": true}, token)
	if status != http.StatusBadGateway || !strings.Contains(str(t, out, "error"), "could not be read, so nothing was retried") {
		t.Fatalf("unreadable: %d %v", status, out)
	}
	if !reflect.DeepEqual(bucketSnapshot(t, fx.rel), before) {
		t.Fatal("a refused retry wrote")
	}
}

// TestReplicaPromoteRetryReplayIsKeyed: the CLI's request_id keys the
// retry. Replaying the same request after its write to B failed and A's
// retried release failed finishes only B; a new request retries A again.
func TestReplicaPromoteRetryReplayIsKeyed(t *testing.T) {
	fx, token, url, put := promoteRetryWorld(t)
	build := replicas.Build{Version: "abc1234", Digest: "d"}
	put("a.titogo.example.com", replicas.Deploy{ID: "a1", Target: build, Phase: "failed", Term: "t", Revision: 3})
	put("b.titogo.example.com", replicas.Deploy{ID: "b1", Target: build, Phase: "failed", Term: "t", Revision: 3})
	retry := func(id string) {
		t.Helper()
		if status, out := postJSON(t, url, map[string]any{"version": "abc1234", "channel": "canary/x", "retry": true, "request_id": id}, token); status != http.StatusOK {
			t.Fatalf("retry %s: %d %v", id, status, out)
		}
	}
	get := func(host string) *replicas.Deploy {
		t.Helper()
		rec, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", host)
		if err != nil {
			t.Fatal(err)
		}
		return rec.ReplicaDeploy
	}
	retry("r1")
	key := get("a.titogo.example.com").RetryRequest
	if key == "" || get("b.titogo.example.com").RetryRequest != key {
		t.Fatal("request not recorded on its intent")
	}
	// B's write is as if it failed; A's retry ran and failed.
	put("b.titogo.example.com", replicas.Deploy{ID: "b1", Target: build, Phase: "failed", Term: "t", Revision: 3})
	put("a.titogo.example.com", replicas.Deploy{ID: "a2", Target: build, Phase: "failed", Term: "t2", RetryOf: "a1", RetryRequest: key, Revision: 6})
	retry("r1")
	if a := get("a.titogo.example.com"); replicas.RetryRequested(a) {
		t.Fatalf("replay re-armed A's newer attempt: %+v", a)
	}
	if b := get("b.titogo.example.com"); !replicas.RetryRequested(b) || b.RetryRequest != key {
		t.Fatalf("replay did not finish B: %+v", b)
	}
	retry("r2")
	if a := get("a.titogo.example.com"); !replicas.RetryRequested(a) || a.ID != "a2" || a.RetryRequest == key {
		t.Fatalf("a new request did not retry A: %+v", a)
	}
}

// TestReplicaPromoteRetryStaleReplayRefused: the reviewer's case through
// the promote door. r1 reached A but not B; r2 then retried B and B2
// failed. Replaying r1 is refused with SR-4-C42 and writes nothing.
func TestReplicaPromoteRetryStaleReplayRefused(t *testing.T) {
	fx, token, url, put := promoteRetryWorld(t)
	build := replicas.Build{Version: "abc1234", Digest: "d"}
	r1 := promoteRetryRequest("canary/x", "abc1234", "r1")
	r2 := promoteRetryRequest("canary/x", "abc1234", "r2")
	put("a.titogo.example.com", replicas.Deploy{ID: "a1", Target: build, Phase: "failed", Term: "t", Revision: 3, RetryOf: "a1", RetryRequest: r1})
	put("b.titogo.example.com", replicas.Deploy{ID: "b2", Target: build, Phase: "failed", Term: "t2", Revision: 6, RetryOf: "b1", RetryRequest: r2})
	before := bucketSnapshot(t, fx.rel)
	status, out := postJSON(t, url, map[string]any{"version": "abc1234", "channel": "canary/x", "retry": true, "request_id": "r1"}, token)
	if status != http.StatusConflict || !strings.Contains(str(t, out, "error"), "the instances changed since this retry was requested") {
		t.Fatalf("stale replay: %d %v", status, out)
	}
	if !reflect.DeepEqual(bucketSnapshot(t, fx.rel), before) {
		t.Fatal("a refused replay wrote")
	}
}

// TestReplicaSwapWorkersFailedStatus (fix round 2): a deploy halted because
// a box's new workers failed says so, naming the box (SR-4-C46); any other
// halt keeps SR-4-C16.
func TestReplicaSwapWorkersFailedStatus(t *testing.T) {
	rec := provision.Record{ReplicaAssignment: &replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}},
		ReplicaDeploy: &replicas.Deploy{ID: "deploy-2", Phase: "released", Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true, WorkersFailed: "a"}}}
	if got, want := replicaDeployStatus(rec), "the new build's workers failed on a, so the deploy stopped. other copies keep serving"; got != want {
		t.Fatalf("status %q, want %q", got, want)
	}
	rec.ReplicaDeploy.Swap.WorkersFailed = ""
	if got := replicaDeployStatus(rec); got != replicaDeployHalted {
		t.Fatalf("other halt: %q", got)
	}
	// #511 final wave, item 3: a switched copy whose new build then failed
	// says so, naming the box (SR-4-C79).
	rec.ReplicaDeploy.Swap.WebFailed = "a"
	if got, want := replicaDeployStatus(rec), "the new build stopped working on a after its switch, so the deploy stopped. other copies keep serving"; got != want {
		t.Fatalf("status %q, want %q", got, want)
	}
}

// TestReplicaInstanceRetryArmsTheRecord (#511 final wave, item 8; Fable
// I3): the instance retry door, for a replicated host whose deploy failed,
// arms the durable RetryOf on the record whichever box's report the
// console joined for the host, even when no report holds it (no box grant
// is signed then). The coordinator consumes it once. A second request
// finds it armed and writes nothing more; a passed attempt is not retried.
func TestReplicaInstanceRetryArmsTheRecord(t *testing.T) {
	fx, _, _, _, _ := replicaDeployFixture(t)
	replaceRecord(t, fx, func(r *provision.Record) { r.ReplicaDeploy.Phase = "failed" })
	u := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/shop/instances/" + ixHost + "/retry"
	code, _, body := rawReq(t, http.MethodPost, u, fx.owner, `{}`)
	if code != http.StatusOK {
		t.Fatalf("retry of a replicated host no box reports held = %d %s", code, body)
	}
	rec, _ := ixRecord(t, fx, ixHost)
	d := rec.ReplicaDeploy
	if !replicas.RetryRequested(d) || !strings.HasPrefix(d.RetryRequest, "retry:") {
		t.Fatalf("the record's retry was not armed: %+v", d)
	}
	if code, _, body := rawReq(t, http.MethodPost, u, fx.owner, `{}`); code != http.StatusOK {
		t.Fatalf("second retry = %d %s", code, body)
	}
	if again, _ := ixRecord(t, fx, ixHost); again.RecordSeq != rec.RecordSeq {
		t.Fatal("a second request rewrote the armed record")
	}
	// A passed attempt is no replicated retry: the box report decides, as
	// for any host, and with none it is not held.
	replaceRecord(t, fx, func(r *provision.Record) {
		r.ReplicaDeploy.Phase = "done"
		r.ReplicaDeploy.RetryOf, r.ReplicaDeploy.RetryRequest = "", ""
	})
	if code, _, body := rawReq(t, http.MethodPost, u, fx.owner, `{}`); code != http.StatusConflict {
		t.Fatalf("retry of a done deploy = %d %s", code, body)
	}
}
