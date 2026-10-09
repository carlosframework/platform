package instancectl

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"

	_ "modernc.org/sqlite"
)

// StagedExe is a nested generation's executable as the agent names it: the
// staged build of the attempt, its version and the sha256 the attempt
// verified (zero-downtime spec §7.5 step 3).
type StagedExe struct {
	Path    string
	Version string
	Digest  string
}

// ErrStagedExe is root refusing to mount a staged executable it cannot
// vouch for. The agent abandons the swap; nothing is mounted.
var ErrStagedExe = errors.New("instancectl: staged executable refused")

// validateStagedExe is root's check before it mounts a staged build into a
// tenant's namespace. Root mounts only what is provably that host's own
// app's staged build:
//   - The path must be exactly release.VersionPath for the host's account
//     and app, as its registry row records them, at the attempt's version.
//     Another app's build, another account's, or any other path is refused.
//   - The file is opened beneath the version store with every component
//     resolved without a symlink (instancefs.OpenBeneath).
//   - Its sha256 must be the attempt's digest.
//
// The version store is written by root alone, so what is checked here is
// what the bind will find.
func (s *Server) validateStagedExe(host string, x StagedExe) error {
	if s.HostApp == nil || s.OptDir == "" {
		return fmt.Errorf("%w: this service has no registry view", ErrStagedExe)
	}
	if !release.ValidVersion(x.Version) || len(x.Digest) != 2*sha256.Size {
		return fmt.Errorf("%w: version %q, digest %q", ErrStagedExe, x.Version, x.Digest)
	}
	acct, app, err := s.HostApp(host)
	if err != nil || app == "" {
		return fmt.Errorf("%w: %s has no app on this box (%v)", ErrStagedExe, host, err)
	}
	want := release.VersionPath(s.OptDir, release.RouteAccount(registry.Route{Account: acct}), x.Version, app)
	if x.Path != want {
		return fmt.Errorf("%w: %q is not %s's staged %s (%q)", ErrStagedExe, x.Path, host, x.Version, want)
	}
	versions := filepath.Join(s.OptDir, "versions")
	rel, err := filepath.Rel(versions, want)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStagedExe, err)
	}
	f, err := instancefs.OpenBeneath(versions, rel, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStagedExe, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("%w: %v", ErrStagedExe, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(x.Digest) {
		return fmt.Errorf("%w: %s has digest %s, the attempt verified %s", ErrStagedExe, want, got, x.Digest)
	}
	return nil
}

// refuseStagedExe answers 403 for a start whose staged executable root
// cannot vouch for, and reports whether it did. A request that names none
// is not refused here. It is the one place both start paths (a generation's
// and the legacy sidecar's) validate, before anything is laid out.
func (s *Server) refuseStagedExe(w http.ResponseWriter, req request, unit string) bool {
	if req.exe.Path == "" {
		return false
	}
	if err := s.validateStagedExe(req.host, req.exe); err != nil {
		s.logf("instance-control: %s: not starting %s: %v", req.host, unit, err)
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusForbidden)
		return true
	}
	return false
}

// ensureGenExeAt lays out generation n's executable mount. It points at a
// validated staged build when x names one, and at the live link otherwise
// (plan 2's ensureGenExe).
func (s *Server) ensureGenExeAt(host string, n uint64, x StagedExe) error {
	if x.Path == "" {
		return s.ensureGenExe(host, n)
	}
	return ensureExe(s.ExeRoot, GenKey(host, n), x.Path, host)
}

// ensureHostExeAt lays out the host's own executable mount (the one the
// original templates bind: <ExeRoot>/<id>/app). It points at a validated
// staged build when x names one, which only a legacy sidecar's start does,
// and at the live link otherwise (ensureHostExe).
func (s *Server) ensureHostExeAt(host string, x StagedExe) error {
	if x.Path == "" {
		return s.ensureHostExe(host)
	}
	return ensureExe(s.ExeRoot, provision.InstanceID(host), x.Path, host)
}

// dataDir is the agent's data directory: CARLOS_DATA_DIR, else /data (the
// agent's own resolver in host/agent.go, repeated as instanceexec does).
func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

// registryHostApp reads a host's account and app from the agent's registry
// at path, read-only. Root must never leave root-owned files beside the
// agent's WAL database, so the read is only attempted while the agent has
// the registry open, that is, while its -wal and -shm files exist. SQLite
// would otherwise create them (mode=ro does not stop it making the wal-index
// of a WAL database), owned by root and unusable by the agent. With either
// missing the lookup is refused and the start with it. A refused lookup is
// an abandoned swap, never a failed build.
func registryHostApp(path string) func(host string) (string, string, error) {
	return func(host string) (string, string, error) {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			fi, err := os.Lstat(p)
			if err != nil {
				return "", "", fmt.Errorf("registry %s is not open by the agent (%v)", path, err)
			}
			if !fi.Mode().IsRegular() {
				return "", "", fmt.Errorf("registry %s: %s is not a regular file", path, p)
			}
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			return "", "", err
		}
		defer db.Close()
		var acct, app string
		err = db.QueryRow(`SELECT account, app FROM routes WHERE host = ?`, host).Scan(&acct, &app)
		return acct, app, err
	}
}
