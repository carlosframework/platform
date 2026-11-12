package console

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func claimReplicaDoor(operation string) *claimDoor {
	const host = "shop.example.com"
	return &claimDoor{
		apps: claimRefs("bab/titogo"),
		setup: func(t *testing.T, cx *claimCase) {
			cx.fleet(t)
			token, hash, err := mintFleetToken()
			if err != nil {
				t.Fatal(err)
			}
			reg, err := openRegistry(cx.srv.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: "pi-1", TokenHash: hash}); err != nil {
				t.Fatal(err)
			}
			rec := provision.Record{Schema: 1, Account: "bab", App: "titogo", Host: host, Slug: "shop", Region: "fleet/pi", FleetBox: "pi-1", Channel: "stable", CreatedAt: time.Now().UTC()}
			if err := provision.CreateRecord(context.Background(), cx.rel, rec); err != nil {
				t.Fatal(err)
			}
			if operation == "deploy" {
				// The swap transitions need a copy assignment (Plan 4), which
				// no create writes: put it as the placement pass would.
				key := provision.RecordKey(rec.Account, rec.App, host)
				raw, etag, err := cx.rel.Get(context.Background(), key)
				if err != nil {
					t.Fatal(err)
				}
				var stored provision.Record
				if err := json.Unmarshal(raw, &stored); err != nil {
					t.Fatal(err)
				}
				stored.ReplicaAssignment = &replicas.Assignment{Revision: stored.RecordSeq, Desired: 1, Boxes: []string{"pi-1"}}
				if raw, err = json.Marshal(stored); err != nil {
					t.Fatal(err)
				}
				if _, err := cx.rel.Put(context.Background(), key, raw, etag); err != nil {
					t.Fatal(err)
				}
			}
			inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err != nil {
				t.Fatal(err)
			}
			claim := hostclaim.Claim{V: 2, Host: host, Gen: 1, Holder: &hostclaim.Holder{
				Family: "instance", Key: provision.RecordKey(rec.Account, rec.App, host),
				Account: rec.Account, App: rec.App, CreatedAt: rec.CreatedAt,
				Incarnation: inc, Location: "instances/" + host,
			}, Op: hostclaim.Op{Kind: hostclaim.KindServing}}
			body, err := json.Marshal(claim)
			if err != nil {
				t.Fatal(err)
			}
			key, err := hostclaim.Key(host)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cx.rel.Put(context.Background(), key, body, ""); err != nil {
				t.Fatal(err)
			}
			cx.vars["replica-token"], cx.vars["replica-incarnation"] = token, inc
			if operation == "release" || operation == "deploy" {
				code, _, body := claimReplicaRequest(t, cx, "coordinator")
				if code != http.StatusOK {
					t.Fatalf("stage coordinator: %d %s", code, body)
				}
				var reply replicas.CoordinatorReply
				if err := json.Unmarshal([]byte(body), &reply); err != nil {
					t.Fatal(err)
				}
				cx.vars["replica-term"] = reply.Lease.Term
			}
			if operation == "deploy" {
				// The swap follows a passed release: stage deploy-1 to
				// released, so the door's first transition, order, applies.
				var d replicas.Deploy
				for _, op := range []string{"begin", "releasing", "released"} {
					code, _, body := claimReplicaPost(t, cx, "release", map[string]any{"incarnation": cx.vars["replica-incarnation"], "op": op, "id": "deploy-1", "term": cx.vars["replica-term"], "revision": d.Revision, "target": replicas.Build{Version: "v1", Digest: "digest"}})
					if code != http.StatusOK {
						t.Fatalf("stage release %s: %d %s", op, code, body)
					}
					if err := json.Unmarshal([]byte(body), &d); err != nil {
						t.Fatal(err)
					}
				}
				cx.vars["replica-revision"] = strconv.FormatUint(d.Revision, 10)
			}
		},
		do: func(t *testing.T, cx *claimCase) int {
			code, _, _ := claimReplicaRequest(t, cx, operation)
			return code
		},
		check: func(t *testing.T, cx *claimCase, open bool) string {
			rec, err := provision.GetRecord(context.Background(), cx.rel, "bab", "titogo", host)
			if err != nil {
				t.Fatal(err)
			}
			if operation == "coordinator" {
				if (rec.Coordinator != nil) != open {
					return "coordinator mutation did not match the app's admission"
				}
				if open && (rec.Coordinator.Box != "pi-1" || rec.Coordinator.BootID != "fixture-boot") {
					return "coordinator did not retain the authenticated box and boot"
				}
			} else if operation == "deploy" {
				if rec.ReplicaDeploy == nil || rec.ReplicaDeploy.Phase != "released" {
					return "the staged release did not survive"
				}
				if (len(rec.ReplicaDeploy.Swap.Order) != 0) != open {
					return "deploy order mutation did not match the app's admission"
				}
				if open && (!slices.Equal(rec.ReplicaDeploy.Swap.Order, []string{"pi-1"}) || !rec.ReplicaDeploy.Swap.Bootstrap) {
					return "deploy order did not retain the console's roster order"
				}
			} else {
				if (rec.ReplicaDeploy != nil) != open {
					return "release mutation did not match the app's admission"
				}
				if open && (rec.ReplicaDeploy.ID != "deploy-1" || rec.ReplicaDeploy.Phase != "pending" || rec.ReplicaDeploy.Term != cx.vars["replica-term"]) {
					return "release did not retain the deploy and coordinator term"
				}
			}
			return ""
		},
	}
}

func claimReplicaRequest(t *testing.T, cx *claimCase, operation string) (int, http.Header, string) {
	payload := map[string]any{"incarnation": cx.vars["replica-incarnation"], "op": "acquire", "boot_id": "fixture-boot"}
	switch operation {
	case "release":
		payload = map[string]any{"incarnation": cx.vars["replica-incarnation"], "op": "begin", "id": "deploy-1", "term": cx.vars["replica-term"], "target": replicas.Build{Version: "v1", Digest: "digest"}}
	case "deploy":
		revision, err := strconv.ParseUint(cx.vars["replica-revision"], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		payload = map[string]any{"incarnation": cx.vars["replica-incarnation"], "op": "order", "id": "deploy-1", "term": cx.vars["replica-term"], "revision": revision, "target": replicas.Build{Version: "v1", Digest: "digest"}}
	}
	return claimReplicaPost(t, cx, operation, payload)
}

// claimReplicaPost is one box-signed call to the replica door operation.
func claimReplicaPost(t *testing.T, cx *claimCase, operation string, payload map[string]any) (int, http.Header, string) {
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return rawReqHeader(t, http.MethodPost, cx.ts.URL+"/api/fleet/replicas/bab/titogo/shop.example.com/"+operation, cx.vars["replica-token"], string(body), map[string]string{"Carlos-Tunnel-Name": "pi/pi-1"})
}

func TestReplicaCoordinatorClaimMutations(t *testing.T) {
	for _, operation := range []string{"coordinator", "release", "deploy"} {
		t.Run(operation, func(t *testing.T) {
			problems, _ := runClaimDoor(t, claimReplicaDoor(operation))
			for _, problem := range problems {
				t.Error(problem)
			}
		})
	}
}
