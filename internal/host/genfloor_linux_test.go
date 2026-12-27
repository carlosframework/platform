//go:build linux

package host

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestGenerationsAllowsPrevAtIsSticky: the verb as production wires it
// (host.env through the protected reader, the sticky record beside it)
// refuses a carlos.prev below the floor with the switch on and records
// the sticky record; with the switch then removed it still refuses; a box
// that never had it on runs nothing and allows.
func TestGenerationsAllowsPrevAtIsSticky(t *testing.T) {
	prev := filepath.Join(t.TempDir(), "carlos.prev")
	if err := os.WriteFile(prev, []byte("#!/bin/sh\necho carlos v0.38.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ran := 0
	old := func(context.Context, string, ...string) ([]byte, error) {
		ran++
		return []byte("carlos v0.38.0\n"), nil
	}
	etc := t.TempDir()
	armGenerations(t, etc, "on")
	if code := generationsAllowsPrevAt(context.Background(), []string{prev}, prev, etc, envOf(nil), old, t.Logf); code != 1 || ran != 1 {
		t.Fatalf("switch on: exit %d, ran %d", code, ran)
	}
	assertMarked(t, etc)
	writeHostEnvLines(t, etc) // the switch removed
	if code := generationsAllowsPrevAt(context.Background(), []string{prev}, prev, etc, envOf(nil), old, t.Logf); code != 1 || ran != 2 {
		t.Fatalf("switch removed: exit %d, ran %d", code, ran)
	}
	// On single, a build with only the first feature is refused too, and
	// still is once the switch is gone.
	single := t.TempDir()
	answer := func(line string) func(context.Context, string, ...string) ([]byte, error) {
		return func(context.Context, string, ...string) ([]byte, error) { return []byte(line), nil }
	}
	armGenerations(t, single, "single")
	for _, step := range []string{"switch on", "switch removed"} {
		for line, want := range map[string]int{generationsFeatureLine: 1, generationsSingleFeatureLine: 0} {
			if code := generationsAllowsPrevAt(context.Background(), []string{prev}, prev, single, envOf(nil), answer(line), t.Logf); code != want {
				t.Fatalf("single, %s: exit %d for %s, want %d", step, code, line, want)
			}
		}
		writeHostEnvLines(t, single)
	}
	never := t.TempDir()
	writeHostEnvLines(t, never, "CARLOS_HA_GENERATIONS=0")
	if code := generationsAllowsPrevAt(context.Background(), []string{prev}, prev, never, envOf(nil), old, t.Logf); code != 0 || ran != 2 {
		t.Fatalf("never on: exit %d, ran %d", code, ran)
	}
	if m, _ := generationsFloorMarked(generationsFloorMarkerPath(never)); m {
		t.Fatal("a sticky record was written on a box that never had the switch on")
	}
}
