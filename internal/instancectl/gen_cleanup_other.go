//go:build !linux

package instancectl

// Only Linux hosts have systemd generation units. Keep the existing
// conservative cleanup on other platforms.
func removePlainGenDropIn(base, unit string) (fileGone, dirGone bool) {
	return false, false
}
