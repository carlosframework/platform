//go:build linux && rootrunner

package host

import (
	"github.com/carlosframework/platform/internal/hostbox"
	"testing"
)

func openRebootInventory(t *testing.T, path string) (*hostbox.StopInventoryDB, error) {
	j, err := hostbox.OpenLaunchJournal(path)
	if err != nil {
		return nil, err
	}
	s, err := hostbox.NewJournalService(j)
	if err != nil {
		j.Close()
		return nil, err
	}
	t.Cleanup(func() { j.Close() })
	return s.Inventory, nil
}
