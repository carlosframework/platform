package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Hunt H2-M1 and the H2 flat-tier review round 2. The floor files under
// /data can be rewritten or removed by anything running as the service
// account, a flat tenant among them. Root keeps its own copy of the floor,
// raised ONLY from the floor root itself reads from the published source
// (the apply's arm), never from a /data observation, and enforces the
// higher of the two.

// runningRelease makes root's running release rel for the test (the test
// binary's own build, "dev", cannot be placed, so root would retain no copy).
func runningRelease(t *testing.T, rel string) {
	t.Helper()
	prev := rootCopyBuild
	t.Cleanup(func() { rootCopyBuild = prev })
	rootCopyBuild = func() string { return rel }
}

func readOptLine(t *testing.T, opt, name string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(opt, name))
	return string(b)
}

// A forged floor in /data is enforced while it is there (refusing more is
// the safe direction) but never persists into root's copy, so removing it
// repairs the box with no root intervention.
func TestRootFloorCopyIsRaisedOnlyFromThePublishedFloor(t *testing.T) {
	runningRelease(t, "v0.40.0")
	ctx := context.Background()
	opt, dd := t.TempDir(), t.TempDir()
	os.WriteFile(systemPrevPath(opt), []byte("#!/bin/sh\n"), 0o755)
	s := release.NewDirStore(t.TempDir())
	putFloor(t, s, "v0.30.0")
	if _, err := armMovesFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if got := readOptLine(t, opt, moves.RootFloorMinReleaseFile); got != "v0.30.0\n" {
		t.Fatalf("armed at v0.30.0: root copy %q", got)
	}

	// A same-uid process forges v999.0.0 in /data.
	if err := writeLocalFloor(dd, moves.Floor{Min: 1, MinRelease: "v999.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := writePrevVersion(opt, "v0.30.0"); err != nil {
		t.Fatal(err)
	}
	judgePrevWith(opt, dd, noHolds, nil)
	armMovesFloorFromStore(ctx, s, opt, dd) // refused as a regression; logged by the caller
	if got := readOptLine(t, opt, moves.RootFloorMinReleaseFile); got != "v0.30.0\n" {
		t.Fatalf("a forged /data floor reached root's copy: %q", got)
	}
	if f, err := readEffectiveMovesFloor(nil, opt, dd); err != nil || f == nil || f.MinRelease != "v999.0.0" {
		t.Fatalf("while the forged floor is there the higher one is enforced: %+v, %v", f, err)
	}

	// The repair: remove the forged files; the next arm rewrites /data from
	// the published floor and root's copy was never touched.
	if err := os.RemoveAll(filepath.Join(dd, ".moves")); err != nil {
		t.Fatal(err)
	}
	if f, err := readEffectiveMovesFloor(nil, opt, dd); err != nil || f == nil || f.MinRelease != "v0.30.0" {
		t.Fatalf("forged files removed: effective %+v, %v; want root's copy v0.30.0", f, err)
	}
	if _, err := armMovesFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if f, err := readLocalFloor(dd); err != nil || f == nil || f.MinRelease != "v0.30.0" {
		t.Fatalf("after the repair /data reads %+v, %v", f, err)
	}
	if err := judgePrevWith(opt, dd, noHolds, nil); err != nil {
		t.Fatal(err)
	}
	if v := readOptLine(t, opt, moves.PrevAllowedFile); v != "v0.30.0\n" {
		t.Fatalf("after the repair the verdict is %q, want v0.30.0", v)
	}
}

// Both /data mirrors deleted after the arm and before any judge: root's
// copy, persisted at the arm, keeps the floor.
func TestDeletedMirrorsBeforeTheJudgeKeepTheArmedFloor(t *testing.T) {
	runningRelease(t, "v0.40.0")
	ctx := context.Background()
	opt, dd := t.TempDir(), t.TempDir()
	os.WriteFile(systemPrevPath(opt), []byte("#!/bin/sh\n"), 0o755)
	s := release.NewDirStore(t.TempDir())
	putFloor(t, s, "v0.30.0")
	if _, err := armMovesFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dd, ".moves")); err != nil {
		t.Fatal(err)
	}
	if f, err := readEffectiveMovesFloor(nil, opt, dd); err != nil || f == nil || f.MinRelease != "v0.30.0" {
		t.Fatalf("mirrors deleted before the judge: effective %+v, %v; want v0.30.0", f, err)
	}
	if err := writePrevVersion(opt, "v0.29.0"); err != nil {
		t.Fatal(err)
	}
	if err := judgePrevWith(opt, dd, noHolds, nil); err != nil {
		t.Fatal(err)
	}
	if v := readOptLine(t, opt, moves.PrevAllowedFile); v != "" {
		t.Fatalf("a carlos.prev below the armed floor got the verdict %q", v)
	}
}

// Every root floor check reads the floor through readEffectiveMovesFloor:
// the higher of the data dir's floor and root's own copy.
func TestRootReadsTheFloorAtLeastItsOwnCopy(t *testing.T) {
	opt, dd := t.TempDir(), t.TempDir()
	if err := writeFileDurable(filepath.Join(opt, moves.RootFloorMinReleaseFile), []byte("v0.30.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ local, want string }{
		{"", "v0.30.0"},
		{"v0.29.0", "v0.30.0"},
		{"v0.31.0", "v0.31.0"},
	} {
		if tc.local != "" {
			armLocalFloor(t, dd, tc.local)
		}
		f, err := readEffectiveMovesFloor(nil, opt, dd)
		if err != nil || f == nil || f.MinRelease != tc.want {
			t.Fatalf("data dir floor %q, root copy v0.30.0: effective %+v, %v; want %s", tc.local, f, err, tc.want)
		}
	}
	if f, err := readEffectiveMovesFloor(nil, t.TempDir(), t.TempDir()); err != nil || f != nil {
		t.Fatalf("nothing armed: %+v, %v", f, err)
	}
}

// Census mode: once a box's census is required, its floor comes from the
// root protocol state. Root's copy is still in the bound, and it is one of
// the legacy floors the census imports, so turning census on never drops
// a floor root already held.
func TestCensusModeKeepsRootsCopyOfTheFloor(t *testing.T) {
	opt, dd := t.TempDir(), t.TempDir()
	if err := writeFileDurable(filepath.Join(opt, moves.RootFloorMinReleaseFile), []byte("v0.30.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The census branch of the one bound merges root's copy into the root
	// protocol bound (the root protocol state itself needs root to open;
	// the root-runner tests cover it).
	for _, bound := range []*moves.Floor{nil, {Min: 2, MinRelease: "v0.29.0"}} {
		if f, err := movesFloorBound(opt, dd, func() (*moves.Floor, error) { return bound, nil }); err != nil || f == nil || f.MinRelease != "v0.30.0" {
			t.Fatalf("census bound %+v, root copy v0.30.0: effective %+v, %v", bound, f, err)
		}
	}
	if f, err := movesFloorBound(opt, dd, func() (*moves.Floor, error) { return &moves.Floor{Min: 2, MinRelease: "v0.31.0"}, nil }); err != nil || f.MinRelease != "v0.31.0" || f.Min != 2 {
		t.Fatalf("census bound above root's copy: %+v, %v", f, err)
	}
	legacy, err := rootFloorLegacy(opt, dd)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, fl := range legacy {
		found = found || (fl != nil && fl.MinRelease == "v0.30.0")
	}
	if !found {
		t.Fatalf("the census's legacy floors %+v do not include root's copy", legacy)
	}
}

// floorMaximum on a tie keeps the canonical spelling (v-prefixed), so a
// tenant-planted "1.2.0" never displaces a published "v1.2.0" (Fable R1 P3).
func TestFloorMaximumPrefersTheCanonicalSpellingOnATie(t *testing.T) {
	for _, pair := range [][2]string{{"1.2.0", "v1.2.0"}, {"v1.2.0", "1.2.0"}} {
		got := floorMaximum(&moves.Floor{Min: 1, MinRelease: pair[0]}, &moves.Floor{Min: 1, MinRelease: pair[1]})
		if got.MinRelease != "v1.2.0" {
			t.Fatalf("floorMaximum(%q, %q) = %q, want v1.2.0", pair[0], pair[1], got.MinRelease)
		}
	}
}

// The seeds floor gets the same treatment: root's copy from the published
// seeds floor at the arm, enforced with /data's, and never raised from it.
func TestSeedsFloorRootCopy(t *testing.T) {
	runningRelease(t, "v0.40.0")
	ctx := context.Background()
	opt, dd := t.TempDir(), t.TempDir()
	os.WriteFile(systemPrevPath(opt), []byte("#!/bin/sh\n"), 0o755)
	s := release.NewDirStore(t.TempDir())
	body, _ := json.Marshal(seeds.Floor{Min: seeds.ProtocolVersion, MinRelease: "v0.30.0"})
	if _, err := s.Put(ctx, seeds.FloorKey, body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := armSeedsFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if got := readOptLine(t, opt, seeds.RootFloorMinReleaseFile); got != "v0.30.0\n" {
		t.Fatalf("seeds root copy %q, want v0.30.0", got)
	}
	if err := os.RemoveAll(filepath.Join(dd, ".moves")); err != nil {
		t.Fatal(err)
	}
	if f, err := readEffectiveSeedsFloor(nil, opt, dd); err != nil || f == nil || f.MinRelease != "v0.30.0" {
		t.Fatalf("seeds mirrors deleted: effective %+v, %v", f, err)
	}
	if err := writePrevVersion(opt, "v0.29.0"); err != nil {
		t.Fatal(err)
	}
	if err := judgeSeedsPrev(opt, dd); err != nil {
		t.Fatal(err)
	}
	if v := readOptLine(t, opt, seeds.PrevAllowedFile); v != "" {
		t.Fatalf("a carlos.prev below the seeds floor got the seeds verdict %q", v)
	}
}

// The edges file says the floor root enforces, and that root's copy is in
// force, so the box never shows one floor while enforcing another.
func TestEdgesFileReportsTheEffectiveFloor(t *testing.T) {
	opt, dd := t.TempDir(), t.TempDir()
	if err := writeFileDurable(filepath.Join(opt, moves.RootFloorMinReleaseFile), []byte("v0.30.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileDurable(filepath.Join(opt, seeds.RootFloorMinReleaseFile), []byte("v0.31.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := withSeedsFields(withMovesFields(edgesFile{}, dd, opt), dd, opt)
	if f.MovesFloorMinRelease != "v0.30.0" || f.MovesFloorRootCopy != "v0.30.0" {
		t.Fatalf("moves: reported %q, root copy %q; want both v0.30.0", f.MovesFloorMinRelease, f.MovesFloorRootCopy)
	}
	if f.SeedsFloorMinRelease != "v0.31.0" || f.SeedsFloorRootCopy != "v0.31.0" {
		t.Fatalf("seeds: reported %q, root copy %q; want both v0.31.0", f.SeedsFloorMinRelease, f.SeedsFloorRootCopy)
	}
}

// The seeds clause of both system units fails closed as the moves clause
// does: seeds-floor.json there with its line emptied, or root's seeds copy
// there with no verdict naming it, runs the current binary.
func TestSystemUnitsSeedsFloorFailsClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the floor gate refuses off Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"carlos-system-recover.service", "carlos-system-update.service"} {
		b, err := unitsFS.ReadFile("units/" + unit)
		if err != nil {
			t.Fatal(err)
		}
		var line string
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "ExecStart=") {
				line = l
			}
		}
		body := strings.TrimSuffix(strings.TrimPrefix(line, "ExecStart=/bin/sh -c '"), "'")
		for _, tc := range []struct {
			name                    string
			json                    bool
			line, rootCopy, verdict string
			want                    string
		}{
			{"seeds-floor.json there, line emptied", true, "", "", "v0.30.0\n", "carlos"},
			{"seeds root copy, no verdict", false, "", "v0.30.0\n", "", "carlos"},
			{"seeds root copy named by the verdict", false, "", "v0.30.0\n", "v0.30.0\n", "carlos.prev"},
			{"no seeds floor at all", false, "", "", "", "carlos.prev"},
		} {
			t.Run(unit+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				opt, data, ran := filepath.Join(root, "opt"), filepath.Join(root, "data"), filepath.Join(root, "ran")
				os.MkdirAll(filepath.Join(opt, "system", "router"), 0o755)
				os.MkdirAll(filepath.Join(data, ".moves"), 0o755)
				for _, name := range []string{"carlos", "carlos.prev"} {
					sh := "#!/bin/sh\n" +
						"if [ \"$1\" = system ] && [ \"$2\" = floor-allows-prev ]; then\n" +
						"  shift 2\n" +
						"  exec " + self + " -test.run='^TestFloorGateHelperProcess$' -- \"$@\"\n" +
						"fi\n" +
						"if [ \"$1\" = system ] && [ \"$2\" != apply ]; then exit 0; fi\n" +
						"echo " + name + " > " + ran + "\n"
					os.WriteFile(filepath.Join(opt, name), []byte(sh), 0o755)
				}
				os.WriteFile(filepath.Join(opt, "system", "router", "journal.json"), []byte("{}"), 0o600)
				if tc.json {
					os.WriteFile(filepath.Join(data, seeds.FloorFile), []byte(`{"min":1,"min_release":"v0.30.0"}`+"\n"), 0o644)
					os.WriteFile(filepath.Join(data, seeds.FloorMinReleaseFile), []byte(tc.line), 0o644)
				}
				if tc.rootCopy != "" {
					os.WriteFile(filepath.Join(opt, seeds.RootFloorMinReleaseFile), []byte(tc.rootCopy), 0o644)
				}
				if tc.verdict != "" {
					os.WriteFile(filepath.Join(opt, seeds.PrevAllowedFile), []byte(tc.verdict), 0o644)
				}
				script := strings.ReplaceAll(body, "/data/", data+"/")
				script = strings.ReplaceAll(script, "/opt/carlos/", opt+"/")
				cmd := exec.Command("/bin/sh", "-c", script)
				cmd.Env = append(os.Environ(), floorGateHelperEnv+"=1")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				got, _ := os.ReadFile(ran)
				if g := strings.TrimSpace(string(got)); g != tc.want {
					t.Fatalf("ran %q, want %s", g, tc.want)
				}
			})
		}
	}
}

// Paul, 2026-11-30: the box role can write the published object, so root
// never retains a floor above the release it is running. A forged v999 is
// not kept (it is still enforced from /data while there); putting the
// object back leaves nothing behind in root's copy; a legitimate floor at
// or below the running release is retained as before.
func TestRootCopyIsCappedAtTheRunningRelease(t *testing.T) {
	ctx := context.Background()
	runningRelease(t, "v0.40.0")
	for _, kind := range []string{"moves", "seeds"} {
		t.Run(kind, func(t *testing.T) {
			opt, dd := t.TempDir(), t.TempDir()
			s := release.NewDirStore(t.TempDir())
			publish := func(rel string) {
				t.Helper()
				// The dir store's put is create-only; replace the object.
				s.Delete(ctx, moves.FloorKey)
				s.Delete(ctx, seeds.FloorKey)
				if kind == "moves" {
					putFloor(t, s, rel)
					return
				}
				body, _ := json.Marshal(seeds.Floor{Min: seeds.ProtocolVersion, MinRelease: rel})
				if _, err := s.Put(ctx, seeds.FloorKey, body, ""); err != nil {
					t.Fatal(err)
				}
			}
			arm := func() {
				t.Helper()
				if kind == "moves" {
					armMovesFloorFromStore(ctx, s, opt, dd)
				} else {
					armSeedsFloorFromStore(ctx, s, opt, dd)
				}
			}
			name := moves.RootFloorMinReleaseFile
			if kind == "seeds" {
				name = seeds.RootFloorMinReleaseFile
			}
			publish("v0.30.0")
			arm()
			if got := readOptLine(t, opt, name); got != "v0.30.0\n" {
				t.Fatalf("a floor below the running release: root copy %q, want v0.30.0", got)
			}
			publish("v999.0.0")
			arm()
			if got := readOptLine(t, opt, name); got != "v0.30.0\n" {
				t.Fatalf("a published v999.0.0 reached root's copy: %q", got)
			}
			// Live enforcement is unchanged: /data carries what was published.
			var line string
			if kind == "moves" {
				line, _ = readBeneathLine(dd, moves.FloorMinReleaseFile)
			} else {
				line, _ = readBeneathLine(dd, seeds.FloorMinReleaseFile)
			}
			if line != "v999.0.0" {
				t.Fatalf("/data's mirror = %q, want the published v999.0.0 still enforced", line)
			}
			// The object restored: root's copy holds no residue of v999.
			publish("v0.30.0")
			arm()
			if got := readOptLine(t, opt, name); got != "v0.30.0\n" {
				t.Fatalf("after the object was restored: root copy %q, want v0.30.0", got)
			}
			// At the running release exactly: retained.
			publish("v0.40.0")
			arm()
			if got := readOptLine(t, opt, name); got != "v0.40.0\n" {
				t.Fatalf("a floor at the running release: root copy %q, want v0.40.0", got)
			}
		})
	}
}
