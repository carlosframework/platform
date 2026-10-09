//go:build !linux

package host

import (
	"fmt"
	"os"
)

func bootstrapMakeDir(path string, mode os.FileMode) error {
	return fmt.Errorf("bootstrap filesystem operations require Linux")
}

func bootstrapCreateRegistry(path string) (bool, error) {
	return false, fmt.Errorf("bootstrap filesystem operations require Linux")
}

func bootstrapChownTree(path string, uid, gid int) error {
	return fmt.Errorf("bootstrap filesystem operations require Linux")
}
