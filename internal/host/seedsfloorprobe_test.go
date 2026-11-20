package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/seeds"
)

// armSeedsProbeFloor writes a local seeds floor and carlos.prev's verdict
// (legacy path).
func armSeedsProbeFloor(t *testing.T, dd, opt, rel string) {
	t.Helper()
	// Written directly, not through the floor lock (linux-only): the reader
	// is what the writers under test call.
	body, _ := json.Marshal(seeds.Floor{Min: seeds.RequiredProtocol, MinRelease: rel})
	if err := os.MkdirAll(filepath.Join(dd, filepath.Dir(seeds.FloorFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dd, seeds.FloorFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seedsPrevAllowedPath(opt), []byte(rel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSeedsFloorFieldsSameForEdgesFileAndHeartbeat: the edges file's writer
// and the heartbeat's report are one code path, armed and not, and with the
// root guard directory present.
func TestSeedsFloorFieldsSameForEdgesFileAndHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		arm   bool
		root  bool
		moves movesFloorContext
	}{
		{name: "unarmed"},
		{name: "armed", arm: true},
		{name: "root guard armed", root: true},
		{name: "root guard and moves state", root: true, moves: movesFloorContext{State: "accepted", Generation: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dd, opt := t.TempDir(), t.TempDir()
			if tc.arm {
				armSeedsProbeFloor(t, dd, opt, "v0.27.0")
			}
			if tc.root {
				if err := os.MkdirAll(rootSeedsFloorDir(opt), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			f := withSeedsFields(edgesFile{Box: "kass-1", MovesFloorState: tc.moves.State, MovesFloorGeneration: tc.moves.Generation}, dd, opt)
			got := seedsFloorFields(dd, opt, "kass-1", tc.moves)
			if got.Protocol != f.SeedsProtocol || got.MinRelease != f.SeedsFloorMinRelease || got.PrevAllowedFor != f.PrevSeedsAllowedFor ||
				got.FloorState != f.SeedsFloorState || got.FloorGeneration != f.SeedsFloorGeneration ||
				got.MovesFloorState != f.MovesFloorState || got.MovesFloorGeneration != f.MovesFloorGeneration {
				t.Fatalf("heartbeat %+v differs from edges file %+v", got, f)
			}
			if got.Protocol != seeds.ProtocolVersion {
				t.Fatalf("protocol = %d", got.Protocol)
			}
			if tc.arm && (got.MinRelease != "v0.27.0" || got.PrevAllowedFor != "v0.27.0") {
				t.Fatalf("armed floor not reported: %+v", got)
			}
		})
	}
}

// TestSeedsFloorFieldsBoxIdentity: the box identity reaches the writer that
// compares it (withRootSeedsFields checks the projection's box against
// f.Box), so the heartbeat can never be filled from an anonymous edgesFile.
// A root box with no projection that names it is quarantined whatever the
// name; the identity itself is pinned at the source.
func TestSeedsFloorFieldsBoxIdentity(t *testing.T) {
	dd, opt := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(rootSeedsFloorDir(opt), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, box := range []string{"kass-1", "other-box"} {
		got := seedsFloorFields(dd, opt, box, movesFloorContext{})
		if got.FloorState != "quarantined" || got.MinRelease != "" || got.PrevAllowedFor != "" {
			t.Fatalf("%s: a root box without its projection = %+v, want quarantined", box, got)
		}
	}
	src := funcSource(t, "seedsfloorprobe.go", "seedsFloorFields")
	if !strings.Contains(src, "Box: box") {
		t.Fatalf("seedsFloorFields does not pass its box identity on:\n%s", src)
	}
	if strings.Contains(src, "edgesFile{}") {
		t.Fatal("seedsFloorFields derives from an empty edgesFile")
	}
}

// TestSeedsFloorFieldsRootMovesGuardWithoutSeedsProjection: the root moves
// guard is present, the seeds projection is absent. The root path is chosen
// (through the moves context) and reads not-ready, never the legacy path,
// which would report the local floor as if root had accepted it.
func TestSeedsFloorFieldsRootMovesGuardWithoutSeedsProjection(t *testing.T) {
	dd, opt := t.TempDir(), t.TempDir()
	armSeedsProbeFloor(t, dd, opt, "v0.27.0")
	got := seedsFloorFields(dd, opt, "kass-1", movesFloorContext{State: "accepted", Generation: 2})
	if got.FloorState != "quarantined" || got.MinRelease != "" || got.PrevAllowedFor != "" {
		t.Fatalf("root moves guard without a seeds projection = %+v, want quarantined and no floor", got)
	}
	if got.MovesFloorState != "accepted" || got.MovesFloorGeneration != 2 {
		t.Fatalf("moves context not carried: %+v", got)
	}
	// With no moves context at all the legacy path is right: nothing on this
	// box has opted in to root floors.
	if legacy := seedsFloorFields(dd, opt, "kass-1", movesFloorContext{}); legacy.MinRelease != "v0.27.0" {
		t.Fatalf("legacy = %+v", legacy)
	}
}

// TestStatusLoopSetsSeedsFloor reads source, as the named-units order test
// does: the heartbeat's probe is set by claimReport, which statusLoop calls
// once per tick, so agent.go does not grow.
func TestStatusLoopSetsSeedsFloor(t *testing.T) {
	if n := strings.Count(funcSource(t, "agent.go", "statusLoop"), "claimReport(&p)"); n != 1 {
		t.Fatalf("statusLoop calls claimReport %d times, want once", n)
	}
	body := funcSource(t, "claimreport.go", "claimReport")
	if n := strings.Count(body, "fillSeedsFloorProbe(p)"); n != 1 {
		t.Fatalf("claimReport sets the seeds floor probe %d times, want once", n)
	}
	// Before the first early return, so a box with no host-claim floor still
	// reports its seeds floor.
	if strings.Index(body, "fillSeedsFloorProbe(p)") > strings.Index(body, "return\n") {
		t.Fatal("the seeds floor probe is set after an early return")
	}
}
