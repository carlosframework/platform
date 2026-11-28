package execsandbox

// The platform and directfs flags are written out so that a lock bump to a
// runsc release with other defaults cannot change them unseen (F7). Both are
// the defaults of the pinned release-20261102.0 (`runsc flags`: platform
// "systrap", directfs true). The directfs value is due its own decision
// (gVisor flagship plan, slice 3 step 1); until then it stays the default.
const (
	RunscPlatform = "--platform=systrap"
	RunscDirectFS = "--directfs=true"
)

func RunscRunArgs(pin RunscPin, id string) ([]string, error) {
	runsc := RunscPath(pin)
	if runsc == "" || !ValidID(id) {
		return nil, ErrRunsc
	}
	return []string{runsc, "--root=/run/carlos-runsc", "--ignore-cgroups", "--network=none", "--host-uds=create", "--overlay2=none", RunscPlatform, RunscDirectFS, "run", "--bundle", BundleDir(id), id}, nil
}
