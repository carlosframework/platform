package instanceexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// DefaultImagePath is the PATH a bare command resolves along when root's
// launch sets none: Plan 1's ship default (rootfsimage.DefaultPath), so
// ship and box find the same file. TestDefaultImagePathIsShipsDefault
// pins the two equal.
const DefaultImagePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

var errRootfsLaunchRefused = errors.New("instance-exec: rootfs launch refused")

// rootLaunchOwned checks that root's launch file is root's: the file and
// its directory owned by uid 0 and not world-writable. A package var so
// tests, which cannot make root's files, can stand in for it; production
// never replaces it.
var rootLaunchOwned = realRootLaunchOwned

// refused wraps one rootfs refusal so every one of them is
// errRootfsLaunchRefused.
func refused(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errRootfsLaunchRefused, fmt.Sprintf(format, a...))
}

// execRootfsLaunch is the rootfs launch shape (rootfs apps design §5.2,
// C4). The launch comes in two halves. The TENANT half is the agent's
// launch file in the instance directory, which the instance can rewrite:
// it carries the environment and nothing else, so it may not name a
// command. The ROOT half is the control service's RootfsLaunch at
// rootLaunch (RootfsLaunchPath, bound read-only into the namespace), the
// command root resolved from the staged manifest: the only argv, working
// dir and PATH this function uses. The two must name the same host and
// process, and the host must be the unit's instance. It returns only on
// refusal; a successful launch exits with the tenant.
func execRootfsLaunch(dataDir, rootLaunch string, role instancectl.Role, inst string, execFn func(argv0 string, argv, env []string) error) error {
	iid, launchName, err := launchTarget(role, inst)
	if err != nil {
		return refused("%v", err)
	}
	raw, err := instancefs.ReadBeneath(filepath.Join(dataDir, "instances", iid), launchName)
	if err != nil {
		if errors.Is(err, instancefs.ErrSymlink) || errors.Is(err, instancefs.ErrEscapes) {
			return fmt.Errorf("%w: %w: %w", errRootfsLaunchRefused, errSymlinkOrEscape, err)
		}
		return refused("launch file: %v", err)
	}
	var tenant instancectl.Launch
	if err := json.Unmarshal(raw, &tenant); err != nil {
		return refused("launch file: %v", err)
	}
	if tenant.Schema != instancectl.LaunchSchemaRootfs {
		return refused("launch file schema %d is not %d", tenant.Schema, instancectl.LaunchSchemaRootfs)
	}
	if tenant.Runtime != registry.RuntimeRootfsV1 {
		return refused("launch file runtime %q is not %s", tenant.Runtime, registry.RuntimeRootfsV1)
	}
	if len(tenant.Argv) != 0 {
		return refused("launch file names a command; a rootfs command is root's launch file's alone")
	}
	if !provision.ValidHostShape(tenant.Host) {
		return refused("launch file host %q is not a host", tenant.Host)
	}
	if provision.InstanceID(tenant.Host) != iid {
		return refused("launch file host %q is not instance %s", tenant.Host, iid)
	}
	for _, kv := range tenant.Env {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			return refused("launch file env entry %q is not KEY=value", kv)
		}
	}

	if err := rootLaunchOwned(rootLaunch); err != nil {
		return refused("root launch file: %v", err)
	}
	rawRoot, err := os.ReadFile(rootLaunch)
	if err != nil {
		return refused("root launch file: %v", err)
	}
	var root instancectl.RootfsLaunch
	if err := json.Unmarshal(rawRoot, &root); err != nil {
		return refused("root launch file: %v", err)
	}
	if root.Schema != instancectl.RootfsLaunchSchema {
		return refused("root launch file schema %d is not %d", root.Schema, instancectl.RootfsLaunchSchema)
	}
	if root.Host != tenant.Host {
		return refused("root launch file host %q is not %q", root.Host, tenant.Host)
	}
	if root.Process != tenant.Process {
		return refused("root launch file process %q is not %q", root.Process, tenant.Process)
	}
	if len(root.Argv) == 0 {
		return refused("root launch file has no argv")
	}

	// The kernel resolves the working dir, symlinks included, and every
	// candidate below is built from it unchanged, so a slashed relative
	// command is found where this chdir lands (preflight 6.5). A working
	// dir that does not exist refuses the start (preflight 4.5).
	if root.WorkingDir != "" {
		if !strings.HasPrefix(root.WorkingDir, "/") {
			return refused("working_dir %q is not absolute", root.WorkingDir)
		}
		if err := os.Chdir(root.WorkingDir); err != nil {
			return refused("working_dir: %v", err)
		}
	}
	path, pathSet := root.Env["PATH"]
	argv0, err := ResolveRootfsCommand(root.Argv[0], path, pathSet, root.WorkingDir, os.Stat)
	if err != nil {
		return refused("%v", err)
	}
	return execFn(argv0, root.Argv, withDefaultHome(MergeRootfsEnv(root.Env, tenant.Env)))
}

// DefaultRootfsHome is the HOME a rootfs process gets when neither the
// image's config, the app nor the instance sets one. Docker and the OCI
// runtimes always give a process a HOME. Without one, Ruby's Dir.home asks
// getlogin_r, which answers ENODEV on a session's terminal because every
// instance template hides /dev/pts, so `carlos console` on a Rails app
// stopped at start (rootfs Plan 6 Task 15, dev). /tmp is writable by every
// process of the instance; the image itself is read-only.
const DefaultRootfsHome = "/tmp"

// withDefaultHome is env with HOME=DefaultRootfsHome appended when no
// entry names HOME. A HOME that is set, even to "", is kept.
func withDefaultHome(env []string) []string {
	for _, kv := range env {
		if strings.HasPrefix(kv, "HOME=") {
			return env
		}
	}
	return append(env, "HOME="+DefaultRootfsHome)
}

// ResolveRootfsCommand resolves argv0 inside the image by Plan 1's rule
// (rootfsimage's lookupCommand and absolute), so ship and box agree on
// the file. Each candidate is built by string concatenation and never
// cleaned: inside the namespace the kernel walks a candidate's raw
// components in order, so a ".." applies after the symlinks before it, a
// walk past a missing component is ENOENT, ".." at "/" stays at "/", and
// the walk is bounded (ELOOP). With dir = workDir ("" when unset):
//   - an absolute argv0 is the one candidate, as given;
//   - an argv0 with a slash is join(dir, argv0), never the unit's working
//     directory (the tenant's own, writable, data directory);
//   - a bare name is tried along each entry of path when pathSet (the
//     manifest's PATH, even when it is ""), else of DefaultImagePath; an
//     empty entry is ".", an absolute entry gives entry+"/"+argv0 and a
//     relative one join(dir, entry+"/"+argv0). Never the tenant's PATH.
//
// The first candidate stat reports as a regular file with an execute bit
// wins, returned exactly as built, so execve resolves the same string the
// same way. stat is os.Stat in production, where the image is "/".
func ResolveRootfsCommand(argv0, path string, pathSet bool, workDir string, stat func(string) (os.FileInfo, error)) (string, error) {
	if argv0 == "" {
		return "", errors.New("the command is empty")
	}
	var candidates []string
	switch {
	case strings.HasPrefix(argv0, "/"):
		candidates = []string{argv0}
	case strings.Contains(argv0, "/"):
		candidates = []string{rawJoin(workDir, argv0)}
	default:
		if !pathSet {
			path = DefaultImagePath
		}
		for _, entry := range strings.Split(path, ":") {
			if entry == "" {
				entry = "."
			}
			if strings.HasPrefix(entry, "/") {
				candidates = append(candidates, entry+"/"+argv0)
			} else {
				candidates = append(candidates, rawJoin(workDir, entry+"/"+argv0))
			}
		}
	}
	for _, c := range candidates {
		fi, err := stat(c)
		if err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return c, nil
		}
	}
	return "", fmt.Errorf("command %q is not an executable file in the image", argv0)
}

// rawJoin is p taken from dir by concatenation: "/"+p when dir is "" or
// "/", else dir+"/"+p. Never filepath.Join, which would clean a ".." the
// kernel must see.
func rawJoin(dir, p string) string {
	if dir == "" || dir == "/" {
		return "/" + p
	}
	return dir + "/" + p
}

// MergeRootfsEnv is the process environment: the manifest's env
// underneath, in key order, and the tenant launch's env on top, in its
// own order (the agent writes its own variables last). A key the tenant
// sets is the tenant's, at the tenant's place; one entry per key, the
// last value of a repeated key winning at its first place.
func MergeRootfsEnv(manifest map[string]string, tenant []string) []string {
	out := make([]string, 0, len(manifest)+len(tenant))
	at := make(map[string]int, len(manifest)+len(tenant))
	tenantSets := make(map[string]bool, len(tenant))
	for _, kv := range tenant {
		k, _, _ := strings.Cut(kv, "=")
		tenantSets[k] = true
	}
	keys := make([]string, 0, len(manifest))
	for k := range manifest {
		if !tenantSets[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		at[k] = len(out)
		out = append(out, k+"="+manifest[k])
	}
	for _, kv := range tenant {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := at[k]; ok {
			out[i] = kv
			continue
		}
		at[k] = len(out)
		out = append(out, kv)
	}
	return out
}
