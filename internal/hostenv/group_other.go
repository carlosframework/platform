//go:build !linux

package hostenv

import "os"

func ReadGroupFileAt(string, string, int, os.FileMode) ([]byte, error) {
	return nil, ErrGroupConfig
}

func ReadGroupFile(path string, _ int, _ os.FileMode) ([]byte, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	return nil, ErrGroupConfig
}
