//go:build !linux

package host

import (
	"fmt"
	"os"
)

func checkOffcloudCredentials(string) (os.FileInfo, error) {
	return nil, fmt.Errorf("offcloud credentials operations require Linux")
}

func repairOffcloudCredentials(string) error {
	return fmt.Errorf("offcloud credentials operations require Linux")
}
