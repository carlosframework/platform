package redact

import (
	"fmt"
	"strings"
	"testing"
)

// TestRedactsHighEntropy — the backstop, positive and negative. It is a
// deliberate over-redactor, so its negative cases are the interesting half.
func TestRedactsHighEntropy(t *testing.T) {
	wantRedacted(t, HighEntropy,
		[]string{
			"opaque Fixture0Fixture1Fixture2Fixture3Fixture4Fix handed back",
			// std-base64 charset: `/` is not in the token charset, so only
			// the second run reaches this one, and only at 44+.
			"blob Fixture0Fixture1Fixtur/Fixture2Fixture3Fixtur returned",
		},
		[]string{
			"short Fixture0Fixture1 token",
			"lowercase fixture0fixture0fixture0fixture0fixture0 run",
		})
}

// TestHighEntropySparesGitSHAsAndUUIDs is the whole reason the rule has a
// class test rather than a length test. §6.2 keeps ops narrative on purpose,
// and an ops narrative with its commit hashes redacted is not a narrative.
func TestHighEntropySparesGitSHAsAndUUIDs(t *testing.T) {
	r := testRedactor(t)
	for _, s := range []string{
		"fixed in b57e751f0a1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e on main",
		"session 550e8400-e29b-41d4-a716-446655440000 was pruned",
		"SESSION 550E8400-E29B-41D4-A716-446655440000 was pruned",
		"const FIXTURE_FIXTURE_FIXTURE_FIXTURE_FIXTURE_NAME",
	} {
		tally := Tally{}
		if got := r.String(s, tally); got != s || len(tally) != 0 {
			t.Errorf("%q → %q (tally %v), want it untouched", s, got, tally)
		}
	}
}

// TestHighEntropyCatchesMixedCase36 pins the floor. 36 is Eleven's, and it is
// exactly a UUID's length — which the class test spares anyway.
func TestHighEntropyCatchesMixedCase36(t *testing.T) {
	r := testRedactor(t)
	at36 := "Fixture0Fixture1Fixture2Fixture3Fixt"
	if len(at36) != 36 {
		t.Fatalf("fixture is %d chars, want 36", len(at36))
	}
	tally := Tally{}
	if got := r.String(at36, tally); got != Mark(HighEntropy) || tally[HighEntropy] != 1 {
		t.Errorf("36 chars: %q → %q (tally %v), want it redacted", at36, got, tally)
	}

	at35 := at36[:35]
	tally = Tally{}
	if got := r.String(at35, tally); got != at35 || len(tally) != 0 {
		t.Errorf("35 chars: %q → %q (tally %v), want it kept", at35, got, tally)
	}
}

// TestHighEntropyBase64FloorIsHigher: the strict-base64 charset is a subset
// of English's alphabet, so a long run of it in prose is likelier to be
// prose. 44, against the token charset's 36.
func TestHighEntropyBase64FloorIsHigher(t *testing.T) {
	r := testRedactor(t)
	// Split by `/`, which is in the base64 charset and not the token one, so
	// only the 44-floor rule can see this at all. Each half is 22 chars.
	at45 := "Fixture0Fixture1Fixtur/Fixture2Fixture3Fixtur"
	if len(at45) != 45 {
		t.Fatalf("fixture is %d chars, want 45", len(at45))
	}
	tally := Tally{}
	if got := r.String(at45, tally); tally[HighEntropy] != 1 {
		t.Errorf("45 chars: %q → %q (tally %v), want it redacted", at45, got, tally)
	}

	under := "Fixture0Fixture1/Fixture2Fixture3"
	tally = Tally{}
	if got := r.String(under, tally); got != under || len(tally) != 0 {
		t.Errorf("%d chars: %q → %q (tally %v), want it kept", len(under), under, got, tally)
	}
}

// TestHighEntropyOverRedactsLongCamelCaseIdentifiers pins the KNOWN COST, so
// that it is a decision rather than a surprise. Measured 2026-08-04 by running
// this chain over the four biggest public prose files in this repo (157 KB):
// exactly one identifier tripped it — a 40-character Go test name — for a rate
// of about one per 100 KB of prose. That is the price of the fail-closed
// backstop, and §6.2's tiebreak pays it: over-withholding is recoverable,
// publication is not. Anyone tempted to "fix" this by dropping the rule or
// raising its floor has to delete this test to do it.
func TestHighEntropyOverRedactsLongCamelCaseIdentifiers(t *testing.T) {
	r := testRedactor(t)
	known := "TestHaikuRetriesOn429HonouringRetryAfter" // 40 chars, upper+lower+digit
	tally := Tally{}
	if got := r.String(known, tally); tally[HighEntropy] != 1 {
		t.Errorf("%q → %q (tally %v): the documented over-redaction stopped happening — "+
			"if that was deliberate, update this test and the comment above it", known, got, tally)
	}
	// The near miss that makes it tolerable: the same identifier without a
	// digit — which is most identifiers — survives.
	if got := r.String("TestHaikuRetriesOnRateLimitHonouringRetryAfter", Tally{}); strings.Contains(got, markOpen) {
		t.Error("a digit-free identifier was redacted; the class test is what keeps this rule usable")
	}
}

// TestBinaryPayloadOverRedactsAPastedGitLog pins the SECOND known cost, and
// it is the one a contributor will actually hit: `git log --format=%H` pasted
// into a prompt is nothing but hex and newlines, which is a legal base64 run.
// Twenty-six commits clear the 1024-byte floor on their own, and because the
// run does not end until a non-base64 byte appears, the word ABUTTING the
// last SHA is swallowed with them.
//
// Both halves are deliberate. §6.2 puts binary-payload third precisely so one
// marker replaces a blob instead of the entropy backstop shredding it into a
// thousand token-shaped pieces, and a pasted log is indistinguishable from a
// blob by any rule that does not parse git. The commit hashes in the
// SURROUNDING prose — the ones that make an ops narrative legible — are
// untouched, because they are separated by spaces and never reach the floor.
func TestBinaryPayloadOverRedactsAPastedGitLog(t *testing.T) {
	r := testRedactor(t)

	shas := make([]string, 26)
	for i := range shas {
		shas[i] = fmt.Sprintf("%04x", i) + strings.Repeat("abcdef0123456789", 3)[:36]
	}
	pasted := strings.Join(shas, "\n")
	if len(pasted) < 1024 {
		t.Fatalf("fixture is %d bytes, want at least 1024", len(pasted))
	}

	in := "here is the log\n" + pasted + "\nsummary follows"
	tally := Tally{}
	got := r.String(in, tally)

	if tally[BinaryPayload] != 1 {
		t.Errorf("tally = %v, want exactly one binary-payload marker for the whole paste", tally)
	}
	if strings.Contains(got, shas[0]) || strings.Contains(got, shas[25]) {
		t.Errorf("a SHA survived the paste: %q", got)
	}
	// The abutting words go with it — on BOTH sides. A newline is in the
	// base64 charset, so the run reaches backwards through `log\n` and
	// forwards through `\nsummary`, stopping only at the spaces. Measured,
	// not assumed: this is what a pasted log actually costs.
	for _, eaten := range []string{"log", "summary"} {
		if strings.Contains(got, eaten) {
			t.Errorf("the word abutting the run survived (%q) — the over-redaction this test pins has changed shape: %q", eaten, got)
		}
	}
	if !strings.Contains(got, "here is the ") {
		t.Errorf("prose a space away from the run was eaten: %q", got)
	}
	if !strings.Contains(got, " follows") {
		t.Errorf("prose a space after the run was eaten: %q", got)
	}

	// And the case that must NOT be over-redacted: SHAs in ordinary prose.
	prose := "fixed in " + shas[0] + " then reverted in " + shas[1]
	if out := r.String(prose, Tally{}); out != prose {
		t.Errorf("commit hashes in prose were redacted:\n got  %q\n want %q", out, prose)
	}
}

// TestHighEntropyRunsLastSoLabelledSecretsKeepTheirName: an api-key is named
// api-key, not high-entropy, even though the backstop would have caught it.
// That is the whole reason for the chain's order.
func TestHighEntropyRunsLastSoLabelledSecretsKeepTheirName(t *testing.T) {
	r := testRedactor(t)
	tally := Tally{}
	r.String("key sk-ant-fixture-AAAA1111bbbb2222FIXTUREfixture0123 here", tally)
	if tally[APIKey] != 1 || tally[HighEntropy] != 0 {
		t.Errorf("tally = %v, want one api-key and no high-entropy", tally)
	}
}

// TestHighEntropyMergesOverlappingRuns: the two charsets overlap, so the same
// blob can be claimed by both rules at different extents. The union wins —
// redacting more is always the safe direction, and a half-redacted token is
// the one outcome that would be worse than either.
func TestHighEntropyMergesOverlappingRuns(t *testing.T) {
	r := testRedactor(t)
	// `/` ends a token-charset run; `_` ends a base64-charset one. Overlapping
	// claims, neither containing the other.
	in := strings.Repeat("Fixture0", 3) + "/" + strings.Repeat("Fixture1", 5) + "_" + strings.Repeat("Fixture2", 2)
	tally := Tally{}
	got := r.String(in, tally)
	if strings.ContainsAny(got, "Fx") {
		t.Errorf("%q → %q: part of the run survived", in, got)
	}
	if tally[HighEntropy] != 1 {
		t.Errorf("tally = %v, want a single merged high-entropy span", tally)
	}
}
