//go:build !linux

package instancectl

import "errors"

// hostMemTotal has no /proc/meminfo to read off Linux: fleet sizes are
// refused.
func hostMemTotal() (int64, error) { return 0, errors.New("instance control: no MemTotal off linux") }
