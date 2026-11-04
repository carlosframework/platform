//go:build !linux

package host

import "errors"

func readRoleRegionConfig(path, placement string) (roleRegionConfig, error) {
	return roleRegionConfig{}, errors.New("boxroles: protected region config requires Linux")
}
