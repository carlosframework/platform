package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The permanent console floor for process sizes (#1743, spec
// 2026-12-06-process-formation-design.md §6.8, Paul's ruling 7). Console
// host console.example.com, account bab.

// psFloorWant is PZ-33 as a box prints it.
const psFloorWant = "this console build predates process sizes, and this deployment has set one (control/console-floors/process-sizes.json), so it cannot run here. promote a console build of v0.56.0 or later"

// TestProcessSizesFloorIsPinned pins the first release that carries #1743,
// and the two strings a box and a console build must agree on for ever: a
// deployment's key outlives every release, and every later console build
// must still carry the capability.
func TestProcessSizesFloorIsPinned(t *testing.T) {
	v, ok := ParseReleaseVersion(ProcessSizesFloor)
	if !ok || v != (SemVer{Major: 0, Minor: 56, Patch: 0}) {
		t.Fatalf("ProcessSizesFloor = %q, want v0.56.0", ProcessSizesFloor)
	}
	if f, _ := ParseReleaseVersion(FleetSizesFloor); v.Compare(f) <= 0 {
		t.Fatalf("ProcessSizesFloor %s is not above FleetSizesFloor %s", ProcessSizesFloor, FleetSizesFloor)
	}
	if ConsoleProcessSizesFloorKey != "control/console-floors/process-sizes.json" {
		t.Fatalf("floor key = %q", ConsoleProcessSizesFloorKey)
	}
	if ConsoleProcessSizesCapability != "carlos-console-capability:process-sizes.v1" {
		t.Fatalf("capability = %q", ConsoleProcessSizesCapability)
	}
}

// TestProcessSizesFloorTagCarriesTheFloor (branch review R1, Fable P1-1):
// ProcessSizesFloor must be the first release that carries #1743. Once
// the floor's tag exists, its own tree must define the constant; a
// release cut without it (as v0.55.0 was, at 4b5be69ef) is a box that
// passes the floor and ignores process sizes. Re-pin the floor when this
// fails. git answers it, as the moves scan's tests ask git: a checkout
// with no git or no such tag (not cut yet, or not fetched) has nothing to
// check. It reads the tagged tree, not history, so a shallow clone
// answers as a full one does (branch review R2).
func TestProcessSizesFloorTagCarriesTheFloor(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	switch answer, detail := floorTagCheck(".", ProcessSizesFloor); answer {
	case floorTagUnknown:
		t.Logf("cannot check tag %s here: %s", ProcessSizesFloor, detail)
	case floorTagLacks:
		t.Fatalf("tag %s does not carry ProcessSizesFloor (%s): that release was cut without process sizes; re-pin the floor to the release that carries them", ProcessSizesFloor, detail)
	}
}

// floorTagAnswer is what git in a checkout says of the floor's tag.
type floorTagAnswer int

const (
	floorTagUnknown floorTagAnswer = iota // git cannot answer here
	floorTagCarries
	floorTagLacks
)

// floorTagConst is the declaration a release that carries process sizes
// has in internal/release.
const floorTagConst = "const ProcessSizesFloor ="

// floorTagCheck asks git, in the checkout at dir, whether tag's own tree
// declares ProcessSizesFloor in internal/release. It needs the tagged
// commit and its tree, and no history.
func floorTagCheck(dir, tag string) (floorTagAnswer, string) {
	return floorTagDeclares(dir, tag, floorTagConst)
}

// floorTagDeclares is floorTagCheck for any floor's declaration
// (TestSigninGateFloorTagCarriesTheFloor asks it too).
func floorTagDeclares(dir, tag, decl string) (floorTagAnswer, string) {
	git := func(args ...string) *exec.Cmd {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		return cmd
	}
	ref, err := git("rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}").Output()
	commit := string(bytes.TrimSpace(ref))
	if err != nil || commit == "" {
		return floorTagUnknown, "no such tag: not cut yet, or not fetched"
	}
	err = git("grep", "-q", "-F", "-e", decl, commit, "--", ":(top)internal/release/").Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return floorTagCarries, ""
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return floorTagLacks, fmt.Sprintf("its tree, at %s, has no %q in internal/release", commit, decl)
	default:
		return floorTagUnknown, fmt.Sprintf("git cannot read the tree of %s: %v", commit, err)
	}
}

// Astra branch review R2 P2: in a shallow clone, git log -S names the
// shallow boundary as the commit that added the constant, and a tag older
// than that boundary looked like a release without process sizes. The
// check reads the tag's own tree instead, so a shallow clone answers as a
// full one does. Local repositories only: file:// clones, no network.
func TestProcessSizesFloorTagCheckInAShallowClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	const floorSrc = "package release\n\nconst ProcessSizesFloor = \"v0.56.0\"\n"
	for _, tc := range []struct {
		name string
		// tagged is the layoutintent.go of the tagged commit; later
		// commits carry the constant.
		tagged string
		want   floorTagAnswer
	}{
		{"the tag carries the floor", floorSrc, floorTagCarries},
		{"the tag predates the floor", "package release\n", floorTagLacks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := t.TempDir()
			gitIn(t, origin, "init", "-q", "-b", "main")
			commitFile(t, origin, "internal/release/layoutintent.go", tc.tagged, "tagged")
			gitIn(t, origin, "tag", ProcessSizesFloor)
			commitFile(t, origin, "internal/release/layoutintent.go", floorSrc+"\n// Later.\n", "the floor, later")
			commitFile(t, origin, "README", "one\n", "later")
			commitFile(t, origin, "README", "two\n", "later still")

			if got, detail := floorTagCheck(origin, ProcessSizesFloor); got != tc.want {
				t.Fatalf("full history: floorTagCheck = %v (%s), want %v", got, detail, tc.want)
			}

			clone := filepath.Join(t.TempDir(), "clone")
			gitIn(t, "", "clone", "-q", "--depth", "1", "file://"+origin, clone)
			gitIn(t, clone, "fetch", "-q", "--depth", "1", "origin", "tag", ProcessSizesFloor)
			if out := gitIn(t, clone, "rev-parse", "--is-shallow-repository"); out != "true" {
				t.Fatalf("the clone is not shallow: %q", out)
			}
			if got, detail := floorTagCheck(clone, ProcessSizesFloor); got != tc.want {
				t.Fatalf("shallow clone: floorTagCheck = %v (%s), want %v", got, detail, tc.want)
			}

			// No such tag: nothing to check.
			gitIn(t, clone, "tag", "-d", ProcessSizesFloor)
			if got, detail := floorTagCheck(clone, ProcessSizesFloor); got != floorTagUnknown {
				t.Fatalf("no tag: floorTagCheck = %v (%s), want unknown", got, detail)
			}
		})
	}
}

// gitIn runs git in dir with no user or system configuration and fails
// the test on error. It answers git's trimmed output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commitFile writes body to rel under repo and commits it.
func commitFile(t *testing.T, repo, rel, body, msg string) {
	t.Helper()
	p := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", rel)
	gitIn(t, repo, "commit", "-q", "-m", msg)
}

// psFloorListFails fails the listing of the process sizes floor key, and
// only it.
type psFloorListFails struct{ Store }

func (f psFloorListFails) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == ConsoleProcessSizesFloorKey {
		return nil, os.ErrDeadlineExceeded
	}
	return f.Store.List(ctx, prefix)
}

func (f psFloorListFails) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if prefix == ConsoleProcessSizesFloorKey {
		return nil, os.ErrDeadlineExceeded
	}
	if pl, ok := f.Store.(PageLister); ok {
		return pl.ListPage(ctx, prefix, after, limit)
	}
	return f.Store.List(ctx, prefix)
}

// psFloorNoBodyStore fails the test if the process sizes floor's body is
// read: any region host can write that object.
type psFloorNoBodyStore struct {
	*DirStore
	t *testing.T
}

func (f psFloorNoBodyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == ConsoleProcessSizesFloorKey {
		f.t.Fatal("the process sizes floor's body was read")
	}
	return f.DirStore.Get(ctx, key)
}

// TestConsoleFloorProcessSizes drives the one admission, through
// admitConsoleFloor and CheckConsoleFloor: with no key every console build
// is admitted; with the key a build without the capability is refused
// (PZ-33) and one that carries it is admitted; a listing that fails
// refuses for this pass; a program that is not the console is never
// judged.
func TestConsoleFloorProcessSizes(t *testing.T) {
	ctx := context.Background()
	const host, acct, app = "console.example.com", "bab", "console"
	plain := tinyProgram(t, ConsoleProgram)
	with := func(caps ...string) []byte {
		b := plain[:len(plain):len(plain)]
		for _, c := range caps {
			b = append(b, c...)
			b = append(b, 0)
		}
		return b
	}
	builds := map[string][]byte{
		"old":     plain,
		"writers": with(ConsoleStoreWritersCapability),
		"sizes":   with(ConsoleProcessSizesCapability),
		"both":    with(ConsoleStoreWritersCapability, ConsoleProcessSizesCapability),
		"shop":    tinyProgram(t, "github.com/example/shop"),
		"script":  []byte("#!/bin/sh\necho hi\n"),
	}
	opt := t.TempDir()
	for ver, body := range builds {
		if err := StageArtifact(opt, acct, ver, app, body); err != nil {
			t.Fatal(err)
		}
	}
	// admit asks both doors of the admission; they must agree.
	admit := func(s Store, ver string) error {
		t.Helper()
		err := admitConsoleFloor(ctx, s, opt, host, acct, ver, app)
		check := CheckConsoleFloor(ctx, s, opt, host, acct, ver, app)
		if (err == nil) != (check == nil) || (err != nil && err.Error() != check.Error()) {
			t.Fatalf("%s: admitConsoleFloor = %v, CheckConsoleFloor = %v", ver, err, check)
		}
		return err
	}
	admitted := func(when string, s Store, vers ...string) {
		t.Helper()
		for _, ver := range vers {
			if err := admit(s, ver); err != nil {
				t.Fatalf("%s: %s refused: %v", when, ver, err)
			}
		}
	}
	refused := func(when string, s Store, ver, reason string) {
		t.Helper()
		err := admit(s, ver)
		var fe *ConsoleFloorError
		if !errors.Is(err, ErrConsoleFloor) || !errors.As(err, &fe) {
			t.Fatalf("%s: %s = %v, want ErrConsoleFloor", when, ver, err)
		}
		if fe.Host != host || fe.Version != ver || !strings.Contains(fe.Reason, reason) {
			t.Fatalf("%s: %s refused as %+v, want reason %q", when, ver, fe, reason)
		}
	}

	dir := NewDirStore(t.TempDir())
	s := psFloorNoBodyStore{dir, t}
	admitted("no key", s, "old", "writers", "sizes", "both", "shop", "script")

	// The key, create-only: a second put keeps the first and is success.
	if err := PutConsoleProcessSizesFloor(ctx, dir, time.Unix(1_800_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	first, _, err := dir.Get(ctx, ConsoleProcessSizesFloorKey)
	if err != nil || !bytes.Contains(first, []byte(ConsoleProcessSizesCapability)) {
		t.Fatalf("floor body %q, %v", first, err)
	}
	if err := PutConsoleProcessSizesFloor(ctx, dir, time.Unix(1_800_003_600, 0)); err != nil {
		t.Fatalf("a put over an existing floor: %v", err)
	}
	if again, _, _ := dir.Get(ctx, ConsoleProcessSizesFloorKey); !bytes.Equal(first, again) {
		t.Fatal("a second floor put replaced the first")
	}
	// Look-alike keys beside it change nothing.
	for _, k := range []string{ConsoleProcessSizesFloorKey + "x", ConsoleProcessSizesFloorKey + ".bak"} {
		if _, err := dir.Put(ctx, k, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}

	for _, ver := range []string{"old", "writers"} {
		refused("key", s, ver, psFloorWant)
		if err := admit(s, ver); err.Error() != host+": "+ver+": "+psFloorWant+"; not pointed live" {
			t.Fatalf("refusal text = %q", err)
		}
	}
	admitted("key", s, "sizes", "both", "shop", "script")

	// Both floors: a build must carry both capabilities, and is refused by
	// the first rule it fails.
	if err := PutConsoleStoreWritersFloor(ctx, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	refused("both keys", s, "old", "predates write credentials")
	refused("both keys", s, "sizes", "predates write credentials")
	refused("both keys", s, "writers", psFloorWant)
	admitted("both keys", s, "both", "shop", "script")

	// The listing fails: no console build is admitted this pass, the one
	// that carries the capability included, and no other program is judged.
	for name, store := range map[string]Store{
		"key absent":  psFloorListFails{NewDirStore(t.TempDir())},
		"key present": psFloorListFails{dir},
	} {
		for _, ver := range []string{"old", "writers", "sizes", "both"} {
			if name == "key present" && (ver == "old" || ver == "sizes") {
				// Refused by the store-writers rule before the failing listing.
				refused(name, store, ver, "predates write credentials")
				continue
			}
			refused("listing fails, "+name, store, ver, "the console floor could not be checked")
			refused("listing fails, "+name, store, ver, ConsoleProcessSizesFloorKey)
		}
		admitted("listing fails, "+name, store, "shop", "script")
	}
	// No store at all refuses a console build and nothing else.
	refused("no store", nil, "both", "the console floor could not be checked")
	admitted("no store", nil, "shop", "script")
}

// PointLive is where the floor binds: with the key, a console build from
// before process sizes is not pointed live and the running one stays.
func TestPointLiveRefusesAConsoleFromBeforeProcessSizes(t *testing.T) {
	ctx := context.Background()
	const host = "console.example.com"
	plain := tinyProgram(t, ConsoleProgram)
	aware := append(plain[:len(plain):len(plain)], ConsoleProcessSizesCapability...)
	s := NewDirStore(t.TempDir())
	opt := t.TempDir()
	for ver, body := range map[string][]byte{"running": aware, "older": plain, "newer": append(aware[:len(aware):len(aware)], 0)} {
		if err := StageArtifact(opt, "bab", ver, "console", body); err != nil {
			t.Fatal(err)
		}
	}
	if err := pointLive(opt, host, "bab", "running", "console"); err != nil {
		t.Fatal(err)
	}
	if err := PutConsoleProcessSizesFloor(ctx, s, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := PointLive(ctx, s, opt, host, "bab", "older", "console"); !errors.Is(err, ErrConsoleFloor) || !strings.Contains(err.Error(), psFloorWant) {
		t.Fatalf("PointLive(older) = %v, want PZ-33", err)
	}
	if v, _ := LiveVersion(opt, host); v != "running" {
		t.Fatalf("live = %q after a refused repoint", v)
	}
	if err := PointLive(ctx, s, opt, host, "bab", "newer", "console"); err != nil {
		t.Fatalf("PointLive(newer) = %v", err)
	}
	if v, _ := LiveVersion(opt, host); v != "newer" {
		t.Fatalf("live = %q, want newer", v)
	}
}

// TestConsoleFloorKeysAreNeverDeleted: the floor is permanent (ruling 7),
// and the bucket policy denies deletes under control/console-floors/. No
// production source in the module pairs a console floor key with a Delete,
// and this package offers no function that would.
func TestConsoleFloorKeysAreNeverDeleted(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	floorNames := []string{"console-floors", "ConsoleProcessSizesFloorKey", "ConsoleStoreWritersFloorKey"}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(src), "\n") {
			code, _, _ := strings.Cut(line, "//")
			if !strings.Contains(code, "Delete") && !strings.Contains(code, "Remove") {
				continue
			}
			for _, n := range floorNames {
				if strings.Contains(code, n) {
					rel, _ := filepath.Rel(root, p)
					t.Errorf("%s:%d names a console floor key beside a delete: %s", rel, i+1, strings.TrimSpace(line))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
