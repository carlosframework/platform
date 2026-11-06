package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDemoClaimSeedRendering(t *testing.T) {
	var rec apiInstanceRecord
	if err := json.Unmarshal([]byte(`{"seed":{"id":"sd_aaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"demo-claim","claim_id":"operation","state":"committed"}}`), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Seed.ClaimID != "operation" || seedCell(rec) != "demo-claim committed" {
		t.Fatalf("%+v %s", rec.Seed, seedCell(rec))
	}
	body, err := json.Marshal(apiSeed{Kind: "replica", State: "placed"})
	if err != nil || strings.Contains(string(body), "claim_id") {
		t.Fatal(string(body), err)
	}
}
