package demobuild

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoClaimWorkCapability(t *testing.T) {
	build := WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("a", 64), Slots: 1}
	for _, claim := range []string{"", "anonymous-demo-claim-v1", "unknown"} {
		r := build
		r.ClaimCapability = claim
		if !r.Valid() || r.EmptyBuild() {
			t.Fatal("claim capability changed build readiness")
		}
		r = WorkerReady{ClaimCapability: claim, ServingProbe: 3, ServingAck: 4}
		if r.Valid() || !r.EmptyBuild() {
			t.Fatal("control metadata treated as build readiness")
		}
	}
	m := StreamMessage{Claim: []byte("signed work"), Serving: &demo.ServingControl{Revision: 1}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got StreamMessage
	if err = DecodeMessage(raw, &got); err != nil || string(got.Claim) != "signed work" || got.Serving == nil || got.Serving.Revision != 1 {
		t.Fatalf("stream: %+v %v", got, err)
	}
}
