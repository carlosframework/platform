package control

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFixtureTranscript writes a raw ".jsonl"-shaped file whose basename
// (extension stripped) is the session id, and returns its path. Sweep reads
// raw bytes, so the content here does not need to be valid JSON — a
// transcript line is exactly the shape Sweep must score, but the test only
// needs the substrings the terms look for.
func writeFixtureTranscript(t *testing.T, dir, id, content string) string {
	t.Helper()
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture transcript: %v", err)
	}
	return path
}

func TestSweepCountsDistinctTermsNotOccurrences(t *testing.T) {
	dir := t.TempDir()
	// "alpha" occurs five times, "beta" once — two DISTINCT terms, below a
	// threshold of 3 no matter how many times alpha repeats.
	content := `alpha alpha alpha alpha alpha beta`
	path := writeFixtureTranscript(t, dir, idA, content)

	flags, err := Sweep([]string{"alpha", "beta", "gamma"}, []string{path}, 3)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(flags) != 0 {
		t.Fatalf("got %d flags, want 0 (only 2 distinct terms present, threshold 3): %+v", len(flags), flags)
	}
}

func TestSweepFlagsAtThreshold(t *testing.T) {
	dir := t.TempDir()
	content := `alpha beta gamma`
	path := writeFixtureTranscript(t, dir, idA, content)

	flags, err := Sweep([]string{"alpha", "beta", "gamma", "delta"}, []string{path}, 3)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(flags) != 1 {
		t.Fatalf("got %d flags, want 1 (exactly at threshold): %+v", len(flags), flags)
	}
	if flags[0].SessionID != idA {
		t.Errorf("SessionID = %q, want %q", flags[0].SessionID, idA)
	}
	want := []string{"alpha", "beta", "gamma"}
	if len(flags[0].Terms) != len(want) {
		t.Fatalf("Terms = %v, want %v", flags[0].Terms, want)
	}
	for i, term := range want {
		if flags[0].Terms[i] != term {
			t.Errorf("Terms[%d] = %q, want %q (terms must be sorted)", i, flags[0].Terms[i], term)
		}
	}
}

func TestSweepDoesNotFlagBelowThreshold(t *testing.T) {
	dir := t.TempDir()
	content := `alpha beta`
	path := writeFixtureTranscript(t, dir, idA, content)

	flags, err := Sweep([]string{"alpha", "beta", "gamma"}, []string{path}, 3)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(flags) != 0 {
		t.Fatalf("got %d flags, want 0 (2 distinct terms, below threshold 3): %+v", len(flags), flags)
	}
}

func TestSweepReadsRawTranscriptsNotPublishedTurns(t *testing.T) {
	dir := t.TempDir()
	// A tool_use input block and other harness-only material a published
	// turn would never carry — Sweep must still see it, because it scans the
	// raw file, not anything transcript.ReadSession would have kept.
	content := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"alpha beta gamma"}}]}}`
	path := writeFixtureTranscript(t, dir, idA, content)

	flags, err := Sweep([]string{"alpha", "beta", "gamma"}, []string{path}, 3)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(flags) != 1 {
		t.Fatalf("got %d flags, want 1 (raw bytes, including tool_use input, must be scored): %+v", len(flags), flags)
	}
}

func TestUndisposedReturnsFlagsWithNoControlLine(t *testing.T) {
	flags := []Flag{
		{SessionID: idA, Terms: []string{"alpha", "beta", "gamma"}},
		{SessionID: idB, Terms: []string{"alpha", "beta", "gamma"}},
	}
	ctl := map[string]Control{
		idA: {Mode: ModeWithhold, Reason: Security},
	}
	got := Undisposed(flags, ctl)
	if len(got) != 1 || got[0].SessionID != idB {
		t.Fatalf("Undisposed = %+v, want only %s", got, idB)
	}
}

func TestUndisposedAcceptsReviewedAsADisposition(t *testing.T) {
	flags := []Flag{{SessionID: idA, Terms: []string{"alpha", "beta", "gamma"}}}
	ctl := map[string]Control{
		idA: {Mode: ModeReviewed, Note: "checked, nothing sensitive published"},
	}
	got := Undisposed(flags, ctl)
	if len(got) != 0 {
		t.Fatalf("Undisposed = %+v, want empty (reviewed is a valid disposition)", got)
	}
}

func TestUndisposedAcceptsOmitAsADisposition(t *testing.T) {
	flags := []Flag{{SessionID: idA, Terms: []string{"alpha", "beta", "gamma"}}}
	ctl := map[string]Control{idA: {Mode: ModeOmit}}
	got := Undisposed(flags, ctl)
	if len(got) != 0 {
		t.Fatalf("Undisposed = %+v, want empty (omit is a valid disposition)", got)
	}
}
