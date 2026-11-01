package pubclass

import (
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancekey"
)

// The per-host names the platform gives a host's files. They lived in
// internal/layout (plan.go, extras.go), which imports internal/activator,
// so the classifier could not sit there and be called from the activator.
// They are here, in a package that imports only name helpers, and layout
// builds its plans from them.

// SeedMarkerSuffix names the installation evidence beside a placed
// database: <db>.seed holds the seed's id (activator.SeedMarkerSuffix,
// written by ExecBackend.seededRestore in activator/seedplace.go).
const SeedMarkerSuffix = ".seed"

// FilesMarkerName is the files directory's generation marker
// (archive.MarkerName, hostfiles' marker).
const FilesMarkerName = ".files-gen"

// ShadowName is the activator's litestream shadow directory's file name for
// host, derived exactly as internal/lease/lease.go's newStore does for a
// database path whose base name is "<host>.db". That derivation is on an
// unexported helper in internal/lease, so it is repeated here rather than
// imported.
func ShadowName(host string) string {
	return ".activator-" + host + ".db-litestream"
}

// FileBases is the base name of every artifact the layout pass tracks for
// host (layout's artifactNames) that is a file or directory beside the
// database, keyed by artifact name. The base names are the same under both
// layouts. The socket is left out: it lives in the run directory and has a
// different name nested.
func FileBases(host string) map[string]string {
	db := host + ".db"
	return map[string]string{
		"db":                db,
		"db-wal":            db + "-wal",
		"db-shm":            db + "-shm",
		"env":               host + ".env",
		"sidecar-env":       host + "-sidecar.env",
		"config-env":        host + ".config.env",
		"litestream-shadow": ShadowName(host),
		"corrupt":           db + ".corrupt",
	}
}

// NestedPlatformNames is every name in a nested host's instance directory
// that is the platform's, not the app's: the FileBases names (the
// database, its WAL, SHM and quarantine, the own and sidecar env files,
// the rendered configuration, the activator's litestream shadow), the
// database's generation marker (<db>.gen), litestream's stock meta
// directory (<db>-litestream), the files generation marker (.files-gen),
// the instance-key adoption record, the seed marker a seeded database
// keeps beside it for its life (<db>.seed), and the unit launch
// descriptors written into the instance directory: launch.<role>.json for
// every instancectl role (instancectl.LaunchFileName; written by
// ExecBackend.writeLaunchFor in activator/prepare.go, and launch.run.json
// also by root's role launch in activator/rolelaunch_root_linux.go). A
// generation's descriptor, launch.gen.<n>.json (instancectl.
// GenLaunchFileName), has no fixed name: IsNestedPlatformName answers for
// it. Everything else in the directory is the app's: its files directory
// <host> and anything it keeps beside it.
func NestedPlatformNames(host string) map[string]bool {
	out := map[string]bool{}
	for _, base := range FileBases(host) {
		out[base] = true
	}
	db := host + ".db"
	out[db+".gen"] = true
	out[db+"-litestream"] = true
	out[db+SeedMarkerSuffix] = true
	out[FilesMarkerName] = true
	out[host+instancekey.AdoptionSuffix] = true
	for _, role := range []instancectl.Role{instancectl.RoleRun, instancectl.RoleSeed, instancectl.RoleSidecar, instancectl.RoleCmd, instancectl.RoleTTY} {
		out[instancectl.LaunchFileName(role)] = true
	}
	return out
}

// IsNestedPlatformName reports whether name, an entry of host's instance
// directory, is the platform's: one of NestedPlatformNames, or a
// generation's launch descriptor, exactly launch.gen.<n>.json with n a
// decimal number as instancectl.GenLaunchFileName writes it.
func IsNestedPlatformName(host, name string) bool {
	if NestedPlatformNames(host)[name] {
		return true
	}
	n, ok := strings.CutPrefix(name, "launch.gen.")
	if !ok {
		return false
	}
	n, ok = strings.CutSuffix(n, ".json")
	if !ok || n == "" {
		return false
	}
	gen, err := strconv.ParseUint(n, 10, 64)
	return err == nil && instancectl.GenLaunchFileName(gen) == name
}

// FixedSuffixes are the platform's per-host file shapes under the flat
// layout, X plus suffix, longest first so ".db.corrupt" is read before
// ".db" and ".config.env" before ".env".
var FixedSuffixes = []string{".db.corrupt", ".config.env", "-sidecar.env", ".db-wal", ".db-shm", ".db", ".env"}

// FixedShapeHost reads the host X out of a name that has one of the
// platform's fixed per-host shapes (X.db, X.env, X.config.env,
// X-sidecar.env, X.db-wal, X.db-shm, X.db.corrupt, .activator-X.*), and
// reports whether it has one. X must be a valid host shape with a dot in
// it (every host the platform serves has one; registry.db and
// litestream.env are the box's, not a host's); a name that is not
// host-shaped under any suffix is nobody's platform file.
func FixedShapeHost(name string) (string, bool) {
	hostLike := func(x string) bool { return strings.Contains(x, ".") && controlname.ValidHostShape(x) }
	if rest, ok := strings.CutPrefix(name, ".activator-"); ok {
		if x, ok := FixedShapeHost(rest); ok {
			return x, true
		}
		if i := strings.Index(rest, ".db-"); i > 0 && hostLike(rest[:i]) {
			return rest[:i], true
		}
		return "", false
	}
	for _, suffix := range FixedSuffixes {
		if x, ok := strings.CutSuffix(name, suffix); ok && x != "" {
			if hostLike(x) {
				return x, true
			}
			return "", false
		}
	}
	return "", false
}
