package host

import (
	"slices"
	"strings"
	"testing"
)

// skipParkedSecretFlow skips a test of a moves or claim flow that durability
// plan 3a Task 5 parked. Paul's ruling of 2026-10-31: the parked moves and
// claim publishers (BuildPrepared behind CARLOS_MOVES_PHASE1, a claim's
// Establish, release flush and files seed behind CARLOS_HOST_CLAIM) refuse
// to stage any path the classifier puts in a secret class, and none of them
// is converted to seal. Every such flow carries <host>.env (the moves
// archive places it; the claim launch mints into it), so it now stops at
// the refusal. The refusal itself is witnessed in
// parkedrefusals_linux_test.go. A path that learns to seal un-skips its
// tests.
func skipParkedSecretFlow(t *testing.T, reason string) {
	t.Helper()
	t.Skip("parked by durability plan 3a Task 5 (Paul's ruling, 2026-10-31: the parked moves and claim paths refuse to publish a secret raw): " + reason)
}

// skipParkedSecretSubtests is skipParkedSecretFlow narrowed to the named
// subtests of a test (paths below the top-level name, as t.Name() spells
// them): every other subtest runs, so its checks are kept. A test calls it
// at the start of each subtest it runs.
func skipParkedSecretSubtests(t *testing.T, reason string, names ...string) {
	t.Helper()
	if _, rel, ok := strings.Cut(t.Name(), "/"); ok && slices.Contains(names, rel) {
		skipParkedSecretFlow(t, reason)
	}
}
