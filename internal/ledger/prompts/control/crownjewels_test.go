package control

import (
	"os"
	"strings"
	"testing"
)

// crownJewelsPath is the committed term list's location relative to this
// package: control -> prompts -> ledger -> internal -> repo root.
const crownJewelsPath = "../../../../docs/ledgers/prompts-crownjewels.txt"

// componentNames is exactly the set the plan names as banned bare terms:
// this repo IS the console, the edge, and the host agent, so a bare
// component-name term would flag every platform session rather than the
// narrow set that actually maps the platform's own defences.
var componentNames = []string{"console", "edge", "host agent", "bucket"}

func TestCrownJewelListHasNoComponentNameTerms(t *testing.T) {
	f, err := os.Open(crownJewelsPath)
	if err != nil {
		t.Fatalf("open %s: %v", crownJewelsPath, err)
	}
	defer f.Close()
	terms, err := ParseTerms(f)
	if err != nil {
		t.Fatalf("ParseTerms: %v", err)
	}
	if len(terms) == 0 {
		t.Fatal("crown-jewel list has no terms")
	}
	for _, term := range terms {
		low := strings.ToLower(strings.TrimSpace(term))
		for _, banned := range componentNames {
			if low == banned {
				t.Errorf("term %q is a bare component-name term (%q) — this repo IS that component, "+
					"so a bare term flags every platform session; name the secret's LOCATION instead", term, banned)
			}
		}
	}
}

func TestCrownJewelListParses(t *testing.T) {
	f, err := os.Open(crownJewelsPath)
	if err != nil {
		t.Fatalf("open %s: %v", crownJewelsPath, err)
	}
	defer f.Close()
	terms, err := ParseTerms(f)
	if err != nil {
		t.Fatalf("ParseTerms: %v", err)
	}
	// Spec's default threshold is 3 distinct terms; the list needs at least
	// that many or the sweep could never fire.
	if len(terms) < 3 {
		t.Fatalf("crown-jewel list has %d terms, want at least 3 (the default threshold)", len(terms))
	}
}
