// The on-box version store — ported from Eleven versions.go.
//
// Versioned, side-by-side deploys: the box runs one binary per host, but
// they need not be the SAME binary. Each host's unit execs
// <opt>/live/<host>, a symlink into a content store at
// <opt>/versions/<ver>/<app>. Swapping one link (and restarting one unit)
// moves one host to a new build while every other host stays put — so a new
// build can be canaried on one host before it's promoted fleet-wide, and
// rolled back per host.
//
// The opt dir defaults from CARLOS_OPT_DIR (default /opt/carlos), but every
// function takes the base dir as a parameter so tests never touch /opt.
package release

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// OptDir is the on-box install root: CARLOS_OPT_DIR, default /opt/carlos.
// Resolved at call time (not init) so a test's Setenv is honoured.
func OptDir() string {
	if d := os.Getenv("CARLOS_OPT_DIR"); d != "" {
		return d
	}
	return "/opt/carlos"
}

func versionsDir(optDir string) string { return filepath.Join(optDir, "versions") }
func liveDir(optDir string) string     { return filepath.Join(optDir, "live") }

// VersionPath is where a staged build of app lives: <opt>/versions/<ver>/<app>.
func VersionPath(optDir, ver, app string) string {
	return filepath.Join(versionsDir(optDir), ver, app)
}

// LiveLink is the per-host pointer the unit execs (<opt>/live/<host>) — a
// symlink to a VersionPath. Swapping it atomically is how one host moves
// between versions independently of the others.
func LiveLink(optDir, host string) string { return filepath.Join(liveDir(optDir), host) }

// versionRe keeps a version usable as a directory name (no slashes, no
// traversal).
var versionRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func ValidVersion(v string) bool {
	return v != "" && len(v) <= 64 && v != "." && v != ".." && versionRe.MatchString(v)
}

// CopyFileAtomic copies src to dst via a temp file + rename, so a reader
// never sees a half-written binary (and a crashed copy leaves the old one
// intact).
func CopyFileAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// O_CREATE's mode is masked by umask; set it explicitly so the binary is +x.
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// WriteFileAtomic is CopyFileAtomic for in-memory bytes (a downloaded,
// sha256-verified artifact).
func WriteFileAtomic(dst string, data []byte, mode os.FileMode) error {
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil { // umask, as above
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// StageArtifact puts verified artifact bytes into the store under ver, so
// hosts can be pointed at it. Idempotent: re-staging overwrites.
func StageArtifact(optDir, ver, app string, data []byte) error {
	if !ValidVersion(ver) {
		return fmt.Errorf("invalid version %q (allowed: letters, digits, . _ -)", ver)
	}
	if !ValidApp(app) {
		return fmt.Errorf("invalid app %q", app)
	}
	dir := filepath.Join(versionsDir(optDir), ver)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// MkdirAll's mode is masked by the caller's umask, so a tight operator
	// umask (e.g. 077 from a hardened shell) leaves the version dir 0700 —
	// the sandboxed service user then can't traverse in to exec its binary
	// (203/EXEC "Permission denied", found staging a canary on Eleven).
	// Force it, like the write below forces the binary's +x.
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	return WriteFileAtomic(VersionPath(optDir, ver, app), data, 0o755)
}

// PointLive atomically repoints a host's live symlink at ver's build of app.
// It verifies ver is staged first, so a typo can't leave a dangling link
// that would fail the unit's ExecStart on the next restart.
func PointLive(optDir, host, ver, app string) error {
	target := VersionPath(optDir, ver, app)
	if _, err := os.Stat(target); err != nil {
		return fmt.Errorf("version %q of %s is not staged (%s)", ver, app, target)
	}
	if err := os.MkdirAll(liveDir(optDir), 0o755); err != nil {
		return err
	}
	link := LiveLink(optDir, host)
	tmp := link + ".tmp"
	_ = os.Remove(tmp) // a leftover temp link from a crashed swap
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LiveVersion reports the version a host's live symlink currently points at,
// or "" (no error) if the host hasn't been put under version management yet.
func LiveVersion(optDir, host string) (string, error) {
	target, err := os.Readlink(LiveLink(optDir, host))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	// target = <opt>/versions/<ver>/<app> -> the parent dir's name is <ver>.
	return filepath.Base(filepath.Dir(target)), nil
}

// WaitHealthyVersion waits until the host behind socket not only answers but
// reports the expected build at /api/version — so a deploy fails loudly if
// the process is still the old binary (a stale socket, or a restart that
// didn't take), rather than silently "succeeding".
func WaitHealthyVersion(socket, wantBuild string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := unixHTTPClient(socket)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://carlos/api/version")
		if err == nil {
			var body struct {
				Build string `json:"build"`
			}
			derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body)
			resp.Body.Close()
			if derr == nil && body.Build == wantBuild {
				return nil
			}
			if derr != nil {
				last = fmt.Errorf("read /api/version: %v", derr)
			} else {
				last = fmt.Errorf("live build %q != expected %q", body.Build, wantBuild)
			}
		} else {
			last = err
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("host didn't report build %q within %s: %v", wantBuild, timeout, last)
}

// ProbeVersion reads the build the process behind a socket is ACTUALLY
// serving (its /api/version), not the symlink target — how a status probe
// catches an awake hibernating host that repointed its symlink but still
// runs the old binary. "" + ok=false when the socket doesn't answer (asleep,
// or no such host).
func ProbeVersion(socket string) (build string, ok bool) {
	resp, err := unixHTTPClient(socket).Get("http://carlos/api/version")
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var body struct {
		Build string `json:"build"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body) != nil {
		return "", false
	}
	return body.Build, body.Build != ""
}

// unixHTTPClient dials a unix socket over HTTP — the edge<->host transport,
// reused by the health checks.
func unixHTTPClient(socket string) *http.Client {
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
	}
}
