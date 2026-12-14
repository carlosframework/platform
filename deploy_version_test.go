package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/release"
)

var contentVersionRE = regexp.MustCompile(`^build-[0-9a-f]{12}$`)

// outsideGit moves the test into a folder no git repository contains.
func outsideGit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	t.Chdir(dir)
	return dir
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
}

func TestGitCommitIsEmptyWhenThereIsNone(t *testing.T) {
	dir := outsideGit(t)
	if got, err := gitCommit(); got != "" || err != nil {
		t.Fatalf("outside a repository: %q, %v; want nothing", got, err)
	}
	gitInit(t, dir)
	if got, err := gitCommit(); got != "" || err != nil {
		t.Fatalf("in a repository with no commit: %q, %v; want nothing", got, err)
	}
	t.Chdir(initGitRepo(t, false))
	if got, err := gitCommit(); err != nil || !regexp.MustCompile(`^[0-9a-f]{4,}$`).MatchString(got) {
		t.Fatalf("in a repository: %q, %v; want its short commit", got, err)
	}
	t.Setenv("PATH", t.TempDir())
	if got, err := gitCommit(); got != "" || err != nil {
		t.Fatalf("with no git: %q, %v; want nothing", got, err)
	}
}

// A repository git will not read may hold a commit and uncommitted changes,
// so it is refused: naming the build after its contents would ship past the
// dirty-tree guard. Another user's checkout fails the same way; a broken
// worktree is the shape a test can make without being two users.
func TestDeployVersionRefusesARepositoryGitCannotRead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := outsideGit(t)
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /nowhere/at/all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := deployVersion("", false)
	if got != "" || err == nil || !strings.Contains(err.Error(), "not a git repository: /nowhere/at/all") {
		t.Fatalf("a repository git cannot read: %q, %v; want git's own reason", got, err)
	}
	if got, err := deployVersion("v7", true); got != "v7" || err != nil {
		t.Fatalf("a typed version there: %q, %v; want v7", got, err)
	}
}

// The same build gets the same name, so a repeat is a no-op, and anything
// a release cannot change under one version gets a new name.
func TestContentNameFollowsWhatTheReleaseIs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	site := func(name, file, body string) []string { return []string{filepath.Dir(write(name+"/"+file, body))} }
	one, two := write("app", "one"), write("other", "two")
	arm, amd := write("linux-arm64", "one"), write("linux-amd64", "two")
	name := func(b deployBuild, target string, paths ...string) string {
		t.Helper()
		v, err := b.name(paths, target)
		if err != nil {
			t.Fatal(err)
		}
		if !contentVersionRE.MatchString(v) || !release.ValidVersion(v) {
			t.Fatalf("version %q is not a valid build- name", v)
		}
		return v
	}
	static, binary := deployBuild{Kind: "static"}, deployBuild{Kind: "binary"}
	first := name(static, "linux-arm64", site("site", "index.html", "hello")...)
	if again := name(static, "linux-arm64", site("copy", "index.html", "hello")...); again != first {
		t.Fatalf("the same files in another folder: %s and %s", first, again)
	}
	if other := name(static, "linux-amd64", site("site", "index.html", "hello")...); other != first {
		t.Fatalf("a site is named after a target it does not have: %s and %s", first, other)
	}
	a := name(deployBuild{Kind: "binary", Assets: []string{"/a/", "/b/"}}, "linux-arm64", one)
	if b := name(deployBuild{Kind: "binary", Assets: []string{"/b/", "/a/"}}, "linux-arm64", one); a != b {
		t.Fatalf("the same folders in another order: %s and %s", a, b)
	}
	seen := map[string]string{first: "site", a: "two asset folders"}
	for what, v := range map[string]string{
		"changed file": name(static, "", site("site3", "index.html", "hello again")...),
		"renamed file": name(static, "", site("site4", "home.html", "hello")...),
		"binary":       name(binary, "linux-arm64", one),
		"other binary": name(binary, "linux-arm64", two),
		"other target": name(binary, "linux-amd64", one),
		"two targets":  name(binary, "linux-arm64", arm, amd),
		"swap":         name(deployBuild{Kind: "binary", Swap: "hold"}, "linux-arm64", one),
		"mail":         name(deployBuild{Kind: "binary", Mail: "submit"}, "linux-arm64", one),
		"one size":     name(deployBuild{Kind: "binary", Assets: []string{"/a/"}, ImageSizes: []int{48}}, "linux-arm64", one),
		"one folder":   name(deployBuild{Kind: "binary", Assets: []string{"/a/"}}, "linux-arm64", one),
		"capabilities": name(deployBuild{Kind: "binary", Capabilities: &caps.Set{}}, "linux-arm64", one),
	} {
		if was, dup := seen[v]; dup {
			t.Errorf("%s has the same name as %s: %s", what, was, v)
		}
		seen[v] = what
	}
	if _, err := binary.name([]string{filepath.Join(dir, "gone")}, "linux-arm64"); err == nil {
		t.Error("a missing file got a name")
	}
}

// The whole command: with no --version and no commit to name the build
// after, deploy ships, promotes and watches one name it made itself, says
// which. Deploying the same build again is the same version, and a change
// is a new one. A repository
// nothing was ever committed to is all untracked files, which the
// dirty-tree guard must not refuse.
func TestDeployWithNoCommitNamesTheBuildItself(t *testing.T) {
	t.Run("no repository", func(t *testing.T) { deployWithNoCommit(t, outsideGit(t)) })
	t.Run("no commit yet", func(t *testing.T) {
		dir := outsideGit(t)
		gitInit(t, dir)
		deployWithNoCommit(t, dir)
	})
}

func deployWithNoCommit(t *testing.T, dir string) {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t) // moves to an empty folder of its own
	t.Chdir(dir)
	const app, host, channel = "titogo", "titogo.example.test", "canary/dev"
	bin := filepath.Join(dir, "titogo")
	fc := newDeployFakeConsole(t, "")
	fc.repeatIsNoOp = true
	fc.setInstances([]apiInstanceRecord{{Host: host, Channel: channel}})
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: fc.ts.URL, Address: "paul@keymail.dev", Token: "cli-token", ExpiresAt: time.Now().Add(time.Hour)})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	// The edge serves whatever was promoted last.
	edgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		w.Header().Set("X-Carlos-Version", fc.promoteVersions[len(fc.promoteVersions)-1])
		w.WriteHeader(http.StatusOK)
	}))
	defer edgeSrv.Close()
	origOrigin := watchOrigin
	watchOrigin = func(string) string { return edgeSrv.URL }
	defer func() { watchOrigin = origOrigin }()

	for i, body := range []string{"one", "one", "two"} {
		if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		build := deployBuild{Kind: "binary"}
		want, err := build.name([]string{bin}, "linux-arm64")
		if err != nil {
			t.Fatal(err)
		}
		buf := captureStdout(t)
		runDeploy([]string{"-app", app, "-account", "ops", "-channel", channel, "-timeout", "5s", bin})
		out := buf.String()
		for _, line := range []string{fmt.Sprintf(deployNamedByContent, want), "live https://" + host} {
			if !strings.Contains(out, line) {
				t.Fatalf("deploy %d: stdout = %q, want it to contain %q", i, out, line)
			}
		}
		if repeat := strings.Contains(out, "already shipped"); repeat != (i == 1) {
			t.Fatalf("deploy %d: already shipped = %v:\n%s", i, repeat, out)
		}
		if got := fc.shipVersions[i]; got != want {
			t.Fatalf("deploy %d shipped %q, want %q", i, got, want)
		}
		if got := fc.shipBodies[i]; got != body {
			t.Fatalf("deploy %d sent %q, want %q", i, got, body)
		}
	}
	if !slices.Equal(fc.promoteVersions, fc.shipVersions) || fc.shipVersions[0] != fc.shipVersions[1] || fc.shipVersions[1] == fc.shipVersions[2] {
		t.Fatalf("shipped %v and promoted %v, want A, A, B in both", fc.shipVersions, fc.promoteVersions)
	}
}

// The name stands for the bytes it was made from, whatever the console does:
// a build that changes between the naming and the upload is not shipped. The
// upload is cut short, so a console of any age has no release to store.
func TestShipRefusesABuildThatChangedAfterItWasNamed(t *testing.T) {
	for _, kind := range []string{"binary", "static"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			file, path := filepath.Join(dir, "index.html"), dir
			if kind == "binary" {
				path = file
			}
			write := func(body string) {
				t.Helper()
				if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			uploads := make(chan error, 2)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				err := r.ParseMultipartForm(1 << 20)
				if err == nil && strings.Contains(r.FormValue("meta"), "expect_artifacts") {
					t.Error("the console is asked to check the bytes: it refuses an empty one, or ignores the question")
				}
				uploads <- err
				if err != nil {
					http.Error(w, "bad upload", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"version":"v"}`)
			}))
			defer ts.Close()
			s := &apiSession{console: ts.URL, c: newConsoleClient(ts.URL, "cli-token")}
			ship := func(between func()) error {
				t.Helper()
				version, err := s.prepareDeploy("", deployBuild{Kind: kind}, []string{path}, "linux-arm64")
				if err != nil {
					t.Fatal(err)
				}
				between()
				fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
				if err := fs.Parse([]string{path}); err != nil {
					t.Fatal(err)
				}
				_, err = runShipAPI(s, apiAcct{Seg: "ops"}, fs, "shop", version, kind, "linux-arm64", "", "", nil, false, false)
				return err
			}
			write("one")
			if err := ship(func() { write("two") }); !errors.Is(err, errDeployBuildChanged) || err.Error() != errDeployBuildChanged.Error() {
				t.Fatalf("a build changed after it was named: %v, want %v", err, errDeployBuildChanged)
			}
			if err := <-uploads; err == nil {
				t.Fatal("the console was sent a whole release")
			}
			for _, body := range []string{"two", ""} {
				write(body)
				if err := ship(func() {}); err != nil {
					t.Fatalf("deploying %q unchanged: %v", body, err)
				}
				if err := <-uploads; err != nil {
					t.Fatalf("%q did not arrive whole: %v", body, err)
				}
			}
		})
	}
}

// A version that names something else promises nothing about the bytes, so
// they are not checked, as before.
func TestPrepareDeployKeepsAVersionItWasGiven(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(bin, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &apiSession{}
	if got, err := s.prepareDeploy("abc1234", deployBuild{Kind: "binary"}, []string{bin}, "linux-arm64"); got != "abc1234" || err != nil || s.shipNamed != nil {
		t.Fatalf("version %q, %v, digests %v; want abc1234 and none", got, err, s.shipNamed)
	}
}

// Only a branch nothing was ever committed to has no commit. One git cannot
// read may have plenty, so it is refused, with git's reason and not what
// else git had to say.
func TestDeployVersionRefusesABranchGitCannotRead(t *testing.T) {
	dir := initGitRepo(t, false)
	t.Chdir(dir)
	ref, err := gitAnswer("symbolic-ref", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", filepath.FromSlash(ref)), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, trace := range []string{"0", "1"} {
		t.Setenv("GIT_TRACE", trace)
		got, err := deployVersion("", false)
		if got != "" || err == nil || err.Error() != fmt.Sprintf(deployGitRefused, "No such ref: HEAD") {
			t.Fatalf("GIT_TRACE=%s: %q, %v; want git's reason", trace, got, err)
		}
	}
}

func TestGitCommitIsEmptyWhenThereIsNoneAndGitIsTalkative(t *testing.T) {
	dir := outsideGit(t)
	t.Setenv("GIT_TRACE", "1")
	if got, err := gitCommit(); got != "" || err != nil {
		t.Fatalf("outside a repository: %q, %v; want nothing", got, err)
	}
	gitInit(t, dir)
	if got, err := gitCommit(); got != "" || err != nil {
		t.Fatalf("in a repository with no commit: %q, %v; want nothing", got, err)
	}
}

// Git says "not a git repository" of a checkout it cannot recognise as well
// as of an ordinary folder. A .git with something in it tells them apart.
func TestDeployVersionRefusesACheckoutGitDoesNotRecognise(t *testing.T) {
	dir := initGitRepo(t, false)
	sub := filepath.Join(dir, "web", "dist")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(dir, "gone"))
	// Git goes by where the folder really is, whatever path led to it.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{dir, sub, link} {
		t.Chdir(at)
		if got, err := deployVersion("", false); got != "" || err == nil || !strings.Contains(err.Error(), "not a git repository") {
			t.Fatalf("in %s: %q, %v; want git's reason", at, got, err)
		}
	}
	// An empty one holds nothing to ship past.
	t.Chdir(outsideGit(t))
	if err := os.Mkdir(".git", 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := deployVersion("", false); got != "" || err != nil {
		t.Fatalf("with an empty .git: %q, %v; want nothing", got, err)
	}
}
