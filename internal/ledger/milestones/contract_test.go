package milestones

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// allowedPayloadKeys IS the wire schema for Milestone as a chain entry
// payload — matching internal/ledger/roadmap/contract_test.go's allowlist
// pattern (Global Constraints §6.5: published payload shapes get a contract
// test that is the allowlist; a new field needs a deliberate update here).
var allowedPayloadKeys = []string{"id", "date", "repo", "title", "ref", "kind"}

func TestMilestonePayloadKeysAllowlisted(t *testing.T) {
	m := validMilestone()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for k := range got {
		found := false
		for _, w := range allowedPayloadKeys {
			if k == w {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("payload key %q not in the allowlist %v — a new field needs a deliberate allowlist update", k, allowedPayloadKeys)
		}
	}
	// The subset check above only catches an UNEXPECTED key; every
	// allowlisted key must also be PRESENT, or a field silently dropped from
	// the wire would pass the loop above clean.
	for _, w := range allowedPayloadKeys {
		if _, ok := got[w]; !ok {
			t.Fatalf("allowlisted key %q not present in the payload: %s", w, raw)
		}
	}
	if len(got) != len(allowedPayloadKeys) {
		t.Fatalf("payload has %d keys, want exactly %d (%v): %s", len(got), len(allowedPayloadKeys), allowedPayloadKeys, raw)
	}
}

// TestMilestonePayloadCarriesNoEmail proves the privacy boundary (Global
// Constraints §6.1) end to end: the pulls.json fixture carries a real
// author email field, and it must never survive the collector into a
// payload — not because Milestone happens not to declare an Email field
// (that's necessary but not sufficient), but because the collected,
// marshalled payload bytes literally do not contain the fixture's email
// address anywhere.
func TestMilestonePayloadCarriesNoEmail(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: DefaultMax}

	prs, err := g.MergedPRs(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) == 0 {
		t.Fatal("no merged PRs collected — fixture wiring is broken, this test proves nothing")
	}

	fixtureEmail := "octocat@example.com" // testdata/pulls.json's user.email
	for _, m := range prs {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), fixtureEmail) {
			t.Fatalf("payload %s contains the fixture's author email — privacy boundary violated", raw)
		}
		if strings.Contains(string(raw), "@") {
			t.Fatalf("PR payload %s contains an @ — no milestone payload should ever carry one", raw)
		}
	}

	// Also true of tags (which never had an email to begin with) and of the
	// overlay (curated, hand-written — no author data at all): the contract
	// is "no email, ever", not "PRs happen not to leak one today".
	seen := map[string]bool{
		"tag:" + testRepo + ":v0.4.0": true,
		"tag:" + testRepo + ":v0.3.0": true,
	}
	tags, err := g.Tags(context.Background(), testRepo, seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range tags {
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), "@") {
			t.Fatalf("tag payload %s contains an @ — unexpected for a tag milestone", raw)
		}
	}
}
