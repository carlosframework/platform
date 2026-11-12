package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaAPIFixture(t *testing.T) (*interactiveFx, string, string) {
	t.Helper()
	fx := newIxFx(t, "replica-api")
	token, _, _ := ixFleetWorld(t, fx, fx.acct)
	rec, _ := ixRecord(t, fx, ixHost)
	if err := provision.SetRecordFleetBox(context.Background(), fx.rel, fx.acct, "shop", ixHost, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return fx, token, inc
}

func replicaPost(t *testing.T, fx *interactiveFx, path, name, token string, payload any) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, fx.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Carlos-Tunnel-Name", name)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, raw
}

func TestReplicaCoordinatorFleetIsolation(t *testing.T) {
	fx, token, inc := replicaAPIFixture(t)
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
	for _, door := range []string{"coordinator", "release", "deploy"} {
		for _, tc := range []struct{ name, path, identity, token, extra string }{
			{"other fleet", base, "away/a1", token, ""},
			{"other account", strings.Replace(base, fx.acct, "baj", 1), "home/b1", token, ""},
			{"other box", base, "home/b2", token, ""},
			{"unregistered", base, "home/missing", token, ""},
			{"revoked", base, "home/b1", "revoked", ""},
			{"malformed", strings.Replace(base, "/shop/", "/bad!/", 1), "home/b1", token, ""},
			{"payload account", base, "home/b1", token, "account"},
			{"payload host", base, "home/b1", token, "host"},
			{"payload box", base, "home/b1", token, "box"},
		} {
			t.Run(door+"/"+tc.name, func(t *testing.T) {
				p := map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"}
				if door == "release" {
					p = map[string]any{"incarnation": inc, "op": "begin"}
				}
				if door == "deploy" {
					p = map[string]any{"incarnation": inc, "op": "order"}
				}
				if tc.extra != "" {
					p[tc.extra] = "spoofed"
				}
				code, raw := replicaPost(t, fx, tc.path+"/"+door, tc.identity, tc.token, p)
				if code != 404 || string(raw) != "404 page not found\n" {
					t.Fatalf("%d %q", code, raw)
				}
			})
		}
	}
	// An active but unassigned box must be refused too.
	reg, _ := openRegistry(fx.regPath)
	if err := reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	unassignedToken, hash, err := mintFleetToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "b3", TokenHash: hash}); err != nil {
		t.Fatal(err)
	}
	code, raw := replicaPost(t, fx, base+"/coordinator", "home/b3", unassignedToken, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
	if code != 404 || string(raw) != "404 page not found\n" {
		t.Fatalf("unassigned: %d %q", code, raw)
	}
}

func TestReplicaReleaseFleetAPIConsole(t *testing.T) {
	fx, token, inc := replicaAPIFixture(t)
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
	code, raw := replicaPost(t, fx, base+"/coordinator", "home/b1", token, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
	if code != 200 {
		t.Fatalf("acquire %d %s", code, raw)
	}
	var reply replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.RemainingMS <= 0 || reply.RemainingMS > int64((15*time.Minute).Milliseconds()) {
		t.Fatal(reply)
	}
	var d replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, map[string]any{"incarnation": inc, "op": op, "id": "deploy-1", "term": reply.Lease.Term, "revision": d.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
		if code != 200 {
			t.Fatalf("%s %d %s", op, code, raw)
		}
		previous := d.Revision
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if d.Revision != previous+1 {
			t.Fatal(d)
		}
	}
	rec, _ := ixRecord(t, fx, ixHost)
	if rec.ReplicaDeploy == nil || rec.ReplicaDeploy.Phase != "released" {
		t.Fatal(rec.ReplicaDeploy)
	}
}

func TestReplicaReleaseLostSuccessReplyConsole(t *testing.T) {
	fx, token, inc := replicaAPIFixture(t)
	base := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost
	code, raw := replicaPost(t, fx, base+"/coordinator", "home/b1", token, map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"})
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	var reply replicas.CoordinatorReply
	_ = json.Unmarshal(raw, &reply)
	p := map[string]any{"incarnation": inc, "op": "begin", "id": "deploy-1", "term": reply.Lease.Term, "revision": 0, "target": replicas.Build{Version: "v1", Digest: "digest"}}
	code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, p)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	p["revision"] = 1
	p["op"] = "released"
	code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, p)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	before, _ := ixRecord(t, fx, ixHost)
	code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, p)
	if code != 200 {
		t.Fatalf("replay %d %s", code, raw)
	}
	after, _ := ixRecord(t, fx, ixHost)
	if before.RecordSeq != after.RecordSeq || before.ReplicaDeploy.Revision != after.ReplicaDeploy.Revision {
		t.Fatal("replay rewrote success")
	}
}

func TestReplicaCoordinatorRevocationAndOwnerIsolation(t *testing.T) {
	for _, kind := range []string{"revoked", "owner"} {
		t.Run(kind, func(t *testing.T) {
			fx := newIxFx(t, "replica-"+kind)
			owner := fx.acct
			if kind == "owner" {
				owner = "baj"
			}
			token, _, _ := ixFleetWorld(t, fx, owner)
			rec, _ := ixRecord(t, fx, ixHost)
			if err := provision.SetRecordFleetBox(context.Background(), fx.rel, fx.acct, "shop", ixHost, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
				t.Fatal(err)
			}
			reg, _ := openRegistry(fx.regPath)
			if kind == "revoked" {
				_, hash, err := mintFleetToken()
				if err != nil {
					t.Fatal(err)
				}
				if err := reg.SetFleetBoxToken("home", "b1", hash); err != nil {
					t.Fatal(err)
				}
			}
			for _, door := range []string{"coordinator", "release", "deploy"} {
				code, raw := replicaPost(t, fx, "/api/fleet/replicas/"+fx.acct+"/shop/"+ixHost+"/"+door, "home/b1", token, map[string]any{"op": "acquire"})
				if code != 404 || string(raw) != "404 page not found\n" {
					t.Fatalf("%s %d %q", door, code, raw)
				}
			}
		})
	}
}

func TestReplicaCoordinatorHeldAndRenew(t *testing.T) {
	fx, token, inc := replicaAPIFixture(t)
	path := "/api/fleet/replicas/" + fx.acct + "/shop/" + ixHost + "/coordinator"
	p := map[string]any{"incarnation": inc, "op": "acquire", "boot_id": "boot"}
	code, raw := replicaPost(t, fx, path, "home/b1", token, p)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	var first replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &first); err != nil {
		t.Fatal(err)
	}
	p["boot_id"] = "new-boot"
	code, raw = replicaPost(t, fx, path, "home/b1", token, p)
	if code != 409 {
		t.Fatalf("early boot takeover %d %s", code, raw)
	}
	var held struct {
		RetryAt time.Time `json:"retry_at"`
	}
	if err := json.Unmarshal(raw, &held); err != nil || !held.RetryAt.Equal(first.Lease.ExpiresAt) {
		t.Fatalf("held reply %s %v", raw, err)
	}
	p["boot_id"] = "boot"
	p["term"] = first.Lease.Term
	p["op"] = "renew"
	code, raw = replicaPost(t, fx, path, "home/b1", token, p)
	if code != 200 {
		t.Fatalf("renew %d %s", code, raw)
	}
	var next replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &next); err != nil || next.Lease.Term != first.Lease.Term || next.RemainingMS <= 0 {
		t.Fatalf("renew %s %v", raw, err)
	}
}

func TestReplicaRetiredOperation(t *testing.T) {
	for _, tc := range []struct {
		name, life, box string
		revision        uint64
		retiring        bool
		want            int
	}{
		{"accepted", "", "", 4, true, 200}, {"revoked-token", "", "", 4, true, 404}, {"wrong-box", "", "b2", 4, true, 404},
		{"wrong-revision", "", "", 3, true, 409}, {"not-retiring", "", "", 4, false, 404},
		{"stale-lifetime", "stale", "", 4, true, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token, inc := replicaAPIFixture(t)
			ctx := context.Background()
			key := provision.RecordKey(fx.acct, "shop", ixHost)
			raw, tag, _ := fx.rel.Get(ctx, key)
			rec, err := provision.DecodeRecord(raw)
			if err != nil {
				t.Fatal(err)
			}
			rec.RecordSeq = 4
			rec.ReplicaAssignment = &replicas.Assignment{Revision: 4, Desired: 1, Boxes: []string{"b2"}}
			if tc.retiring {
				rec.ReplicaAssignment.Retiring = []string{"b1"}
			}
			raw, _ = json.Marshal(rec)
			if _, err = fx.rel.Put(ctx, key, raw, tag); err != nil {
				t.Fatal(err)
			}
			if tc.life != "" {
				inc = tc.life
			}
			if tc.name == "revoked-token" {
				token = "revoked"
			}
			code, out := replicaPost(t, fx, "/api/fleet/replicas/"+fx.acct+"/shop/"+ixHost+"/coordinator", "home/b1", token, map[string]any{"incarnation": inc, "op": "retired", "revision": tc.revision, "box": tc.box})
			if code != tc.want {
				t.Fatalf("%d %s", code, out)
			}
			got, err := provision.GetRecord(ctx, fx.rel, fx.acct, "shop", ixHost)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 200 {
				if got.ReplicaAssignment.Revision != 5 || len(got.ReplicaAssignment.Retiring) != 0 {
					t.Fatalf("ACK: %+v", got)
				}
			} else if got.ReplicaAssignment.Revision != 4 {
				t.Fatal("refused ACK changed record")
			}
		})
	}
}

func TestReplicaRetiredACKsUseLatestRevision(t *testing.T) {
	fx, token, inc := replicaAPIFixture(t)
	ctx := context.Background()
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	token2, hash, err := mintFleetToken()
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.SetFleetBoxToken("home", "b2", hash); err != nil {
		t.Fatal(err)
	}
	if err = reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	key := provision.RecordKey(fx.acct, "shop", ixHost)
	raw, tag, _ := fx.rel.Get(ctx, key)
	rec, err := provision.DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	rec.RecordSeq = 4
	rec.ReplicaAssignment = &replicas.Assignment{Revision: 4, Desired: 1, Boxes: []string{"b3"}, Retiring: []string{"b1", "b2"}}
	raw, _ = json.Marshal(rec)
	if _, err = fx.rel.Put(ctx, key, raw, tag); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		box, token string
		rev        uint64
		want       int
	}{{"b1", token, 4, 200}, {"b2", token2, 4, 409}, {"b2", token2, 5, 200}} {
		code, out := replicaPost(t, fx, "/api/fleet/replicas/"+fx.acct+"/shop/"+ixHost+"/coordinator", "home/"+tc.box, tc.token, map[string]any{"incarnation": inc, "op": "retired", "revision": tc.rev})
		if code != tc.want {
			t.Fatalf("%s rev %d: %d %s", tc.box, tc.rev, code, out)
		}
	}
	got, err := provision.GetRecord(ctx, fx.rel, fx.acct, "shop", ixHost)
	if err != nil || got.ReplicaAssignment.Revision != 6 || len(got.ReplicaAssignment.Retiring) != 0 {
		t.Fatalf("ACKs: %+v %v", got, err)
	}
}
