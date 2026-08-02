package domains_test

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

func TestSqidGolden(t *testing.T) {
	// FROZEN 2026-08-02 (first green run of the id+23² base-23 scheme). If
	// this test fails you are re-homing every platform domain ever minted —
	// ops's sqid is baked into every <app>.bab.<apps-domain> URL in the
	// wild. Do not "fix" the expectations; fix your code.
	golden := map[int64]string{
		1:    "bab", // ops — the built-in account, on every deployment
		2:    "bac",
		23:   "bba",
		24:   "bbb",
		529:  "caa",
		1000: "cxn",
	}
	goldenSeen := map[string]int64{}
	for id, want := range golden {
		s := domains.Sqid(id)
		if s != want {
			t.Errorf("Sqid(%d) = %q, want frozen %q", id, s, want)
		}
		if len(s) < 3 {
			t.Errorf("Sqid(%d)=%q shorter than 3", id, s)
		}
		for _, c := range s {
			if !strings.ContainsRune("abcdefghjkmnpqrstuvwxyz", c) {
				t.Errorf("Sqid(%d)=%q uses %q outside the frozen alphabet", id, s, c)
			}
		}
		if prev, dup := goldenSeen[s]; dup {
			t.Errorf("collision: %d and %d both %q", prev, id, s)
		}
		goldenSeen[s] = id
	}
}

// The frozen alphabet omits i, l and o, so no id encodes to "legacy" — which is
// what lets release.LegacySource use that word as a sentinel for the
// account-less key space in `carlos accounts migrate -from legacy`. If the
// alphabet ever gains an "l", the sentinel silently becomes a real account's
// sqid and the verb starts reading one as the other. Fail here first.
//
// The emitted character set is derived from Sqid itself rather than read off
// the constant: this test lives outside the package, and asserting on what the
// encoder actually produces is the stronger check anyway.
func TestLegacySourceIsNotASqid(t *testing.T) {
	emitted := map[rune]bool{}
	for id := int64(1); id < 20000; id++ {
		for _, r := range domains.Sqid(id) {
			emitted[r] = true
		}
	}
	if len(emitted) != 23 {
		t.Fatalf("saw %d distinct characters over 20k ids, want the full 23 — widen the range", len(emitted))
	}
	for _, r := range release.LegacySource {
		if !emitted[r] {
			return // a character the encoder can never emit: no id can collide
		}
	}
	t.Fatalf("every character of %q is one the sqid encoder emits — the sentinel can collide with a real account sqid",
		release.LegacySource)
}
