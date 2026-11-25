package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// `carlos releases pull` (#1389 item 1): the source half of copying a
// shipped release from one console to another, so production runs the
// exact bytes staging tested. It writes the manifest the source stores and
// every artifact it names into a directory, checking each file against the
// manifest's size and sha256. `carlos ship --from-release` is the target
// half.

const (
	// releaseManifestMaxBytes caps the manifest read: a manifest is a few
	// KiB, and a body past this is not one.
	releaseManifestMaxBytes = 1 << 20
	// releaseManifestTimeout bounds the manifest read, headers and body:
	// doStream's client has no timeout of its own.
	releaseManifestTimeout = 2 * time.Minute

	releasesPullUsage        = "usage: carlos releases pull <version> --app <a> --out <dir> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	releasesPullNeedsConsole = "carlos releases pull needs a console. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos login"
	releasesPullDone         = "pulled %s %s into %s. every file matches its digest"
	releasesPullLocked       = "another pull is writing to %s. if none is running, remove %s and pull again"

	// pullLockName is the file a pull holds its directory with.
	pullLockName = ".carlos-pull.lock"
)

// runReleasesPull is `carlos releases pull <version> --app <a> --out <dir>`.
func runReleasesPull(args []string) error {
	fs := flag.NewFlagSet("releases pull", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to read the release from (default: the only logged-in one)")
	out := fs.String("out", "", "directory to write the manifest and artifacts into (created if missing)")
	fs.Usage = flagUsage(fs, releasesPullUsage)
	pos, _ := parseInterspersed(fs, args)
	if len(pos) != 1 || strings.TrimSpace(*out) == "" {
		fs.Usage()
		return exitCode(2)
	}
	version := pos[0]

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(releasesPullNeedsConsole)
	}
	printUsing(stdout, sess)
	ctx := context.Background()
	acct := apiAccount(acctRaw, acctIDRaw)
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(ctx); err != nil {
			return err
		}
	}
	name := strings.TrimSpace(*app)
	if name == "" {
		if name, err = sess.defaultApp(ctx, acct, true); err != nil {
			return err
		}
		if name == "" {
			return errors.New(releasesPullUsage)
		}
	}
	_, err = pullRelease(ctx, sess, acct, name, version, *out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, releasesPullDone+"\n", name, version, *out)
	return nil
}

// pullRelease writes app's release version into out: every artifact first,
// each checked against the manifest, then manifest.json with the exact
// bytes the console stores. Every file is written to a fresh temp file in
// out and renamed into place, and manifest.json is renamed in last, so a
// directory holding it always holds the whole release, even after a crash;
// a directory without it is an interrupted pull, which a second pull
// finishes.
func pullRelease(ctx context.Context, sess *apiSession, a apiAcct, app, version, out string) (*release.Manifest, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	unlock, err := lockPullDir(out)
	if err != nil {
		return nil, err
	}
	defer unlock()
	manifestPath := filepath.Join(out, "manifest.json")
	if _, err := os.Lstat(manifestPath); err == nil {
		return nil, alreadyHoldsRelease(out)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	raw, err := sess.releaseManifestRaw(ctx, a, app, version)
	if err != nil {
		return nil, err
	}
	var m release.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("the console's manifest for %s %s does not parse: %w", app, version, err)
	}
	if m.Version != version {
		return nil, fmt.Errorf("the console answered with release %q, not %q", m.Version, version)
	}
	if len(m.Artifacts) == 0 {
		return nil, fmt.Errorf("release %s %s names no files", app, version)
	}
	keys := make([]string, 0, len(m.Artifacts))
	files := map[string]bool{}
	for k, art := range m.Artifacts {
		if !validPulledFile(art.File) {
			return nil, fmt.Errorf("the release names a file %q that cannot be written safely", art.File)
		}
		// Normalised as macOS and Windows file systems do: two names that
		// differ only in case would land on one file there.
		fold := pulledFileKey(art.File)
		if files[fold] {
			return nil, fmt.Errorf("the release names the file %q twice", art.File)
		}
		files[fold] = true
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		art := m.Artifacts[k]
		if err := pullArtifactBounded(ctx, sess, a, app, version, m.IsRootfs(), art, filepath.Join(out, art.File)); err != nil {
			return nil, err
		}
	}
	if err := publishManifest(out, manifestPath, raw); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Another pull finished into out while this one downloaded.
			return nil, alreadyHoldsRelease(out)
		}
		return nil, err
	}
	return &m, nil
}

// lockPullDir takes out's pull lock: it creates out/.carlos-pull.lock
// exclusively, so two pulls never write into one directory at once, and
// refuses when the lock already exists. unlock removes the lock this pull
// created, and only that.
func lockPullDir(out string) (unlock func(), err error) {
	lock := filepath.Join(out, pullLockName)
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf(releasesPullLocked, out, lock)
	}
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(lock)
		return nil, err
	}
	return func() { _ = os.Remove(lock) }, nil
}

// alreadyHoldsRelease is the refusal of a directory with a manifest.json.
func alreadyHoldsRelease(out string) error {
	return fmt.Errorf("%s already holds a release. pull into a new or empty directory", out)
}

// publishManifest writes raw to a temp file in out, syncs it, and
// publishes it as manifestPath with publishNoReplace, so manifest.json
// never exists with partial bytes and an existing one is never replaced.
func publishManifest(out, manifestPath string, raw []byte) error {
	f, err := os.CreateTemp(out, "manifest.json.partial-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o644)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return publishNoReplace(tmp, manifestPath)
}

// publishNoReplace gives the complete file tmp the name dst in one step,
// refusing (an error matching fs.ErrExist) when dst already exists, and
// removes tmp either way. A hard link is the portable no-replace publish:
// os.Rename replaces dst on every platform. Hard links work on Linux,
// macOS and NTFS.
func publishNoReplace(tmp, dst string) error {
	err := os.Link(tmp, dst)
	// Once dst is published, a temp name left beside it is untidy, not
	// wrong: nothing reads it.
	_ = os.Remove(tmp)
	return err
}

// pullArtifactBounded is pullArtifact under the deadline its kind ships
// under: a rootfs image may take as long to leave as it took to arrive.
func pullArtifactBounded(ctx context.Context, sess *apiSession, a apiAcct, app, version string, rootfs bool, art release.Artifact, dst string) error {
	limit := shipTimeout
	if rootfs {
		limit = shipRootfsTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return sess.pullArtifact(ctx, a, app, version, art, dst)
}

// validPulledFile reports whether a manifest's File name can be written
// into the pull directory as itself, on every system a pull or a ship may
// run on: one plain name of ASCII letters, digits, '.', '_' and '-', not
// the manifest, not the pull's lock, not a partial download's name
// (<file>.partial, or a temp file's <file>.partial-*). Those compare
// without case, as macOS and Windows file systems do. Names Windows would
// read as another file or a device are refused everywhere: a trailing dot
// (Windows drops it, so "manifest.json." is manifest.json; it also refuses
// "." and ".."), and the device names CON, PRN, AUX, NUL, COM1-9 and
// LPT1-9, alone or with an extension. Superscript COM and LPT digits are
// not ASCII, so they never get this far.
func validPulledFile(name string) bool {
	lower := strings.ToLower(name)
	return name != "" && plainASCIIName(name) &&
		!strings.HasSuffix(name, ".") &&
		!windowsDeviceName(lower) &&
		lower != "manifest.json" && lower != pullLockName &&
		!strings.HasSuffix(lower, ".partial") &&
		!strings.Contains(lower, ".partial-")
}

// plainASCIIName reports whether every byte of name is an ASCII letter, a
// digit, '.', '_' or '-'.
func plainASCIIName(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// windowsDeviceName reports whether the lower-case name is a Windows device
// (con, prn, aux, nul, com1-9, lpt1-9), alone or with an extension.
func windowsDeviceName(lower string) bool {
	stem, _, _ := strings.Cut(lower, ".")
	switch stem {
	case "con", "prn", "aux", "nul":
		return true
	}
	return len(stem) == 4 && (strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt")) &&
		stem[3] >= '1' && stem[3] <= '9'
}

// pulledFileKey is name as macOS and Windows file systems compare it: case
// folded, trailing dots and spaces dropped.
func pulledFileKey(name string) string {
	return strings.ToLower(strings.TrimRight(name, ". "))
}

// releasePath is the read doors' path for one release of app.
func releasePath(a apiAcct, app, version, tail string) string {
	return apiPath(a, app, "/releases/"+url.PathEscape(version)+tail)
}

// releaseManifestRaw reads GET .../releases/{version}/manifest: the exact
// bytes the console stores.
func (s *apiSession) releaseManifestRaw(ctx context.Context, a apiAcct, app, version string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseManifestTimeout)
	defer cancel()
	res, err := s.c.doStream(ctx, http.MethodGet, releasePath(a, app, version, "/manifest"), nil, -1, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, releaseManifestMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		return nil, apiErrorFromBody(res.StatusCode, body)
	}
	if len(body) > releaseManifestMaxBytes {
		return nil, fmt.Errorf("the console's manifest for %s %s is larger than %d bytes", app, version, releaseManifestMaxBytes)
	}
	return body, nil
}

// pullArtifact streams one artifact to a fresh temp file beside dst
// (<file>.partial-*, created exclusively, so a symlink already in the
// directory is never followed), hashing as it goes, and renames it over dst
// only when its size and sha256 match art. A mismatch or a failed read
// removes the temp file.
func (s *apiSession) pullArtifact(ctx context.Context, a apiAcct, app, version string, art release.Artifact, dst string) error {
	res, err := s.c.doStream(ctx, http.MethodGet, releasePath(a, app, version, "/artifacts/"+url.PathEscape(art.File)), nil, -1, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, releaseManifestMaxBytes))
		return apiErrorFromBody(res.StatusCode, body)
	}
	f, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".partial-*")
	if err != nil {
		return err
	}
	partial := f.Name()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, art.Size+1))
	closeErr := f.Close()
	sum := hex.EncodeToString(h.Sum(nil))
	if copyErr != nil || closeErr != nil || n != art.Size || sum != art.SHA256 {
		_ = os.Remove(partial)
		mismatch := fmt.Errorf("%s: got %d bytes with sha256 %s but the release says %d bytes with sha256 %s. the partial file was removed", art.File, n, sum, art.Size, art.SHA256)
		if cause := errors.Join(copyErr, closeErr); cause != nil {
			return fmt.Errorf("%w: %w", mismatch, cause)
		}
		return mismatch
	}
	err = os.Chmod(partial, 0o644)
	if err == nil {
		err = os.Rename(partial, dst)
	}
	if err != nil {
		_ = os.Remove(partial)
	}
	return err
}
