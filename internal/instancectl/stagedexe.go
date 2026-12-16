package instancectl

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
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
// what the bind will find. It reads the host's owner itself; a binary start,
// which reads the owner once for its jit decision too, calls
// validateStagedExeFor with that owner (#405 decision 2).
func (s *Server) validateStagedExe(host string, x StagedExe) error {
	if s.HostApp == nil || s.OptDir == "" {
		return fmt.Errorf("%w: %v", ErrStagedExe, errNoRegistryView)
	}
	if !release.ValidVersion(x.Version) || len(x.Digest) != 2*sha256.Size {
		return fmt.Errorf("%w: version %q, digest %q", ErrStagedExe, x.Version, x.Digest)
	}
	o, err := s.hostOwner(host)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStagedExe, err)
	}
	return s.validateStagedExeFor(host, o, x)
}

// validateStagedExeFor is validateStagedExe against owner o, the host's
// owner as the start already read it: the path must be exactly o's
// VersionPath at the attempt's version.
func (s *Server) validateStagedExeFor(host string, o jitOwner, x StagedExe) error {
	if s.HostApp == nil || s.OptDir == "" {
		return fmt.Errorf("%w: %v", ErrStagedExe, errNoRegistryView)
	}
	if !release.ValidVersion(x.Version) || len(x.Digest) != 2*sha256.Size {
		return fmt.Errorf("%w: version %q, digest %q", ErrStagedExe, x.Version, x.Digest)
	}
	if o.App == "" {
		return fmt.Errorf("%w: %s has no app on this box", ErrStagedExe, host)
	}
	want := release.VersionPath(s.OptDir, release.RouteAccount(registry.Route{Account: o.Acct}), x.Version, o.App)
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

// ValidateStagedExe applies the same host-app check to root claim launches.
func (s *Server) ValidateStagedExe(host string, x StagedExe) error {
	return s.validateStagedExe(host, x)
}

// refuseStagedExe answers 403 for a start whose staged executable root
// cannot vouch for, and reports whether it did. A request that names none
// is not refused here. It is the one place every path that binds a staged
// build validates (a generation's start; the original run, seed and
// sidecar units), before anything is laid out. o and oerr are the host's
// owner as the start read it (hostOwner): the check is against that owner,
// so a start never validates against one owner and decides jit for another.
func (s *Server) refuseStagedExe(w http.ResponseWriter, req request, unit string, o jitOwner, oerr error) bool {
	if req.exe.Path == "" {
		return false
	}
	err := fmt.Errorf("%w: %v", ErrStagedExe, oerr)
	if oerr == nil {
		err = s.validateStagedExeFor(req.host, o, req.exe)
	}
	if err != nil {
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
// staged build when x names one (a legacy sidecar's start, or a run or seed
// unit running the build its cold wake recorded), and at the live link
// otherwise (ensureHostExe). A run's command has a mount of its own
// (ensureCmdExeAt), so none of these starts can repoint the source a
// command is about to bind.
func (s *Server) ensureHostExeAt(host string, x StagedExe) error {
	if s.SandboxEffective == execsandbox.EffectiveGVisor {
		if _, err := GVisorID(host, RoleRun, 0); err != nil {
			return err
		}
		s.gvisorStaged.Delete(host)
		if x.Path != "" {
			if err := s.validateStagedExe(host, x); err != nil {
				return err
			}
		}
	}
	var err error
	if x.Path == "" {
		err = s.ensureHostExe(host)
	} else {
		err = ensureExe(s.ExeRoot, provision.InstanceID(host), x.Path, host)
	}
	if err == nil && x.Path != "" && s.SandboxEffective == execsandbox.EffectiveGVisor {
		s.gvisorStaged.Store(host, x)
	}
	return err
}

// ensureCmdExeAt lays out a one-shot role's executable mount, apart from
// the host's (merge ruling M4): <ExeRoot>/<id>/cmd-app and cmd-live/<host>
// for a command, tty-app and tty-live/<host> for a session, which only that
// role's template binds. A command, a session and a sidecar starting on
// different builds around a swap therefore never overwrite the source
// another is about to bind. It points at a validated staged build when x
// names one, and at the live link otherwise.
func (s *Server) ensureCmdExeAt(role Role, host string, x StagedExe) error {
	app, live, ok := oneShotExe(role)
	if !ok {
		return fmt.Errorf("exe: role %s has no one-shot sources", role)
	}
	target := x.Path
	if target == "" {
		target = filepath.Join(LiveDir, host)
	}
	return ensureExeAs(s.ExeRoot, provision.InstanceID(host), target, host, app, live)
}

// removeCmdExe removes a one-shot role's executable mount sources, once
// its unit is stopped: they name a build the instance may no longer serve.
// Only role's own two go; the other one-shot role's stay. Best-effort, as
// removeGenFiles is: a leftover is two links in /run, rewritten by the next
// start of the role.
func (s *Server) removeCmdExe(role Role, iid string) {
	app, live, ok := oneShotExe(role)
	if !ok || s.ExeRoot == "" || iid == "" || strings.ContainsAny(iid, "/\x00") || iid == "." || iid == ".." {
		return
	}
	dir := filepath.Join(s.ExeRoot, iid)
	_ = os.Remove(filepath.Join(dir, app))
	_ = os.RemoveAll(filepath.Join(dir, live))
}

// oneShotExe is a one-shot role's two executable mount sources.
func oneShotExe(role Role) (app, live string, ok bool) {
	switch role {
	case RoleCmd:
		return CmdExeApp, CmdExeLive, true
	case RoleTTY:
		return TTYExeApp, TTYExeLive, true
	}
	return "", "", false
}
