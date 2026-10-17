//go:build !linux

package hostbox

import "context"

func CheckMigrationRoots(context.Context, map[string]string, map[string][]string, []StopInventory) error {
	return ErrUnsupported
}
