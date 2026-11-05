package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The floor names a release (design
// docs/superpowers/specs/2026-11-05-hosts-floor-names-a-release-design.md).
// Every floor check but the console roll script compares release versions:
// a binary has no git history, so it cannot tell whether it contains a
// commit. A floor that names only a commit (flagship's, written by a console
// rolled from a checkout) therefore refused every release. Activation now
// writes a release floor only, and `console hosts-used raise-floor` gives an
// existing commit floor the release of the console running it, when an
// operator's platform checkout shows that release contains the commit.

// The approved strings (docs/superpowers/notes/copy/hosts-floor-names-a-release.md).
const (
	msgHostsFloorNotARelease = "This console isn't a release build, so the history's floor can't name a release. Build it from a release tag with make build-console SHA=<tag>, then run this again." // C14
	msgFloorBuildNotARelease = "This console isn't a release build, so it can't vouch for a release. Run this with a release console."                                                                // R2
	msgFloorNone             = "The hostname history has no floor yet. Completing the history writes one."                                                                                            // R4
	msgFloorChanged          = "The floor changed while this ran. Run this again."                                                                                                                    // R12
)

func msgFloorNotARelease(name string) string { // R1
	return name + " isn't a release tag. Name one like v0.34.4."
}

func msgFloorNotThisRelease(build, rel string) string { // R3
	return "This console is " + build + ", not " + rel + ". Run this with the " + rel + " console. Its stamped commit identifies the commit for that release."
}

func msgFloorAlreadyARelease(v string) string { // R5
	return "The floor already names a release, " + v + "."
}

func msgFloorNoFullCommit(rel string) string { // R6
	return "The floor doesn't name a full commit, so the checkout can't show that " + rel + " contains it."
}

func msgFloorNoTag(rel string) string { // R7
	return "The checkout has no tag " + rel + ". Fetch the platform repo's tags, then run this again."
}

func msgFloorCheckoutMissing(commit string) string { // R8
	return "The checkout doesn't have commit " + commit + ". Fetch the platform repo, then run this again."
}

func msgFloorTagNotThisBuild(rel, tagged, built string) string { // R9
	return "The checkout's tag " + rel + " names " + tagged + ", but this console was built from " + built + "."
}

// msgFloorGrafted is R14: a checkout whose history a grafts file rewrites.
const msgFloorGrafted = "The checkout has a grafts file, which changes Git's commit history. Ancestry checks in this checkout cannot be trusted. Use a fresh clone of the platform repository."

func msgFloorNotContained(rel, floor string) string { // R11
	return rel + " doesn't contain the floor's commit, " + floor + ". Name a later release."
}

// MsgFloorRaised is R13, what raise-floor prints when it has written.
func MsgFloorRaised(from, to provision.HostsFloor) string {
	return "The hostname history's floor is now " + to.Version + " (" + to.Commit + "). It was " + from.Version + " (" + from.Commit + ")."
}

// releaseTagShape is a release's version stamp ("v0.34.4"), as update.go's.
var releaseTagShape = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// releaseTag parses a release tag; ok is false for anything else.
func releaseTag(s string) (release.SemVer, bool) {
	if !releaseTagShape.MatchString(s) {
		return release.SemVer{}, false
	}
	return release.ParseSemVer(s[1:])
}

// IsReleaseTag reports whether s is a release's version stamp.
func IsReleaseTag(s string) bool {
	_, ok := releaseTag(s)
	return ok
}

// FloorCheckout answers what raise-floor asks of an operator's platform
// checkout. Commits are full object names.
type FloorCheckout interface {
	// TagCommit is the commit refs/tags/<tag> names, or ErrCheckoutNoTag.
	TagCommit(ctx context.Context, tag string) (string, error)
	// Contains reports whether ancestor is descendant or one of its
	// ancestors. A commit the checkout does not have is a
	// CheckoutMissingError.
	Contains(ctx context.Context, descendant, ancestor string) (bool, error)
}

// ErrCheckoutNoTag is a tag the checkout does not have.
var ErrCheckoutNoTag = errors.New("console: the checkout has no such tag")

// ErrCheckoutGrafted is a checkout with a grafts file, which gives commits
// parents they do not have.
var ErrCheckoutGrafted = errors.New("console: the checkout has a grafts file")

// CheckoutMissingError is a commit the checkout does not have.
type CheckoutMissingError struct{ Commit string }

func (e CheckoutMissingError) Error() string {
	return "console: the checkout has no commit " + e.Commit
}

// RaiseHostsFloor gives a floor that names only a commit the release rel
// and its commit, when build (this console) is rel and the checkout shows
// that build's stamped commit contains the floor's. rel must be this
// console's own release: its stamped commit is the only evidence of which
// commit a release is, since a local tag can be moved (Astra r1 P1-1: an
// older tag moved onto the floor's commit would name a published release
// that lacks it). The checkout's tag must agree with the stamp. The write
// is conditional on the floor read, so a floor changed meanwhile is not
// overwritten. Every refusal writes nothing.
func RaiseHostsFloor(ctx context.Context, store release.Store, build provision.HostsFloor, rel string, co FloorCheckout) (from, to provision.HostsFloor, err error) {
	if !IsReleaseTag(rel) {
		return from, to, errors.New(msgFloorNotARelease(rel))
	}
	if !IsReleaseTag(build.Version) || !fullCommit.MatchString(build.Commit) {
		return from, to, errors.New(msgFloorBuildNotARelease)
	}
	if build.Version != rel {
		return from, to, errors.New(msgFloorNotThisRelease(build.Version, rel))
	}
	floor, etag, err := provision.ReadHostsFloor(ctx, store)
	if err != nil {
		return from, to, fmt.Errorf("read the floor: %w", err)
	}
	if floor == nil {
		return from, to, errors.New(msgFloorNone)
	}
	from = *floor
	if IsReleaseTag(floor.Version) {
		return from, to, errors.New(msgFloorAlreadyARelease(floor.Version))
	}
	if !fullCommit.MatchString(floor.Commit) {
		return from, to, errors.New(msgFloorNoFullCommit(rel))
	}
	tagged, err := co.TagCommit(ctx, rel)
	if errors.Is(err, ErrCheckoutNoTag) {
		return from, to, errors.New(msgFloorNoTag(rel))
	}
	if err != nil {
		return from, to, err
	}
	if tagged != build.Commit {
		return from, to, errors.New(msgFloorTagNotThisBuild(rel, tagged, build.Commit))
	}
	if ok, err := co.Contains(ctx, build.Commit, floor.Commit); err != nil {
		return from, to, checkoutRefusal(err)
	} else if !ok {
		return from, to, errors.New(msgFloorNotContained(rel, floor.Commit))
	}
	to = provision.HostsFloor{Version: rel, Commit: build.Commit}
	if _, err := provision.WriteHostsFloor(ctx, store, to, etag); errors.Is(err, release.ErrCASConflict) {
		return from, provision.HostsFloor{}, errors.New(msgFloorChanged)
	} else if err != nil {
		return from, provision.HostsFloor{}, fmt.Errorf("write the floor: %w", err)
	}
	return from, to, nil
}

func checkoutRefusal(err error) error {
	if errors.Is(err, ErrCheckoutGrafted) {
		return errors.New(msgFloorGrafted)
	}
	var missing CheckoutMissingError
	if errors.As(err, &missing) {
		return errors.New(msgFloorCheckoutMissing(missing.Commit))
	}
	return err
}

// GitCheckout is a platform checkout on disk, read with git. Its answers
// are the commits' own history (Astra r2): every git it runs ignores the
// caller's GIT_* environment (GIT_GRAFT_FILE, GIT_DIR, object directories,
// replace-ref bases) and replace refs, reads no commit-graph, and a
// checkout with a grafts file is refused. A commit is looked up only as an
// object name of the checkout's own hash format, so a ref named like one
// never stands in for it.
type GitCheckout struct{ Dir string }

// gitEnv is the environment without GIT_* variables, with replace objects
// off.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_NO_REPLACE_OBJECTS=1")
}

func (g GitCheckout) git(ctx context.Context, args ...string) (string, int, error) {
	full := append([]string{"-C", g.Dir, "-c", "core.useReplaceRefs=false", "-c", "core.commitGraph=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = gitEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strings.TrimSpace(string(out)), exit.ExitCode(), fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), 0, nil
}

// TagCommit resolves refs/tags/<tag> to the commit it names, through an
// annotated tag. Only a release tag is asked for.
func (g GitCheckout) TagCommit(ctx context.Context, tag string) (string, error) {
	if !IsReleaseTag(tag) {
		return "", ErrCheckoutNoTag
	}
	if _, _, err := g.git(ctx, "rev-parse", "--git-dir"); err != nil {
		return "", err
	}
	out, code, err := g.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/tags/"+tag+"^{commit}")
	if code == 1 && out == "" {
		return "", ErrCheckoutNoTag
	}
	if err != nil {
		return "", err
	}
	if !fullCommit.MatchString(out) {
		return "", fmt.Errorf("git resolved %s to %q, not a commit", tag, out)
	}
	return out, nil
}

// hashLength is the length of a full object name in the checkout's hash
// format.
func (g GitCheckout) hashLength(ctx context.Context) (int, error) {
	format, _, err := g.git(ctx, "rev-parse", "--show-object-format")
	switch {
	case err != nil:
		return 0, err
	case format == "sha1":
		return 40, nil
	case format == "sha256":
		return 64, nil
	}
	return 0, fmt.Errorf("git: unknown object format %q", format)
}

// grafted reports whether the checkout has a grafts file.
func (g GitCheckout) grafted(ctx context.Context) (bool, error) {
	path, _, err := g.git(ctx, "rev-parse", "--git-path", "info/grafts")
	if err != nil {
		return false, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(g.Dir, path)
	}
	if _, err := os.Lstat(path); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

// Contains is git merge-base --is-ancestor over two full object names of
// the checkout's hash format, each resolved as that object and checked to
// be a commit. A checkout with a grafts file is ErrCheckoutGrafted.
func (g GitCheckout) Contains(ctx context.Context, descendant, ancestor string) (bool, error) {
	if grafted, err := g.grafted(ctx); err != nil {
		return false, err
	} else if grafted {
		return false, ErrCheckoutGrafted
	}
	n, err := g.hashLength(ctx)
	if err != nil {
		return false, err
	}
	for _, c := range []string{descendant, ancestor} {
		if len(c) != n || !fullCommit.MatchString(c) {
			return false, CheckoutMissingError{Commit: c}
		}
		if got, _, err := g.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", c+"^{commit}"); err != nil || got != c {
			return false, CheckoutMissingError{Commit: c}
		}
	}
	_, code, err := g.git(ctx, "merge-base", "--is-ancestor", ancestor, descendant)
	switch code {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	return false, err
}
