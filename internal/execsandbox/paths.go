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

func RootfsDir(id string) string {
	if !ValidID(id) {
		return ""
	}
	return "/var/lib/carlos/oci-rootfs/" + id
}
