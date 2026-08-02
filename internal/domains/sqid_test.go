package domains_test

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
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
