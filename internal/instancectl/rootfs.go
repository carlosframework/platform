package instancectl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The rootfs start path (rootfs apps design §5, plan 2 Task 5). A rootfs
// instance runs from a squashfs image root mounts into its unit's
// namespace, and the command it runs comes from root's own staged manifest
// (C4): the agent names the staged image, root checks that it is the
// host's own release (C3), resolves the process from the manifest it
// staged beside it, writes the launch under its exe root, and only then
// starts the unit, checking afterwards that systemd placed it in the
// host's slice (C5) and gave it the MemoryDenyWriteExecute the release's
// jit asks for (C10).

// RegistryView is what the control service reads of the registry: a
// host's account and app, and its runtime.
type RegistryView struct {
	DemoPurgeGuard func(context.Context, func() error) error
	DemoRoutes     func() ([]registry.Route, error)
	HostDemo       func(string) (*registry.Route, error)
	HostApp        func(host string) (acct, app string, err error)
	HostRuntime    func(host string) (string, error)
	// ManagedRequired is the hold's required unit set (managed fleets
	// 2c-lite, rule 21): the host's managedHoldRequired. nil refuses every
	// hold.
	ManagedRequired func() ([]string, error)
}

// boxPlatform is release.BoxPlatform, a var so a test on another platform
// can name the key rootfs manifests carry.
var boxPlatform = release.BoxPlatform

// The approved copy this file speaks (docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md).
const (
	// RFS-2-C02; the deck's cell is internal/host/rootfsplacement.go, which
	// carries the same text.
	rootfsProbeNotPassedText = "this box has not passed the rootfs isolation probe on this boot (%s)"
	// RFS-2-C07
	rootfsNotRootfsText = "the staged release for this instance is a binary, not a rootfs image"
	// RFS-2-C08
	rootfsUndeclaredText = "%s is not a process this release declares"
	// RFS-2-C10
	rootfsMissingPathText = "the image has no %s, which the instance needs; rebuild it with carlos ship"
)

// The two shows of a rootfs start, as systemctl is called.
const (
	// rootfsPostStartShow is read after every rootfs start: the invocation,
	// where systemd put the unit, and the one property jit changes.
	rootfsPostStartShow = "show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"
	// rootfsViewShow is genView's shape plus RootImage, for a gen or worker
	// unit and its host slice (preflight 2.11).
	rootfsViewShow = "show -p Slice,RootImage,NeedDaemonReload,MemoryMax,MemoryHigh,MemorySwapMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight"
)

// The jit opt-in (R11, spec §5.11): a second per-start drop-in, by unit
// name, for every rootfs role, and (#405) for every binary instance unit,
// whose drop-in is these bytes plus an owner line (JITDropInFor). Present
// only when the root-staged manifest declares jit; every start rewrites or
// removes it.
const (
	JITDropInName = "50-carlos-jit.conf"
	JITDropIn     = "# Written by carlos instance-control for one start of a release that declares jit (rootfs apps design §5.11); every start rewrites or removes it.\n[Service]\nMemoryDenyWriteExecute=no\n"
)

// systemdImageRoot is where systemd mounts a RootImage= while it sets the
// namespace up; a path it reports under it is a path inside the image.
const systemdImageRoot = "/run/systemd/mount-rootfs"

// fileIdentity is what the digest cache keys a hash by: the opened file's
// device, inode, size and mtime, all read from the descriptor that was
// hashed (fileIdentityOf, linux).
type fileIdentity struct {
	dev, ino uint64
	size     int64
	mtime    time.Time
}

type digestEntry struct {
	fileIdentity
	sum string
}

// imageDigests caches validateStagedImage's hashes by path and identity: a
// 2 GiB image is hashed once, not on every wake, and any change to the file
// (a new inode, a new size, a new mtime) hashes it again.
type imageDigests struct {
	mu     sync.Mutex
	m      map[string]digestEntry
	hashes int
}

// digest answers the sha256 of f, opened at path, from the cache when the
// file's identity is the one that was hashed, and by reading it otherwise.
func (c *imageDigests) digest(path string, f *os.File) (string, error) {
	id, err := fileIdentityOf(f)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	e, ok := c.m[path]
	c.mu.Unlock()
	if ok && e.fileIdentity == id {
		return e.sum, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]digestEntry{}
	}
	c.m[path] = digestEntry{fileIdentity: id, sum: sum}
	c.hashes++
	c.mu.Unlock()
	return sum, nil
}

// hashed is how many times the cache has read a file.
func (c *imageDigests) hashed() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hashes
}

// validateStagedImage is root's check before it mounts an image into a
// tenant's namespace (C3, C4). It accepts only what is provably the host's
// own rootfs release:
//   - the host's row is a rootfs row (HostRuntime), so a binary row can
//     never be started from an image;
//   - the path is exactly release.VersionPath for the host's account and
//     app, as the registry records them, at img.Version;
//   - the file is opened beneath the version store with no symlink at any
//     component (instancefs.OpenBeneath), and its sha256 is img.Digest
//     (cached by file identity);
//   - the staged manifest root wrote beside it is a rootfs manifest whose
//     artifact digest is img.Digest, and it declares the process.
//
// Nothing a tenant can write is read: the version store and the sibling
// are root's, and the registry is the agent's. The bytes are always hashed
// against the manifest's digest; the sibling's recorded digest alone is
// never trusted (Task 3's carry: a reused sibling may name a digest the
// staged bytes do not have). It returns the root-resolved launch.
func (s *Server) validateStagedImage(host string, role Role, img StagedImage) (RootfsLaunch, error) {
	if s.HostApp == nil || s.HostRuntime == nil || s.OptDir == "" {
		return RootfsLaunch{}, fmt.Errorf("%w: this service has no registry view", ErrStagedImage)
	}
	rt, err := s.HostRuntime(host)
	if err != nil {
		return RootfsLaunch{}, fmt.Errorf("%w: %s has no row on this box (%v)", ErrStagedImage, host, err)
	}
	if rt != registry.RuntimeRootfsV1 {
		return RootfsLaunch{}, fmt.Errorf("%w: %s is not a rootfs instance on this box", ErrStagedImage, host)
	}
	if !release.ValidVersion(img.Version) {
		return RootfsLaunch{}, fmt.Errorf("%w: version %q", ErrStagedImage, img.Version)
	}
	if raw, err := hex.DecodeString(img.Digest); err != nil || len(raw) != sha256.Size {
		return RootfsLaunch{}, fmt.Errorf("%w: digest %q is not a sha256", ErrStagedImage, img.Digest)
	}
	acct, app, err := s.HostApp(host)
	if err != nil || app == "" {
		return RootfsLaunch{}, fmt.Errorf("%w: %s has no app on this box (%v)", ErrStagedImage, host, err)
	}
	acct = release.RouteAccount(registry.Route{Account: acct})
	want := release.VersionPath(s.OptDir, acct, img.Version, app)
	if img.Path != want {
		return RootfsLaunch{}, fmt.Errorf("%w: %q is not %s's staged %s (%q)", ErrStagedImage, img.Path, host, img.Version, want)
	}
	versions := filepath.Join(s.OptDir, "versions")
	rel, err := filepath.Rel(versions, want)
	if err != nil {
		return RootfsLaunch{}, fmt.Errorf("%w: %v", ErrStagedImage, err)
	}
	f, err := instancefs.OpenBeneath(versions, rel, os.O_RDONLY, 0)
	if err != nil {
		return RootfsLaunch{}, fmt.Errorf("%w: opening %s beneath the version store, with no symlink in its path: %v", ErrStagedImage, want, err)
	}
	defer f.Close()
	sum, err := s.imageDigests.digest(want, f)
	if err != nil {
		return RootfsLaunch{}, fmt.Errorf("%w: %v", ErrStagedImage, err)
	}
	if !strings.EqualFold(sum, img.Digest) {
		return RootfsLaunch{}, fmt.Errorf("%w: %s has digest %s, the agent verified %s", ErrStagedImage, want, sum, img.Digest)
	}
	m, err := release.ReadStagedManifest(s.OptDir, acct, img.Version, app)
	if err != nil {
		return RootfsLaunch{}, fmt.Errorf("%w: staged manifest: %v", ErrStagedImage, err)
	}
	if m == nil {
		return RootfsLaunch{}, fmt.Errorf("%w: no staged manifest beside %s", ErrStagedImage, want)
	}
	return resolveRootfsLaunch(m, host, role, img)
}

// resolveRootfsLaunch is the command half of validateStagedImage: from the
// root-staged manifest m, the launch for role. The run role is the web
// process; a worker is its own declared process; a cmd or a tty session is
// a declared process other than web (the release process for Plan 3, a
// worker for a one-off run, console for carlos console), with that
// process's own env and working_dir, or an operator's argv (carlos run,
// carlos run -it), which runs where and with what the web process runs
// (Astra R1 finding 7), so a relative command resolves against the image's
// working_dir and along its PATH. jit comes from this manifest and nowhere
// else (spec §5.11).
func resolveRootfsLaunch(m *release.Manifest, host string, role Role, img StagedImage) (RootfsLaunch, error) {
	if !m.IsRootfs() {
		return RootfsLaunch{}, fmt.Errorf("%w: %s", ErrStagedImage, rootfsNotRootfsText)
	}
	art, ok := m.BoxArtifact(boxPlatform())
	if !ok {
		return RootfsLaunch{}, fmt.Errorf("%w: the staged manifest names no image for this box's platform", ErrStagedImage)
	}
	if !strings.EqualFold(art.SHA256, img.Digest) {
		return RootfsLaunch{}, fmt.Errorf("%w: the staged manifest names digest %s, the image is %s", ErrStagedImage, art.SHA256, img.Digest)
	}
	launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: host, Version: img.Version, Digest: strings.ToLower(img.Digest), JIT: m.JIT}
	declared := func(name string) (release.Process, error) {
		p, ok := m.Processes[name]
		if !ok {
			return p, fmt.Errorf("%w: "+rootfsUndeclaredText, ErrStagedImage, name)
		}
		if len(p.Command) == 0 || p.Command[0] == "" {
			return p, fmt.Errorf("%w: the %s process declares no command", ErrStagedImage, name)
		}
		return p, nil
	}
	fill := func(name string, p release.Process) {
		launch.Process = name
		launch.Argv = slices.Clone(p.Command)
		launch.Env = maps.Clone(p.Env)
		launch.WorkingDir = p.WorkingDir
	}
	switch role {
	case RoleRun:
		if img.Process == "" || img.Argv != nil {
			return RootfsLaunch{}, fmt.Errorf("%w: the run role is web, not %q", ErrStagedImage, img.Process)
		}
		// An undeclared process is named as such (RFS-2-C08) before the
		// role rule, so the agent's event line says what the release lacks.
		p, err := declared(img.Process)
		if err != nil {
			return RootfsLaunch{}, err
		}
		if img.Process != release.ProcessWeb {
			return RootfsLaunch{}, fmt.Errorf("%w: the run role is web, not %q", ErrStagedImage, img.Process)
		}
		fill(release.ProcessWeb, p)
	case RoleWorker:
		if !release.ValidWorkerName(img.Process) || img.Argv != nil {
			return RootfsLaunch{}, fmt.Errorf("%w: %q is not a worker name", ErrStagedImage, img.Process)
		}
		p, err := declared(img.Process)
		if err != nil {
			return RootfsLaunch{}, err
		}
		fill(img.Process, p)
	case RoleCmd, RoleTTY:
		switch {
		case img.Process != "" && len(img.Argv) > 0:
			return RootfsLaunch{}, fmt.Errorf("%w: a %s names a process or carries an argv, not both", ErrStagedImage, role)
		case img.Process != "":
			if img.Process == release.ProcessWeb {
				return RootfsLaunch{}, fmt.Errorf("%w: web is the run role's process, not a %s's", ErrStagedImage, role)
			}
			p, err := declared(img.Process)
			if err != nil {
				return RootfsLaunch{}, err
			}
			fill(img.Process, p)
		case len(img.Argv) > 0:
			web, err := declared(release.ProcessWeb)
			if err != nil {
				return RootfsLaunch{}, err
			}
			// An argv's launch is the cmd shape for a session too
			// (Process "cmd"): it names no declared process.
			launch.Process = string(RoleCmd)
			launch.Argv = slices.Clone(img.Argv)
			launch.Env = maps.Clone(web.Env)
			launch.WorkingDir = web.WorkingDir
		default:
			return RootfsLaunch{}, fmt.Errorf("%w: a %s names a process or carries an argv", ErrStagedImage, role)
		}
	default:
		return RootfsLaunch{}, fmt.Errorf("%w: role %s has no rootfs unit", ErrStagedImage, role)
	}
	return launch, nil
}

// ensureRootfsExe lays out <ExeRoot>/<key>/rootfs/<role>/, the three
// sources a rootfs unit binds: image (a link to the validated staged
// image), launch.json (root's resolved launch, 0644, written whole and
// renamed into place) and resolv.conf (a copy of the resolver file an
// instance sees). key is the host's instance ID (run, cmd), a GenKey or a
// WorkerKey. Only root writes under ExeRoot.
func (s *Server) ensureRootfsExe(key string, role Role, imagePath string, launch RootfsLaunch) error {
	if s.ExeRoot == "" {
		return errors.New("no exe root")
	}
	if key == "" || strings.ContainsAny(key, "/\x00") || key == "." || key == ".." {
		return fmt.Errorf("exe: %q is not a key", key)
	}
	if role != RoleRun && role != RoleWorker && !OneShot(role) {
		return fmt.Errorf("exe: role %s has no rootfs layout", role)
	}
	dir := RootfsExeDir(s.ExeRoot, key, role)
	for _, d := range []string{s.ExeRoot, filepath.Join(s.ExeRoot, key), filepath.Dir(dir), dir} {
		if err := os.Mkdir(d, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("exe: %s is not a directory", d)
		}
	}
	if err := replaceLink(filepath.Join(dir, RootfsExeImage), imagePath); err != nil {
		return err
	}
	raw, err := json.Marshal(launch)
	if err != nil {
		return err
	}
	if err := writeFileExcl(filepath.Join(dir, RootfsExeLaunch), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	resolv, err := os.ReadFile(s.resolverFile())
	if err != nil {
		return fmt.Errorf("resolv.conf: %w", err)
	}
	return writeFileExcl(filepath.Join(dir, RootfsExeResolv), resolv, 0o644)
}

// writeFileExcl writes data to a fresh temp file beside path (O_EXCL, so a
// link planted there is never followed) and renames it into place.
func writeFileExcl(path string, data []byte, mode os.FileMode) error {
	// A unique temp name (O_EXCL under the hood), so two starts of one unit
	// overlapping on the same layout never write through each other's file.
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// removeRootfsExe removes one role's rootfs layout under key.
func (s *Server) removeRootfsExe(key string, role Role) {
	if s.ExeRoot == "" || key == "" || strings.ContainsAny(key, "/\x00") || key == "." || key == ".." {
		return
	}
	_ = os.RemoveAll(RootfsExeDir(s.ExeRoot, key, role))
}

// removeWorkerFiles removes a worker unit's drop-in directory (its own
// drop-in and any jit one) and its exe directory, by the unit's name as
// systemd reports it, as removeRootfsGenFiles does for a rootfs
// generation. removed reports whether anything was there to remove.
func (s *Server) removeWorkerFiles(unit string) (removed bool, err error) {
	esc, name, ok := ParseWorkerUnitName(unit)
	if !ok {
		return false, nil
	}
	removed = s.removeJITDropIn(unit)
	var errs []error
	if s.DropInDir != "" {
		took, err := removeTree(filepath.Join(s.DropInDir, unit+".d"))
		removed, errs = removed || took, append(errs, err)
	}
	iid, ok := Unescape(esc)
	if !ok || !validInstanceIDPart(iid) {
		return removed, errors.Join(errs...)
	}
	if s.ExeRoot != "" {
		took, err := removeTree(filepath.Join(s.ExeRoot, WorkerKeyOf(iid, name)))
		removed, errs = removed || took, append(errs, err)
	}
	return removed, errors.Join(errs...)
}

// removeRootfsFiles removes what a stopped rootfs unit leaves, by its kind:
// a generation's or a worker's files, a cmd's or a tty session's layout
// (its own role's only), and in every case the unit's jit drop-in. The run unit's standing layout stays, as the
// binary host's exe layout does.
func (s *Server) removeRootfsFiles(unit string) {
	switch {
	case strings.HasPrefix(unit, UnitPrefixRootfsGen):
		_, _ = s.removeRootfsGenFiles(unit)
	case strings.HasPrefix(unit, UnitPrefixRootfsWorker):
		_, _ = s.removeWorkerFiles(unit)
	case strings.HasPrefix(unit, UnitPrefixRootfsCmd), strings.HasPrefix(unit, UnitPrefixRootfsTTY):
		s.removeJITDropIn(unit)
		if role, esc, ok := ParseUnitName(unit); ok && OneShot(role) {
			if iid, ok := Unescape(esc); ok {
				s.removeRootfsExe(iid, role)
			}
		}
	case strings.HasPrefix(unit, UnitPrefixRootfs):
		s.removeJITDropIn(unit)
	}
}

// RootfsGenDropIn is GenDropIn for a rootfs generation: the same header and
// memory lines, with the image and root's two files in place of the app
// and live binds (rootfs apps plan 2). The tier is this start's, every
// time, so a size set later applies at the next start.
func RootfsGenDropIn(host string, n uint64, tier cgroup.Limit) string {
	return genDropInHeader(host) + rootfsExeLines(GenKey(host, n), RoleRun) +
		"StandardOutput=file:" + GenLogSocket(host, n) + "\n" + tierLines(tier)
}

// WorkerDropIn is the per-start drop-in of a rootfs worker: exactly one
// Slice= line (the per-host slice), the instance's own two directories,
// the image and root's two files, and the worker's log socket. No memory
// lines: a worker shares the host slice's tier (spec §5.4), which is why
// the tier it is handed is not written.
func WorkerDropIn(host, name string, _ cgroup.Limit) string {
	return "# Written by carlos instance-control for one rootfs worker; removed when it stops (rootfs apps plan 2).\n" +
		"[Service]\n" + hostMountLines(host) + rootfsExeLines(WorkerKey(host, name), RoleWorker) +
		"StandardOutput=file:" + WorkerLogSocket(host, name) + "\n"
}

// rootfsExeLines are the RootImage= and BindReadOnlyPaths= lines of a
// rootfs drop-in for the layout under <exe root>/<key>/rootfs/<role>/.
func rootfsExeLines(key string, role Role) string {
	dir := exeRoot + key + "/" + RootfsExeDirName + "/" + string(role) + "/"
	return "RootImage=" + rootfsRootImage(key, role) + "\n" +
		"BindReadOnlyPaths=" + dir + RootfsExeLaunch + ":" + RootfsLaunchPath + " " + dir + RootfsExeResolv + ":/etc/resolv.conf\n"
}

// rootfsRootImage is the RootImage= a rootfs drop-in names.
func rootfsRootImage(key string, role Role) string {
	return exeRoot + key + "/" + RootfsExeDirName + "/" + string(role) + "/" + RootfsExeImage
}

// rootfsView is genView for a rootfs gen or worker unit: one show of the
// unit and the slice its drop-in names, which the caller gives: the copy's,
// or a capped worker's own (process sizes, spec §6.3). applied reports
// whether systemd's view of the
// unit is the drop-in just written: its slice, its RootImage (a gen or
// worker template has none without the drop-in, Task 4's carry, so a
// start on a stale view would mount nothing), no reload pending, and for a
// gen (withTier) the tier's memory lines. tierSet reports whether the
// slice already carries every value setTier would give it. Any failure to
// answer is a no to both.
func (s *Server) rootfsView(ctx context.Context, slice, unit, image string, tier cgroup.Limit, withTier bool) (got string, applied, tierSet bool) {
	out, err := s.Systemctl(ctx, "show", "-p", strings.TrimPrefix(rootfsViewShow, "show -p "), unit, slice)
	if err != nil {
		return "", false, false
	}
	blocks := strings.SplitN(strings.TrimLeft(out, "\n"), "\n\n", 2)
	m := parseShow(blocks[0])
	applied = m["Slice"] == slice && m["RootImage"] == image && m["NeedDaemonReload"] == "no"
	if withTier {
		max := strconv.FormatInt(tier.MemoryMax, 10)
		applied = applied && m["MemoryMax"] == max && m["MemorySwapMax"] == max && m["MemoryHigh"] == strconv.FormatInt(cgroup.HighOf(tier.MemoryMax), 10)
	}
	if len(blocks) == 2 {
		tierSet = sliceAtTier(parseShow(blocks[1]), tier)
	}
	return m["Slice"], applied, tierSet
}

// writeJITDropIn writes the unit's jit drop-in when jit and removes it
// otherwise, reporting whether the file's presence or bytes changed. A
// removal counts as owed (removeJITDropIn), so a reload that then fails
// leaves the next start a reload all the same.
func (s *Server) writeJITDropIn(unit string, jit bool) (changed bool, err error) {
	if !jit {
		return s.removeJITDropIn(unit), nil
	}
	return s.writeDropInIfChanged(unit, JITDropInName, JITDropIn)
}

// removeJITDropIn removes the unit's jit drop-in (stop, sweep, cleanCmdExe,
// the mismatch path), never the directory a gen or worker drop-in shares.
// It does not daemon-reload, but a removal that deleted a file marks a
// reload owed, so the next rootfs start of ANY unit reloads before it
// starts: systemd may still hold the unit loaded with
// MemoryDenyWriteExecute=no (systemd.unit(5): a loaded unit's
// configuration changes only on reload). It reports whether it deleted.
func (s *Server) removeJITDropIn(unit string) (removed bool) {
	if s.DropInDir == "" || unit == "" {
		return false
	}
	end := s.beginJITRemoval(unit)
	defer func() { end(removed) }()
	err := os.Remove(filepath.Join(s.DropInDir, unit+".d", JITDropInName))
	s.jitRemoved(unit)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logf("instance-control: %s: jit drop-in: %v", unit, err)
		}
		return false
	}
	return true
}

// markJITReloadOwed records that systemd may hold a unit loaded with a jit
// setting its files no longer say.
func (s *Server) markJITReloadOwed() {
	s.mu.Lock()
	s.jitRemovals++
	s.mu.Unlock()
}

// beginJITRemoval publishes a jit drop-in removal BEFORE its file goes, so
// the removal and the reload it owes are one step to every decision that
// can skip a reload (jitReloadOwed: a start's gate, restartGate's
// absent-file shortcut, a rootfs start; Astra branch review R3 P1-1).
// Until end runs, the removal in progress owes a reload: a decision that
// sees the file gone always sees the debt too. end records the outcome:
// removed marks the reload owed (markJITReloadOwed) and a removal that
// deleted nothing owes nothing more, so a start with no drop-in costs no
// reload. A reload that begins while the removal is in progress does not
// pay its debt: the removal is counted only at end, after the snapshot
// that reload took (jitDaemonReload). end must run on every path.
func (s *Server) beginJITRemoval(unit string) (end func(removed bool)) {
	s.mu.Lock()
	s.jitRemovalsPending++
	s.mu.Unlock()
	return func(removed bool) {
		s.mu.Lock()
		s.jitRemovalsPending--
		if removed {
			s.jitRemovals++
		}
		s.mu.Unlock()
	}
}

// jitRemoved runs as soon as a jit drop-in removal of unit has been
// attempted, whatever its outcome: the test seam jitRemovalHook.
func (s *Server) jitRemoved(unit string) {
	if s.jitRemovalHook != nil {
		s.jitRemovalHook(unit)
	}
}

// jitReloadOwed reports whether the next rootfs start must daemon-reload
// first: this service has never reloaded (a restarted service cannot know
// what systemd has loaded), a removal has landed since the last
// successful reload began, or a removal is in progress (beginJITRemoval).
func (s *Server) jitReloadOwed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.jitReloadedOnce || s.jitRemovals != s.jitReloadedThrough || s.jitRemovalsPending > 0
}

// jitDaemonReload reloads systemd and, on success, records the removals
// the reload began after as reloaded. A removal that lands during the
// reload stays owed.
func (s *Server) jitDaemonReload(ctx context.Context) error {
	s.mu.Lock()
	snap := s.jitRemovals
	s.mu.Unlock()
	if out, err := s.Systemctl(ctx, "daemon-reload"); err != nil {
		return errors.New("daemon-reload: " + strings.TrimSpace(out+" "+err.Error()))
	}
	s.mu.Lock()
	s.jitReloadedThrough, s.jitReloadedOnce = snap, true
	s.mu.Unlock()
	return nil
}

// rootfsUnitOf is the rootfs unit a parsed request names: the worker's,
// the generation's, or the run, cmd or tty template's. "" for any other
// role.
func rootfsUnitOf(req request) string {
	switch {
	case req.role == RoleWorker:
		if req.worker == "" {
			return ""
		}
		return WorkerUnitName(req.host, req.worker)
	case req.role == RoleRun && req.gen != 0:
		return RootfsGenUnitName(req.host, req.gen)
	case req.role == RoleRun, OneShot(req.role):
		return RootfsUnitName(req.role, req.host)
	}
	return ""
}

// rootfsPreflight is what every rootfs launch checks before it lays
// anything out, in this order: the service has a registry view (403), the
// box has passed both probes on this boot (503, RFS-2-C02 with the first
// failing check), and root vouches for the image and resolves the launch
// (403, validateStagedImage). It reports whether it answered.
func (s *Server) rootfsPreflight(w http.ResponseWriter, host string, role Role, unit string, img StagedImage) (RootfsLaunch, bool) {
	if s.HostRuntime == nil {
		http.Error(w, "not starting "+unit+": "+ErrStagedImage.Error()+": this service has no registry view", http.StatusForbidden)
		return RootfsLaunch{}, true
	}
	if rep, ok := s.ReadyRootfs(); !ok {
		// The first check that is not ok: a failing one, or the unverified
		// line a service with no probe image reports.
		check := "not yet run"
		for _, l := range rep.Lines {
			if l.Verdict != "ok" {
				check = l.Check
				break
			}
		}
		http.Error(w, "not starting "+unit+": "+fmt.Sprintf(rootfsProbeNotPassedText, check), http.StatusServiceUnavailable)
		return RootfsLaunch{}, true
	}
	launch, err := s.validateStagedImage(host, role, img)
	if err != nil {
		s.logf("instance-control: %s: not starting %s: %v", host, unit, err)
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusForbidden)
		return RootfsLaunch{}, true
	}
	return launch, false
}

// startRootfs is /start with runtime=rootfs: the run unit (gen 0), a
// generation, or a worker, from a staged image root vouches for. The
// order is the brief's: the registry view, the probes, root's validation,
// the disk and the exe layout, the drop-ins and at most one reload (only
// when a view does not apply, a jit file changed, or a reload is owed:
// never on an ordinary start, wake latency 1 and 2c), the tier, the start,
// and the post-start check of the unit's placement and its
// MemoryDenyWriteExecute.
//
// A worker with a process size (worker_memory_max; spec §6.3) starts in
// its own slice. Under the unit's lock and then the copy's egress lock,
// and before anything is laid out, that slice is found empty, given its
// size, and given the copy's egress allow, which must read back
// (prepareWorkerSlice); a refusal there never reaches systemctl start. Its
// drop-in names the worker slice, its view and its placement are checked
// against it, and the copy's slice's tier is not written.
func (s *Server) startRootfs(w http.ResponseWriter, r *http.Request, req request) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		http.Error(w, execsandbox.ErrRootfs.Error(), 503)
		return
	}
	ctx := r.Context()
	if req.role != RoleRun && req.role != RoleWorker {
		http.Error(w, "role "+string(req.role)+" has no rootfs launch; the rootfs launch roles are run and worker", http.StatusBadRequest)
		return
	}
	if req.role == RoleWorker && req.image.Process != req.worker {
		http.Error(w, fmt.Sprintf("worker %s names process %q; a worker runs its own process", req.worker, req.image.Process), http.StatusBadRequest)
		return
	}
	unit := rootfsUnitOf(req)
	if s.DropInDir == "" || s.ExeRoot == "" {
		http.Error(w, "not starting "+unit+": rootfs units are not configured on this service", http.StatusNotImplemented)
		return
	}
	// The exe key, and the files of a start that fails: files is the raw
	// removal, which runs only through removeRootfsUnitFiles's proof
	// (task 11 fix E2), so an older invocation of a reused unit (a worker,
	// the run unit) that still runs keeps them.
	var key string
	var files func()
	perStart := req.role == RoleWorker || req.gen != 0
	switch {
	case req.role == RoleWorker:
		key = WorkerKey(req.host, req.worker)
		files = func() { _, _ = s.removeWorkerFiles(unit) }
	case req.gen != 0:
		key = GenKey(req.host, req.gen)
		files = func() { _, _ = s.removeRootfsGenFiles(unit) }
	default:
		key = provision.InstanceID(req.host)
		files = func() {
			s.removeJITDropIn(unit)
			s.removeRootfsExe(key, RoleRun)
		}
	}
	if req.role == RoleRun && req.gen == 0 {
		// The host's run unit: an attempt a /stop of this host can cancel
		// and join (legacystart.go, #292), as for the binary run unit.
		attempt, finish, err := s.beginLegacyStart(ctx, req.host, requestSeq(ctx))
		if err != nil {
			http.Error(w, "start: "+err.Error(), http.StatusConflict)
			return
		}
		defer finish()
		ctx = attempt
	}
	launch, answered := s.rootfsPreflight(w, req.host, req.role, unit, req.image)
	if answered {
		return
	}
	// The unit's lock (task 11 fix E6), from the layout through systemctl
	// start and this start's own cleanup: a removal of the unit meanwhile
	// refuses, and a second start of the same name waits its turn, or
	// gives up before any layout when its request ends first (fix L3).
	hold, err := s.holdRootfsUnit(ctx, unit)
	if err != nil {
		http.Error(w, "start: "+err.Error(), http.StatusConflict)
		return
	}
	defer hold.release()
	// remove is the full proof, for a unit this request started (abandon,
	// the misplaced end with the group the post-start show named);
	// removeOnce looks once without waiting, for a start that failed before
	// systemctl start (task 11 fix W1): this request never started the
	// unit, so an older invocation still running keeps its files at once
	// rather than holding the request past a cancelling /stop's join.
	remove := func(extra ...string) error {
		return s.removeRootfsUnitFiles(ctx, hold, req.host, unit, files, extra...)
	}
	removeOnce := func() { _ = s.removeRootfsUnitFilesOnce(ctx, hold, req.host, unit, files) }
	// The slice the unit's drop-in names and its placement is checked
	// against: the copy's, or for a worker with a process size its own
	// (spec §6.3), which is made ready first, under the copy's lock.
	slice := SliceName(req.host)
	capped := req.role == RoleWorker && req.workerTier != (cgroup.Limit{})
	if capped {
		slice = WorkerSliceName(req.host, req.worker)
		// Held through systemctl start and the placement check, which are
		// short for these Type=simple units: the sweep and every other
		// start path of the copy wait behind it.
		defer s.Egress.LockCopy(req.host)()
		if status, msg := s.prepareWorkerSlice(ctx, req.host, req.worker, req.workerTier); status != 0 {
			// Nothing of this start is laid out yet.
			s.logf("instance-control: %s: not starting %s: %s", req.host, unit, msg)
			http.Error(w, "not starting "+unit+": "+msg, status)
			return
		}
	} else if req.role == RoleWorker && s.workerSliceResidue(req.host, req.worker) {
		// The setting was cleared and the worker's old slice is still
		// there (spec §6.6): it is reverted and stopped, proven empty,
		// before anything of this start is laid out. One that still holds
		// something is a stray, and the start is refused as a capped one
		// is. This start does not hold the copy's lock.
		if err := s.revertWorkerSlice(ctx, hold, req.host, req.worker); err != nil {
			status := http.StatusBadGateway
			if errors.Is(err, errWorkerSliceNotEmpty) {
				status = http.StatusConflict
			}
			msg := fmt.Sprintf("its previous slice: %v", err) // PZ-R5
			s.logf("instance-control: %s: not starting %s: %s", req.host, unit, msg)
			http.Error(w, "not starting "+unit+": "+msg, status)
			return
		}
	}
	began := time.Now()
	if s.refuseStart(w, req.host, unit, func() error {
		err := s.ensureRootfsExe(key, req.role, req.image.Path, launch)
		if err != nil {
			removeOnce()
		}
		return err
	}) {
		return
	}
	// Every fail is before systemctl start.
	fail := func(status int, msg string) {
		removeOnce()
		http.Error(w, msg, status)
	}
	// The drop-ins. A gen's name is never reused, so its drop-in is written
	// every time; a worker's is, so its drop-in is written only when the
	// bytes differ (rewriting moves the mtime and systemd then reports
	// NeedDaemonReload for a loaded unit). The jit drop-in is written or
	// removed for every role.
	var image string
	withTier := false
	switch {
	case req.role == RoleWorker:
		dropIn := WorkerDropIn(req.host, req.worker, req.tier)
		if capped {
			dropIn = CappedWorkerDropIn(req.host, req.worker)
		}
		if _, err := s.writeDropInIfChanged(unit, DropInName, dropIn); err != nil {
			fail(http.StatusBadGateway, "drop-in: "+err.Error())
			return
		}
		image = rootfsRootImage(key, RoleWorker)
	case req.gen != 0:
		if err := s.writeDropIn(unit, DropInName, RootfsGenDropIn(req.host, req.gen, req.tier)); err != nil {
			fail(http.StatusBadGateway, "drop-in: "+err.Error())
			return
		}
		image, withTier = rootfsRootImage(key, RoleRun), true
	}
	changed, err := s.writeJITDropIn(unit, launch.JIT)
	if err != nil {
		fail(http.StatusBadGateway, "jit drop-in: "+err.Error())
		return
	}
	applied, tierSet := true, false
	if perStart {
		_, applied, tierSet = s.rootfsView(ctx, slice, unit, image, req.tier, withTier)
	}
	reload := "skipped"
	if !applied || changed || s.jitReloadOwed() {
		reloadAt := time.Now()
		if err := s.jitDaemonReload(ctx); err != nil {
			fail(http.StatusBadGateway, err.Error())
			return
		}
		if perStart {
			var got string
			if got, applied, tierSet = s.rootfsView(ctx, slice, unit, image, req.tier, withTier); !applied {
				fail(http.StatusBadGateway, "not starting "+unit+": its drop-in did not apply (slice "+strconv.Quote(got)+")")
				return
			}
		}
		reload = time.Since(reloadAt).Round(time.Millisecond).String()
	}
	// The tier (Astra R1 finding 5): a gen-0 run start sets the host
	// slice's tier, as a cold instance's start does. A generation or a
	// worker leaves a populated slice alone, as startGen does: it may carry
	// the swap's raised limit for two generations. A capped worker never
	// writes the copy's slice's tier (spec §6.3): it is not in that slice,
	// and its own slice's size was set above.
	if req.role == RoleRun && req.gen == 0 || !capped && !s.slicePopulated(req.host) && !tierSet {
		if err := s.setTier(ctx, req.host, req.tier); err != nil {
			fail(http.StatusBadGateway, "set-property: "+err.Error())
			return
		}
	}
	// #328: s.Egress.Assert(ctx, host) here (egress checked before the unit starts)
	if err := ctx.Err(); err != nil {
		fail(http.StatusConflict, "start: cancelled before it was submitted: "+err.Error())
		return
	}
	startAt := time.Now()
	if out, err := s.Systemctl(ctx, "start", unit); err != nil {
		msg := rootfsStartFailure(unit, out, err)
		if perStart {
			s.abandonUnit(ctx, w, req.host, unit, msg, remove)
			return
		}
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	inv, ok := s.rootfsPlaced(ctx, w, req.host, slice, unit, launch.JIT, perStart, remove)
	if !ok {
		return
	}
	resp := StartResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: inv}
	if capped {
		resp.Slice = slice
		// PZ-R6
		s.logf("instance-control: %s: started %s from %s in its own slice %s memory.max=%d (prepared in %s, reload %s, start %s)", req.host, unit, launch.Version, slice, req.workerTier.MemoryMax,
			startAt.Sub(began).Round(time.Millisecond), reload, time.Since(startAt).Round(time.Millisecond))
	} else {
		s.logf("instance-control: %s: started %s from %s memory.max=%d (prepared in %s, reload %s, start %s)", req.host, unit, launch.Version, req.tier.MemoryMax,
			startAt.Sub(began).Round(time.Millisecond), reload, time.Since(startAt).Round(time.Millisecond))
	}
	writeJSON(w, http.StatusOK, resp)
}

// rootfsStartFailure is the 502 text of a failed systemctl start: when
// systemd names a path the image lacks, RFS-2-C10 with that path, so the
// agent's event line says which mount point to add; otherwise systemd's
// own output (a missing bind source under the exe root is the box's fault,
// not the image's, preflight 2.14).
func rootfsStartFailure(unit, out string, err error) string {
	if p, ok := rootfsMountFailure(out); ok {
		return "not starting " + unit + ": " + fmt.Sprintf(rootfsMissingPathText, p)
	}
	return "start: " + strings.TrimSpace(out+" "+err.Error())
}

// rootfsMountFailure finds, in systemctl's output, a path under systemd's
// image root that did not exist (the ENOENT of a mount point the image
// lacks), and answers the path inside the image. Any other path, and any
// other error, is not the image's.
func rootfsMountFailure(out string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "No such file or directory") {
			continue
		}
		i := strings.Index(line, systemdImageRoot+"/")
		if i < 0 {
			continue
		}
		rest := line[i+len(systemdImageRoot):]
		if j := strings.IndexByte(rest, ':'); j >= 0 {
			rest = rest[:j]
		}
		p := strings.TrimSpace(rest)
		if p == "" || p == "/" || path.Clean(p) != p {
			continue
		}
		return p, true
	}
	return "", false
}

// rootfsPlaced is the post-start check of every rootfs start (C5, C10): one
// show of the unit's invocation, slice, control group and
// MemoryDenyWriteExecute. The control group must be the unit's own under
// slice, which the caller gives: the copy's, or a capped worker's own
// (process sizes, spec §6.3; a unit that has already exited has none, so its
// configured Slice stands in); MemoryDenyWriteExecute must be no when the
// release declares jit and yes otherwise. On a mismatch the unit is
// stopped and proven gone (endMisplaced, through removeRootfsUnitFiles), a
// reload marked owed (the loaded configuration was stale even when no file
// was there), its files taken through the start's proof call (remove:
// removeRootfsUnitFiles under the start's hold, the raw removal inside it,
// given the group the show named as its extra), and the request answered
// 502 naming the property. A stop that cannot be proven keeps the files and
// says so: a generation or worker (perStart) answers statusGenUnproven, as
// abandonGen does, so the client knows the unit may live. ok is false when
// it answered.
func (s *Server) rootfsPlaced(ctx context.Context, w http.ResponseWriter, host, slice, unit string, jit, perStart bool, remove func(extra ...string) error) (inv string, ok bool) {
	var m map[string]string
	end := func(msg string) (string, bool) {
		if err := s.endMisplaced(ctx, unit, m["ControlGroup"], remove); err != nil {
			s.logf("instance-control: %s: %s; termination unproven, files kept: %v", host, msg, err)
			status := http.StatusBadGateway
			if perStart {
				status = statusGenUnproven
			}
			http.Error(w, msg+"; termination unproven: "+err.Error(), status)
			return "", false
		}
		s.logf("instance-control: %s: %s", host, msg)
		http.Error(w, msg, http.StatusBadGateway)
		return "", false
	}
	out, err := s.Systemctl(ctx, "show", "-p", strings.TrimPrefix(rootfsPostStartShow, "show -p "), unit)
	if err != nil {
		return end("show: " + err.Error())
	}
	m = parseShow(out)
	own := "/" + parentSlices + "/" + slice + "/" + unit
	if cg := m["ControlGroup"]; cg != "" && cg != own || cg == "" && m["Slice"] != slice {
		return end("not serving " + unit + ": its control group is " + strconv.Quote(cg) + " in slice " + strconv.Quote(m["Slice"]) + ", not " + own)
	}
	if err := checkMDWE(unit, m["MemoryDenyWriteExecute"], jit); err != nil {
		return end(err.Error())
	}
	return m["InvocationID"], true
}

// endMisplaced stops a started unit the post-start check refused, on a
// context the client's hang-up cannot cancel, and removes its files only
// through the start's proof call (remove: removeRootfsUnitFiles under the
// start's hold, whose raw removal takes the jit drop-in too), with the
// control group the post-start show reported as one more group to find
// empty. An invalid reported path, or a stop that cannot be proven, keeps
// every file. The reload is marked owed either way. nil is the proof.
func (s *Server) endMisplaced(ctx context.Context, unit, cg string, remove func(extra ...string) error) error {
	s.markJITReloadOwed()
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
	defer cancel()
	if out, err := s.Systemctl(dctx, "stop", unit); err != nil {
		return errors.New("stop: " + strings.TrimSpace(out+" "+err.Error()))
	}
	return remove(cg)
}

// removeRootfsUnitFiles is the one way root removes a rootfs unit's files
// (its layout, launch file, drop-ins and links; task 11 fix E2): files
// runs only once rootfsUnitProven holds, on budgets the client's hang-up
// cannot cancel, and only under the unit's lock, which hold must be (task
// 11 fix E6; a start passes its own, a removal takes one with
// tryHoldRootfsUnit). Otherwise every file stays, for the sweep, and the
// refusal is returned.
//
// The proof's slice is the copy's. A worker unit may run in a slice of its
// own instead (process sizes, spec §6.3), so its group there is one more
// group to find empty (workerUnitGroups), whatever the setting says now
// (spec §6.5): the kernel half of a worker's proof never rests on the
// copy-slice path alone, which is absent for a capped worker.
func (s *Server) removeRootfsUnitFiles(ctx context.Context, hold *rootfsUnitHold, host, unit string, files func(), extra ...string) error {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl+s.waitBudget())
	defer cancel()
	wctx, wcancel := context.WithTimeout(qctx, s.waitBudget())
	defer wcancel()
	return s.removeRootfsUnitFilesWith(qctx, wctx, hold, SliceName(host), unit, 50*time.Millisecond, files, append(workerUnitGroups(unit), extra...)...)
}

// removeRootfsUnitFilesOnce is removeRootfsUnitFiles with a single look
// and no wait (the leftover sweep's shape): for a start that failed before
// it asked systemd to start the unit (task 11 fix W1). Its callers are
// the two start paths, before their systemctl start; the guard
// (rootfs_removal_guard_test.go) holds them to that. A worker unit's group
// in its own slice is looked at too, as removeRootfsUnitFiles does.
func (s *Server) removeRootfsUnitFilesOnce(ctx context.Context, hold *rootfsUnitHold, host, unit string, files func(), extra ...string) error {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
	defer cancel()
	wctx, wcancel := context.WithTimeout(qctx, time.Millisecond)
	defer wcancel()
	return s.removeRootfsUnitFilesWith(qctx, wctx, hold, SliceName(host), unit, time.Millisecond, files, append(workerUnitGroups(unit), extra...)...)
}

// removeRootfsUnitFilesWith is removeRootfsUnitFiles with its contexts,
// slice and poll given: the sweeps call it with the slice a unit name
// gives and, for the leftover sweep, a single look. Nothing is removed
// without the unit's hold. Every caller passes a worker unit's group in
// its own slice in extra (workerUnitGroups; spec §6.5).
func (s *Server) removeRootfsUnitFilesWith(query, wait context.Context, hold *rootfsUnitHold, slice, unit string, every time.Duration, files func(), extra ...string) error {
	if !s.holdsRootfsUnit(hold, unit) {
		err := errRootfsUnitNotHeld(unit)
		s.logf("instance-control: %s: files kept: %v", unit, err)
		return err
	}
	if err := s.rootfsUnitProven(query, wait, slice, unit, every, extra...); err != nil {
		s.logf("instance-control: %s: termination unproven, files kept: %v", unit, err)
		return err
	}
	if s.rootfsProvenHook != nil {
		s.rootfsProvenHook(unit)
	}
	files()
	return nil
}

// rootfsUnitProven is the proof that nothing of a rootfs unit runs: systemd
// reports it inactive or failed; its cgroup under slice is absent or reads
// populated 0; the control group systemd reports for it now is "" (it has
// released the group) or a clean absolute path that is absent or empty
// (reportedGroupEmpty); and so is each group in extra that earlier
// evidence named (the post-start show), "" meaning that evidence had none.
// A query that fails, a path that is not a clean absolute cgroup path, or a
// populated group is no proof. Queries run on query, waits on wait.
func (s *Server) rootfsUnitProven(query, wait context.Context, slice, unit string, every time.Duration, extra ...string) error {
	last := ""
	for {
		out, err := s.Systemctl(query, "show", "-p", "ActiveState", "--value", unit)
		if err == nil {
			if last = strings.TrimSpace(out); last == "inactive" || last == "failed" {
				break
			}
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%s: ActiveState still %q", unit, last)
		case <-time.After(every):
		}
	}
	if err := waitCgroupFileEmpty(wait, filepath.Join(s.CgroupRoot, parentSlices, slice, unit, "cgroup.events"), unit, every); err != nil {
		return err
	}
	if err := s.reportedGroupEmpty(query, wait, unit, every); err != nil {
		return err
	}
	for _, cg := range extra {
		if cg == "" {
			continue
		}
		if !path.IsAbs(cg) || path.Clean(cg) != cg {
			return fmt.Errorf("%s: control group %q is not a cgroup path", unit, cg)
		}
		if err := waitCgroupFileEmpty(wait, filepath.Join(s.CgroupRoot, cg, "cgroup.events"), unit, every); err != nil {
			return err
		}
	}
	return nil
}

// reportedGroupEmpty is the half of a rootfs unit's proof that the host
// slice's path cannot give: the control group systemd still reports for
// the unit, if any, is absent or empty. show runs on ctx and the wait on
// wait, so a caller can give the wait a single look. An answer that is not
// a clean absolute cgroup path is no proof.
func (s *Server) reportedGroupEmpty(ctx, wait context.Context, unit string, every time.Duration) error {
	out, err := s.Systemctl(ctx, "show", "-p", "ControlGroup", "--value", unit)
	if err != nil {
		return fmt.Errorf("%s: control group: %v", unit, err)
	}
	cg := strings.TrimSpace(out)
	if cg == "" {
		return nil
	}
	if !path.IsAbs(cg) || path.Clean(cg) != cg {
		return fmt.Errorf("%s: control group %q is not a cgroup path", unit, cg)
	}
	return waitCgroupFileEmpty(wait, filepath.Join(s.CgroupRoot, cg, "cgroup.events"), unit, every)
}

// startRootfsCmd is handleOneShot's rootfs branch (run spec §5.4 for a
// rootfs row) for either one-shot role, cmd or tty, on that role's rootfs
// unit and layout: the role's per-host lock, the loaded-state refusal and
// reset-failed, the rootfs preflight for the role, the layout, the jit
// drop-in and its reload, the tier rule of a populated slice, start
// --no-block, the invocation poll, then the post-start check on the new
// invocation. The jit drop-in, its reload and the effective-property check
// are the same for both roles (R11).
func (s *Server) startRootfsCmd(w http.ResponseWriter, r *http.Request, req request, role Role) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		http.Error(w, execsandbox.ErrRootfs.Error(), 503)
		return
	}
	if !OneShot(role) {
		http.Error(w, "role "+string(role)+" is not a one-shot role", http.StatusInternalServerError)
		return
	}
	lock := s.oneShotLock(role, req.host)
	lock.Lock()
	defer lock.Unlock()
	ctx := r.Context()
	unit := RootfsUnitName(role, req.host)
	if s.DropInDir == "" || s.ExeRoot == "" {
		http.Error(w, "not starting "+unit+": rootfs units are not configured on this service", http.StatusNotImplemented)
		return
	}
	switch state := s.showValue(ctx, "ActiveState", unit); state {
	case "active", "activating", "deactivating", "reloading", "refreshing":
		http.Error(w, string(role)+": "+unit+" is "+state, http.StatusConflict)
		return
	case "failed":
		if out, err := s.Systemctl(ctx, "reset-failed", unit); err != nil {
			http.Error(w, "reset-failed: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
			return
		}
	}
	launch, answered := s.rootfsPreflight(w, req.host, role, unit, req.image)
	if answered {
		return
	}
	key := provision.InstanceID(req.host)
	files := func() {
		s.removeJITDropIn(unit)
		s.removeRootfsExe(key, role)
	}
	// The unit's lock (task 11 fix E6), as startRootfs holds it; the
	// role's per-host lock above already keeps two starts of the role
	// apart, and cleanCmdExe takes both in the same order.
	hold, err := s.holdRootfsUnit(ctx, unit)
	if err != nil {
		http.Error(w, string(role)+": "+err.Error(), http.StatusConflict)
		return
	}
	defer hold.release()
	// As startRootfs (task 11 fix W1): before systemctl start one look
	// (fail), after it the full proof (failAfter); remove is the proof call
	// the post-start check ends a misplaced unit with.
	remove := func(extra ...string) error {
		return s.removeRootfsUnitFiles(ctx, hold, req.host, unit, files, extra...)
	}
	removeOnce := func() { _ = s.removeRootfsUnitFilesOnce(ctx, hold, req.host, unit, files) }
	if s.refuseStart(w, req.host, unit, func() error {
		err := s.ensureRootfsExe(key, role, req.image.Path, launch)
		if err != nil {
			removeOnce()
		}
		return err
	}) {
		return
	}
	fail := func(status int, msg string) {
		removeOnce()
		http.Error(w, msg, status)
	}
	failAfter := func(status int, msg string) {
		if err := remove(); err != nil {
			msg += "; termination unproven, files kept: " + err.Error()
		}
		http.Error(w, msg, status)
	}
	changed, err := s.writeJITDropIn(unit, launch.JIT)
	if err != nil {
		fail(http.StatusBadGateway, "jit drop-in: "+err.Error())
		return
	}
	if changed || s.jitReloadOwed() {
		if err := s.jitDaemonReload(ctx); err != nil {
			fail(http.StatusBadGateway, err.Error())
			return
		}
	}
	// A command or session runs beside an awake instance, whose start set
	// the slice; a populated slice is left alone, as the binary branch
	// leaves it, so a session is inside the instance's slice and tier.
	if s.slicePopulated(req.host) {
		s.logf("instance-control: %s: slice populated, leaving its limit to the instance's owner", req.host)
	} else if err := s.setTier(ctx, req.host, req.tier); err != nil {
		fail(http.StatusBadGateway, "set-property: "+err.Error())
		return
	}
	// #328: s.Egress.Assert(ctx, host) here (egress checked before the unit starts)
	before := s.showValue(ctx, "InvocationID", unit)
	if out, err := s.Systemctl(ctx, "start", "--no-block", unit); err != nil {
		failAfter(http.StatusBadGateway, rootfsStartFailure(unit, out, err))
		return
	}
	deadline := time.Now().Add(s.cmdStartWait())
	for {
		if inv := s.showValue(ctx, "InvocationID", unit); inv != "" && inv != before {
			// A command or session is a one-shot unit: it stays in the
			// copy's slice whatever its workers' sizes (spec §6.3).
			if _, ok := s.rootfsPlaced(ctx, w, req.host, SliceName(req.host), unit, launch.JIT, false, remove); !ok {
				return
			}
			s.logf("instance-control: %s: started %s (%s) from %s memory.max=%d", req.host, unit, launch.Process, launch.Version, req.tier.MemoryMax)
			writeJSON(w, http.StatusOK, StartResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: inv})
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			s.stopUnit(dctx, unit)
			cancel()
			failAfter(http.StatusBadGateway, string(role)+": "+unit+" showed no new invocation")
			return
		}
		time.Sleep(s.cmdPoll())
	}
}

// stopRootfs is /stop with runtime=rootfs: the run unit (with the legacy
// start fence, as the binary run unit), a generation (kill=1 kills it
// outright), a worker, or the cmd or tty unit (kill=1 kills it outright
// too: the agent's kill at a lease's loss, Plan 6 Task 7a). A stopped
// unit's files go with it: a generation's or worker's drop-in directory
// and exe layout, a cmd's or session's layout, and in every case the
// unit's jit drop-in. Every role's go only once it is proven gone
// (removeRootfsUnitFiles); unproven, they stay for the sweep and the
// answer is statusGenUnproven for a generation, a worker or a kill, 502
// for the run, cmd or tty unit's plain stop. A proven worker that had a
// slice of its own has it reverted and stopped (revertStoppedWorkerSlice).
func (s *Server) stopRootfs(w http.ResponseWriter, r *http.Request, req request) {
	ctx := r.Context()
	unit := rootfsUnitOf(req)
	if unit == "" {
		http.Error(w, "role "+string(req.role)+" has no rootfs unit", http.StatusBadRequest)
		return
	}
	if req.role == RoleRun && req.gen == 0 {
		release, err := s.fenceLegacyStarts(ctx, req.host)
		defer release()
		if err != nil {
			_, _ = s.Systemctl(ctx, "stop", unit)
			s.stopRunFamiliesBestEffort(ctx, req.host)
			http.Error(w, "stop: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	// A kill's unproven answer is statusGenUnproven whatever the role, so
	// the agent types it (ErrGenUnproven) as it types a generation's.
	perStart := req.gen != 0 || req.role == RoleWorker || req.kill
	if req.kill {
		if err := s.killGen(ctx, req.host, unit); err != nil {
			s.logf("instance-control: %s: kill %s: termination unproven, files kept: %v", req.host, unit, err)
			http.Error(w, err.Error()+"; termination unproven", statusGenUnproven)
			return
		}
	} else if out, err := s.Systemctl(ctx, "stop", unit); err != nil {
		http.Error(w, "stop: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	// Every role's files go only once the unit is proven gone
	// (removeRootfsUnitFiles) and only under the unit's lock, which a start
	// in flight holds (task 11 fix E6); unproven, they stay for the sweep (a
	// generation's or worker's are what it finds them by), and the answer
	// says so: statusGenUnproven for a generation, a worker or a kill, 502
	// otherwise.
	var err error
	if OneShot(req.role) {
		err = s.cleanCmdExe(ctx, req.role, req.host, true)
	} else if hold, ok := s.tryHoldRootfsUnit(unit); !ok {
		err = errRootfsUnitInFlight(unit)
	} else {
		err = func() error {
			defer hold.release() // on every path, a panic's included (fix L1)
			if err := s.removeRootfsUnitFiles(ctx, hold, req.host, unit, func() {
				if req.gen != 0 {
					s.resetGenFailed(ctx, unit)
				}
				s.removeRootfsFiles(unit)
			}); err != nil {
				return err
			}
			// A proven worker's own slice, if it had one, goes with it
			// (spec §6.6), under the same hold.
			s.revertStoppedWorkerSlice(ctx, hold, unit)
			return nil
		}()
	}
	if err != nil {
		status := http.StatusBadGateway
		if perStart {
			status = statusGenUnproven
		}
		http.Error(w, "stop: "+unit+": termination unproven: "+err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setRootfsReport stores the rootfs probe's verdict.
func (s *Server) setRootfsReport(r ProbeReport) {
	s.mu.Lock()
	s.rootfsReport, s.rootfsProbed = r, true
	s.mu.Unlock()
}

// runRootfsProbe runs the rootfs probe after the binary one (RunProbe):
// it builds the probe image once per service start, lays out the probe's
// rootfs exe layout (the image link, root's launch for _probe and the box's
// own addresses, the sources carlos-instance-rootfs-probe.service binds),
// starts the unit (a oneshot: start returns once the probe has printed its
// report) and stores the report it left. The probe never gets the jit
// drop-in: it proves the default (R11). Whatever goes wrong is a failing
// line, so readiness is never the default.
func (s *Server) runRootfsProbe(ctx context.Context) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		s.setRootfsReport(sandboxReport(execsandbox.ErrRootfs))
		return
	}
	if err := s.sandboxAdmission(ctx); err != nil {
		s.setRootfsReport(sandboxReport(err))
		return
	}
	if s.DemoBox {
		s.setRootfsReport(ProbeReport{Lines: []VerdictLine{{Check: "demo", Verdict: "fail", Detail: "DEMO-POLICY"}}})
		return
	}
	if s.ProbeImage == nil {
		s.setRootfsReport(ProbeReport{Lines: []VerdictLine{{Check: "rootfs-probe", Verdict: "unverified", Detail: "no probe image on this service"}}})
		return
	}
	s.rootfsProbeMu.Lock()
	defer s.rootfsProbeMu.Unlock()
	fail := func(check string, err error) {
		s.logf("instance-control: rootfs probe: %s fail %v", check, err)
		s.setRootfsReport(ProbeReport{Lines: []VerdictLine{{Check: check, Verdict: "fail", Detail: err.Error()}}})
	}
	img := s.ProbeImageFile
	if img == "" {
		fail("probe-image", errors.New("no path for the probe image"))
		return
	}
	if !s.probeImageBuilt {
		if err := os.MkdirAll(filepath.Dir(img), 0o700); err != nil {
			fail("probe-image", err)
			return
		}
		if err := s.ProbeImage(img); err != nil {
			fail("probe-image", err)
			return
		}
		s.probeImageBuilt = true
	}
	digest, err := fileSHA256(img)
	if err != nil {
		// Gone or unreadable since it was built: build it again next run.
		s.probeImageBuilt = false
		fail("probe-image", err)
		return
	}
	launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: ProbeDirName, Process: "probe", Argv: []string{SystemBinary, "version"}, Version: "probe", Digest: digest}
	if err := s.ensureRootfsExe(ProbeDirName, RoleRun, img, launch); err != nil {
		fail("probe-exe", err)
		return
	}
	// The unit binds this file; without it the namespace cannot be set up,
	// so the unit is not started at all.
	if err := s.writeProbeBoxAddrs(RootfsExeDir(s.ExeRoot, ProbeDirName, RoleRun)); err != nil {
		fail("box-addrs", err)
		return
	}
	if out, err := s.Systemctl(ctx, "start", RootfsProbeUnit); err != nil {
		fail("rootfs-probe-unit", errors.New(strings.TrimSpace(out+" "+err.Error())))
		return
	}
	b, err := os.ReadFile(s.RootfsProbeOut)
	if err != nil {
		fail("rootfs-probe-output", err)
		return
	}
	var r ProbeReport
	if err := json.Unmarshal(b, &r); err != nil {
		fail("rootfs-probe-output", err)
		return
	}
	if len(r.Lines) == 0 {
		fail("rootfs-probe-output", errors.New("the report has no lines"))
		return
	}
	// The report is the probe image's only when it says so: without an
	// ok root-image line it is not ready, whatever its ready field says.
	if !slices.ContainsFunc(r.Lines, func(l VerdictLine) bool { return l.Check == "root-image" && l.Verdict == "ok" }) {
		r.Ready = false
		if !slices.ContainsFunc(r.Lines, func(l VerdictLine) bool { return l.Check == "root-image" }) {
			r.Lines = append(r.Lines, VerdictLine{Check: "root-image", Verdict: "fail", Detail: "the report has no root-image line"})
		}
	}
	for _, l := range r.Lines {
		if l.Verdict == "fail" {
			r.Ready = false
		}
		if l.Verdict != "ok" {
			s.logf("instance-control: rootfs probe: %s %s %s", l.Check, l.Verdict, l.Detail)
		}
	}
	s.setRootfsReport(r)
}

// fileSHA256 is the hex sha256 of the file at path.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadyRootfs is the rootfs verdict: the binary probe's report is ready
// (the box is nested-ready, and this process runs the installed binary),
// and the rootfs probe's is. The report is the rootfs one; when the binary
// probe is the reason, a synthetic nested line naming its first failing
// check is put first.
func (s *Server) ReadyRootfs() (ProbeReport, bool) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		return s.withSandboxState(sandboxReport(execsandbox.ErrRootfs)), false
	}
	binary, nested := s.Ready()
	s.mu.Lock()
	rep, probed := s.rootfsReport, s.rootfsProbed
	s.mu.Unlock()
	if !probed {
		rep = ProbeReport{Lines: []VerdictLine{{Check: "rootfs-probe", Verdict: "fail", Detail: "not yet run"}}}
	}
	// A copy: the stored report must not grow a line per call.
	out := ProbeReport{Ready: rep.Ready, Lines: append([]VerdictLine(nil), rep.Lines...)}
	if !nested {
		detail := "not ready"
		for _, l := range binary.Lines {
			if l.Verdict == "fail" {
				detail = l.Check + " " + l.Verdict + " " + l.Detail
				break
			}
		}
		out.Ready = false
		out.Lines = append([]VerdictLine{{Check: "nested", Verdict: "fail", Detail: strings.TrimSpace(detail)}}, out.Lines...)
	}
	return s.withSandboxState(out), out.Ready
}

// handleReadyRootfs is GET /ready/rootfs, handleReady's shape with the
// rootfs verdict.
func (s *Server) handleReadyRootfs(w http.ResponseWriter, r *http.Request) {
	if s.Build != "" {
		w.Header().Set(BuildHeader, s.Build)
	}
	rep, ready := s.ReadyRootfs()
	// The process sizes capability (spec §6.3), on every answer: what this
	// control service can do does not depend on the probes.
	rep.WorkerSlices = true
	if ready {
		writeJSON(w, http.StatusOK, rep)
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, rep)
}
