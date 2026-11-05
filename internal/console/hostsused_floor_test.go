package console

// The floor names a release (docs/superpowers/specs/2026-11-05-hosts-floor-names-a-release-design.md):
// RaiseHostsFloor turns a floor that names only a commit into one that names
// this console's release, when an operator checkout shows the release
// contains it, and Activate writes a release floor only.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Commits of a fake history: c0 <- floorC <- c2 <- c3 <- c4, linear.
const (
	c0     = "1000000000000000000000000000000000000000"
	floorC = "2000000000000000000000000000000000000000"
	c2     = "3000000000000000000000000000000000000000"
	c3     = "4000000000000000000000000000000000000000"
	c4     = "5000000000000000000000000000000000000000"
	stray  = "6000000000000000000000000000000000000000" // not in the checkout
)

// fakeCheckout is a linear history and its tags.
type fakeCheckout struct {
	order  []string
	tags   map[string]string
	during func() // runs inside the first Contains, to race the write
}

func newFakeCheckout() *fakeCheckout {
	return &fakeCheckout{
		order: []string{c0, floorC, c2, c3, c4},
		tags:  map[string]string{"v0.28.28": c0, "v0.28.29": c2, "v0.34.3": c3, "v0.34.4": c4},
	}
}

func (f *fakeCheckout) TagCommit(_ context.Context, tag string) (string, error) {
	c, ok := f.tags[tag]
	if !ok {
		return "", ErrCheckoutNoTag
	}
	return c, nil
}

func (f *fakeCheckout) Contains(_ context.Context, descendant, ancestor string) (bool, error) {
	if f.during != nil {
		run := f.during
		f.during = nil
		run()
	}
	at := map[string]int{}
	for i, c := range f.order {
		at[c] = i
	}
	d, ok := at[descendant]
	if !ok {
		return false, CheckoutMissingError{Commit: descendant}
	}
	a, ok := at[ancestor]
	if !ok {
		return false, CheckoutMissingError{Commit: ancestor}
	}
	return a <= d, nil
}

var bareFloor = provision.HostsFloor{Version: floorC[:8], Commit: floorC}

func floorStore(t *testing.T, f *provision.HostsFloor) release.Store {
	t.Helper()
	st := release.NewDirStore(t.TempDir())
	if f != nil {
		if _, err := provision.WriteHostsFloor(context.Background(), st, *f, ""); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func readFloor(t *testing.T, st release.Store) *provision.HostsFloor {
	t.Helper()
	f, _, err := provision.ReadHostsFloor(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestRaiseFloorNamesThisConsolesRelease: a floor naming only a commit
// becomes this console's release and its stamped commit, when the
// checkout's tag for that release is that commit and it contains the
// floor's commit.
func TestRaiseFloorNamesThisConsolesRelease(t *testing.T) {
	build := provision.HostsFloor{Version: "v0.34.4", Commit: c4}
	st := floorStore(t, &bareFloor)
	from, to, err := RaiseHostsFloor(context.Background(), st, build, "v0.34.4", newFakeCheckout())
	if err != nil {
		t.Fatal(err)
	}
	if from != bareFloor || to != build {
		t.Fatalf("raised %+v to %+v, want %+v to %+v", from, to, bareFloor, build)
	}
	if got := readFloor(t, st); got == nil || *got != build {
		t.Fatalf("floor = %+v, want %+v", got, build)
	}
}

// TestRaiseFloorRefuses: every refusal writes nothing, and says why. A
// release other than this console's is refused whatever the checkout's
// tags say: a local tag can be moved, and only this console's stamped
// commit vouches for which commit its release is (Astra r1 P1-1).
func TestRaiseFloorRefuses(t *testing.T) {
	release4 := provision.HostsFloor{Version: "v0.34.4", Commit: c4}
	releaseFloor := provision.HostsFloor{Version: "v0.33.0", Commit: c0}
	for _, c := range []struct {
		name  string
		floor *provision.HostsFloor
		build provision.HostsFloor
		rel   string
		edit  func(*fakeCheckout)
		want  string
	}{
		{"a name that is not a release", &bareFloor, release4, "v0.34", nil, msgFloorNotARelease("v0.34")},
		{"a branch name", &bareFloor, release4, "main", nil, msgFloorNotARelease("main")},
		{"a dev console", &bareFloor, provision.HostsFloor{Version: "dev", Commit: c4}, "v0.34.4", nil, msgFloorBuildNotARelease},
		{"a console stamped with a commit", &bareFloor, provision.HostsFloor{Version: c4[:8], Commit: c4}, "v0.34.4", nil, msgFloorBuildNotARelease},
		{"a console with no full commit", &bareFloor, provision.HostsFloor{Version: "v0.34.4", Commit: c4[:12]}, "v0.34.4", nil, msgFloorBuildNotARelease},
		{"a release newer than this console", &bareFloor, provision.HostsFloor{Version: "v0.34.3", Commit: c3}, "v0.34.4", nil, msgFloorNotThisRelease("v0.34.3", "v0.34.4")},
		{"a release older than this console", &bareFloor, release4, "v0.28.29", nil, msgFloorNotThisRelease("v0.34.4", "v0.28.29")},
		{"an older tag moved onto the floor", &bareFloor, release4, "v0.28.28", func(f *fakeCheckout) { f.tags["v0.28.28"] = floorC }, msgFloorNotThisRelease("v0.34.4", "v0.28.28")},
		{"no floor", nil, release4, "v0.34.4", nil, msgFloorNone},
		{"a floor that names a release", &releaseFloor, release4, "v0.34.4", nil, msgFloorAlreadyARelease("v0.33.0")},
		{"a floor with no full commit", &provision.HostsFloor{Version: "50c0cb14", Commit: "50c0cb14"}, release4, "v0.34.4", nil, msgFloorNoFullCommit("v0.34.4")},
		{"no such tag", &bareFloor, release4, "v0.34.4", func(f *fakeCheckout) { delete(f.tags, "v0.34.4") }, msgFloorNoTag("v0.34.4")},
		{"the tag is not this console's commit", &bareFloor, release4, "v0.34.4", func(f *fakeCheckout) { f.tags["v0.34.4"] = c3 }, msgFloorTagNotThisBuild("v0.34.4", c3, c4)},
		{"this console does not contain the floor", &bareFloor, release4, "v0.34.4", func(f *fakeCheckout) { f.order = []string{c0, c2, c3, c4, floorC} }, msgFloorNotContained("v0.34.4", floorC)},
		{"this console's commit is not in the checkout", &bareFloor, provision.HostsFloor{Version: "v0.34.4", Commit: stray}, "v0.34.4", func(f *fakeCheckout) { f.tags["v0.34.4"] = stray }, msgFloorCheckoutMissing(stray)},
		{"the floor's commit is not in the checkout", &provision.HostsFloor{Version: stray[:8], Commit: stray}, release4, "v0.34.4", nil, msgFloorCheckoutMissing(stray)},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := floorStore(t, c.floor)
			co := newFakeCheckout()
			if c.edit != nil {
				c.edit(co)
			}
			_, _, err := RaiseHostsFloor(context.Background(), st, c.build, c.rel, co)
			if err == nil || err.Error() != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			got := readFloor(t, st)
			if (got == nil) != (c.floor == nil) || (got != nil && *got != *c.floor) {
				t.Fatalf("floor = %+v, want it unchanged at %+v", got, c.floor)
			}
		})
	}
}

// TestRaiseFloorLosesARace: a floor that changes between the read and the
// write is not overwritten (the history's conditional update).
func TestRaiseFloorLosesARace(t *testing.T) {
	st := floorStore(t, &bareFloor)
	other := provision.HostsFloor{Version: "v0.30.0", Commit: c2}
	co := newFakeCheckout()
	co.during = func() {
		_, etag, err := provision.ReadHostsFloor(context.Background(), st)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provision.WriteHostsFloor(context.Background(), st, other, etag); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := RaiseHostsFloor(context.Background(), st, provision.HostsFloor{Version: "v0.34.4", Commit: c4}, "v0.34.4", co)
	if err == nil || err.Error() != msgFloorChanged {
		t.Fatalf("err = %v, want %q", err, msgFloorChanged)
	}
	if got := readFloor(t, st); got == nil || *got != other {
		t.Fatalf("floor = %+v, want the other writer's %+v", got, other)
	}
}

// TestActivateRefusesABuildThatIsNotARelease: the floor activation writes
// names a release, so every floor check can compare versions. A console
// that is not a release build refuses before anything is written.
func TestActivateRefusesABuildThatIsNotARelease(t *testing.T) {
	for _, v := range []string{"dev", "50c0cb14", "v0.0.0-test", "0.34.4", ""} {
		t.Run("version "+v, func(t *testing.T) {
			l := invFx(t)
			a := activation(l)
			a.Floor = provision.HostsFloor{Version: v, Commit: testFloor.Commit}
			_, err := a.Activate(context.Background(), rosterOf(t, l), clean([]string{"kept.shop.example.com.db"}, nil), nil)
			refusedWith(t, err, msgHostsFloorNotARelease)
			if marked(t, l.fx.rel, "kept.shop.example.com") {
				t.Fatal("the refused activation marked a hostname")
			}
			if f, _, err := provision.ReadHostsFloor(context.Background(), l.fx.rel); err != nil || f != nil {
				t.Fatalf("floor = %+v %v, want none", f, err)
			}
			if st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel); err != nil || st.Mode == provision.HostsModeActive {
				t.Fatalf("state = %+v %v, want not active", st, err)
			}
		})
	}
}

// gitRepo is a real checkout: a <- b <- c on main, d on a side branch off
// a, tags on b and c, and a branch named like c's commit pointing at a.
func gitRepo(t *testing.T) (dir string, a, b, c, d string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = filepath.Join(t.TempDir(), "platform")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	commit := func(msg string) string {
		git("commit", "-q", "--allow-empty", "-m", msg)
		return git("rev-parse", "HEAD")
	}
	a = commit("a")
	b = commit("b")
	git("tag", "-a", "v1.0.0", "-m", "carlos v1.0.0")
	c = commit("c")
	git("tag", "v1.1.0")
	git("checkout", "-q", "-b", "side", a)
	d = commit("d")
	git("checkout", "-q", "main")
	git("branch", c, a)
	return dir, a, b, c, d
}

// TestGitCheckout: tags resolve to the commit they name, annotated or not;
// commits are found by object name only, never through a ref named like
// one; ancestry is git's.
func TestGitCheckout(t *testing.T) {
	dir, a, b, c, d := gitRepo(t)
	co := GitCheckout{Dir: dir}
	ctx := context.Background()
	for tag, want := range map[string]string{"v1.0.0": b, "v1.1.0": c} {
		if got, err := co.TagCommit(ctx, tag); err != nil || got != want {
			t.Errorf("TagCommit(%s) = %q %v, want %s", tag, got, err, want)
		}
	}
	if got, err := co.TagCommit(ctx, "v2.0.0"); !errors.Is(err, ErrCheckoutNoTag) {
		t.Errorf("TagCommit(v2.0.0) = %q %v, want ErrCheckoutNoTag", got, err)
	}
	for _, x := range []struct {
		desc, anc string
		want      bool
	}{{c, a, true}, {c, b, true}, {b, b, true}, {a, c, false}, {d, b, false}, {d, a, true}} {
		if got, err := co.Contains(ctx, x.desc, x.anc); err != nil || got != x.want {
			t.Errorf("Contains(%s, %s) = %v %v, want %v", x.desc[:7], x.anc[:7], got, err, x.want)
		}
	}
	// The branch named like c points at a: c is still the commit c.
	if got, err := co.Contains(ctx, c, b); err != nil || !got {
		t.Errorf("Contains(c, b) through a branch named c = %v %v, want true", got, err)
	}
	var missing CheckoutMissingError
	if _, err := co.Contains(ctx, stray, a); !errors.As(err, &missing) || missing.Commit != stray {
		t.Errorf("Contains(stray, a) = %v, want CheckoutMissingError for %s", err, stray)
	}
	if _, err := co.Contains(ctx, c, stray); !errors.As(err, &missing) || missing.Commit != stray {
		t.Errorf("Contains(c, stray) = %v, want CheckoutMissingError for %s", err, stray)
	}
	if _, err := (GitCheckout{Dir: filepath.Join(dir, "nope")}).TagCommit(ctx, "v1.0.0"); err == nil || errors.Is(err, ErrCheckoutNoTag) {
		t.Errorf("TagCommit in no checkout = %v, want a failure that is not 'no tag'", err)
	}
}

// TestGitCheckoutIgnoresRewrittenHistory (Astra r2 P1-1): the checkout's
// ancestry is the commits' own parents. A grafts file in the repository is
// refused; an inherited GIT_GRAFT_FILE, replace refs and a commit-graph are
// not consulted.
func TestGitCheckoutIgnoresRewrittenHistory(t *testing.T) {
	ctx := context.Background()
	t.Run("inherited GIT_GRAFT_FILE", func(t *testing.T) {
		dir, _, b, _, d := gitRepo(t)
		grafts := filepath.Join(t.TempDir(), "grafts")
		if err := os.WriteFile(grafts, []byte(d+" "+b+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_GRAFT_FILE", grafts)
		if got, err := (GitCheckout{Dir: dir}).Contains(ctx, d, b); err != nil || got {
			t.Fatalf("Contains(d, b) with GIT_GRAFT_FILE = %v %v, want false", got, err)
		}
	})
	t.Run("replace refs", func(t *testing.T) {
		dir, _, b, _, d := gitRepo(t)
		gitIn(t, dir, "replace", "--graft", d, b)
		if got, err := (GitCheckout{Dir: dir}).Contains(ctx, d, b); err != nil || got {
			t.Fatalf("Contains(d, b) with a replace ref = %v %v, want false", got, err)
		}
	})
	t.Run("a grafts file in the repository", func(t *testing.T) {
		dir, a, b, c, d := gitRepo(t)
		path := gitIn(t, dir, "rev-parse", "--git-path", "info/grafts")
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(d+" "+b+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		co := GitCheckout{Dir: dir}
		if _, err := co.Contains(ctx, d, b); !errors.Is(err, ErrCheckoutGrafted) {
			t.Fatalf("Contains(d, b) with a grafts file = %v, want ErrCheckoutGrafted", err)
		}
		if _, err := co.Contains(ctx, c, a); !errors.Is(err, ErrCheckoutGrafted) {
			t.Fatalf("Contains(c, a) with a grafts file = %v, want ErrCheckoutGrafted", err)
		}
	})
}

// TestGitCheckoutObjectNamesMatchItsFormat (Astra r2 P1-2): a commit name
// whose length is not the checkout's hash format is never looked up, so a
// ref named like it cannot stand in for it.
func TestGitCheckoutObjectNamesMatchItsFormat(t *testing.T) {
	ctx := context.Background()
	dir, a, _, c, _ := gitRepo(t)
	sha256Name := strings.Repeat("ab", 32)
	gitIn(t, dir, "branch", sha256Name, a)
	var missing CheckoutMissingError
	if _, err := (GitCheckout{Dir: dir}).Contains(ctx, c, sha256Name); !errors.As(err, &missing) {
		t.Fatalf("Contains(c, a 64-hex branch) in a SHA-1 checkout = %v, want CheckoutMissingError", err)
	}

	dir256 := filepath.Join(t.TempDir(), "platform256")
	if out, err := exec.Command("git", "init", "-q", "--object-format=sha256", "-b", "main", dir256).CombinedOutput(); err != nil {
		t.Skipf("git can't make a SHA-256 repository: %v\n%s", err, out)
	}
	gitIn(t, dir256, "commit", "-q", "--allow-empty", "-m", "a")
	first := gitIn(t, dir256, "rev-parse", "HEAD")
	gitIn(t, dir256, "commit", "-q", "--allow-empty", "-m", "b")
	head := gitIn(t, dir256, "rev-parse", "HEAD")
	if len(head) != 64 {
		t.Fatalf("SHA-256 HEAD = %q", head)
	}
	sha1Name := strings.Repeat("cd", 20)
	gitIn(t, dir256, "branch", sha1Name, first)
	co := GitCheckout{Dir: dir256}
	if got, err := co.Contains(ctx, head, first); err != nil || !got {
		t.Fatalf("Contains(head, first) in a SHA-256 checkout = %v %v, want true", got, err)
	}
	if _, err := co.Contains(ctx, head, sha1Name); !errors.As(err, &missing) || missing.Commit != sha1Name {
		t.Fatalf("Contains(head, a 40-hex branch) in a SHA-256 checkout = %v, want CheckoutMissingError", err)
	}
}

// TestRaiseFloorRefusesAGraftedCheckout: the grafts refusal reaches the
// operator as R14 and writes nothing.
func TestRaiseFloorRefusesAGraftedCheckout(t *testing.T) {
	st := floorStore(t, &bareFloor)
	_, _, err := RaiseHostsFloor(context.Background(), st, provision.HostsFloor{Version: "v0.34.4", Commit: c4}, "v0.34.4", graftedCheckout{newFakeCheckout()})
	if err == nil || err.Error() != msgFloorGrafted {
		t.Fatalf("err = %v, want %q", err, msgFloorGrafted)
	}
	if got := readFloor(t, st); got == nil || *got != bareFloor {
		t.Fatalf("floor = %+v, want it unchanged", got)
	}
}

type graftedCheckout struct{ *fakeCheckout }

func (graftedCheckout) Contains(context.Context, string, string) (bool, error) {
	return false, ErrCheckoutGrafted
}

// gitIn runs git in dir with a fixed identity and no user configuration.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
