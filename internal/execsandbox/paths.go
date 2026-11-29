package execsandbox

import "regexp"

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

func ValidID(id string) bool { return validID.MatchString(id) }
func BundleDir(id string) string {
	if !ValidID(id) {
		return ""
	}
	return "/run/carlos-control/oci/" + id
}

// StateRoot holds one runsc state directory per container (F4 round 1):
// runsc --root is StateDir(id), never the shared root, so a unit's view
// binds back its own container's state and no other's.
const StateRoot = "/run/carlos-runsc"

func StateDir(id string) string {
	if !ValidID(id) {
		return ""
	}
	return StateRoot + "/" + id
}

func RootfsDir(id string) string {
	if !ValidID(id) {
		return ""
	}
	return "/var/lib/carlos/oci-rootfs/" + id
}
