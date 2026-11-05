//go:build !linux

package host

import (
	"context"
	"os"
)

func openMaintenanceDirectory(string, string, int, bool) (*os.File, error) {
	return nil, errSystemUnsupported
}
func openMaintenanceLock(string, bool) (*os.File, error) { return nil, errSystemUnsupported }
func replaceMaintenancePermit(*os.File, []byte, int, func(int, string, int, string) error) error {
	return errSystemUnsupported
}
func revokeMaintenancePermit(*os.File) error                      { return errSystemUnsupported }
func maintenanceBinaryDigest(string) (string, error)              { return "", errSystemUnsupported }
func maintenanceEdgeProcess(context.Context) (int, string, error) { return 0, "", errSystemUnsupported }
