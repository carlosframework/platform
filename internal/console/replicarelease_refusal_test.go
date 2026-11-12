package console

import (
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// TestReplicaReleaseRefusalNamesRecordConsole is #511 F11 at the console:
// a release step the writer refuses answers 409 with the record's attempt
// as the handler read it, so the box adopts with no read of its own.
func TestReplicaReleaseRefusalNamesRecordConsole(t *testing.T) {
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
	target := replicas.Build{Version: "v1", Digest: "digest"}
	var d replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, map[string]any{"incarnation": inc, "op": op, "id": "deploy-1", "term": reply.Lease.Term, "revision": d.Revision, "target": target})
		if code != 200 {
			t.Fatalf("%s %d %s", op, code, raw)
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
	}
	// A box whose observation predates the release begins again.
	code, raw = replicaPost(t, fx, base+"/release", "home/b1", token, map[string]any{"incarnation": inc, "op": "begin", "id": "deploy-1", "term": reply.Lease.Term, "revision": 0, "target": target})
	var refused replicaReleaseRefusal
	if err := json.Unmarshal(raw, &refused); err != nil || code != 409 {
		t.Fatalf("refusal %d %s: %v", code, raw, err)
	}
	if !refused.Refused || refused.Error != replicaReleaseChanged || refused.Current == nil || refused.Current.ID != "deploy-1" || refused.Current.Phase != "released" || refused.Current.Revision != d.Revision {
		t.Fatalf("refusal body: %s", raw)
	}
}
