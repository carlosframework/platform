package execsandbox

import "slices"

// The platform and directfs flags are written out so that a lock bump to a
// runsc release with other defaults cannot change them unseen (F7). Both are
// the defaults of the pinned release-20261102.0 (`runsc flags`: platform
// "systrap", directfs true). directfs stays true (Paul, 2026-11-29, gVisor
// flagship plan slice 3 step 1); the host units' measured capability set
// (hardening.go) assumes it.
const (
	RunscPlatform = "--platform=systrap"
	RunscDirectFS = "--directfs=true"
)

// RunscRoot is the --root flag of every runsc command for container id.
func RunscRoot(id string) string {
	if !ValidID(id) {
		return ""
	}
	return "--root=" + StateDir(id)
}

func RunscRunArgs(pin RunscPin, id string) ([]string, error) {
	runsc := RunscPath(pin)
	if runsc == "" || !ValidID(id) {
		return nil, ErrRunsc
	}
	return []string{runsc, RunscRoot(id), "--ignore-cgroups", "--network=none", "--host-uds=create", "--overlay2=none", RunscPlatform, RunscDirectFS, "run", "--bundle", BundleDir(id), id}, nil
}

// RunscGuestLog is the flag that gives the guest of a gVisor run its
// stdout and stderr (F9): the unit's OpenFile= connects the tenant's log
// socket as descriptor 3 for ExecStart only, and runsc hands it to the
// guest as fds 1 and 2. runsc's own stdout and stderr, which it would
// otherwise pass to the guest and where it writes its own errors
// whatever --log says, stay the unit's journal.
const RunscGuestLog = "--pass-fd=3:1,3:2"

// RunscRunGuestLogArgs is RunscRunArgs with RunscGuestLog after "run".
func RunscRunGuestLogArgs(pin RunscPin, id string) ([]string, error) {
	args, err := RunscRunArgs(pin, id)
	if err != nil {
		return nil, err
	}
	i := slices.Index(args, "run")
	return slices.Insert(args, i+1, RunscGuestLog), nil
}
