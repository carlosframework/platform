package host

import (
	"errors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/registry"
	"os"
	"strings"
)

func (h ClaimRootHTTP) verifyInventoryTimer(host string, owner registry.ClaimOwnership, e hostbox.StopInventoryEntry) error {
	if h.Reconcile.Registry == nil || e.Kind != "timer" || e.ManagedRoot != "registry" || !strings.HasPrefix(e.RelativePath, host+"/") || e.RowIdentity == "" || e.Ownership != owner.ClaimOwner || e.Device != 0 || e.Inode != 0 || e.Type != 0 {
		return hostbox.ErrTypedInventory
	}
	name := strings.TrimPrefix(e.RelativePath, host+"/")
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return hostbox.ErrTypedInventory
	}
	timer, err := h.Reconcile.Registry.GetTimer(host, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if timer == nil {
		if e.Materialization != "intended" {
			return hostbox.ErrTypedInventory
		}
		return nil
	}
	if (e.Materialization != "intended" && e.Materialization != "materialized") || timer.Host != host || timer.Name != name || timer.ClaimIncarnation != owner.ClaimIncarnation || timer.ClaimStamp != owner.ClaimStamp || timer.ClaimOwner != e.Ownership || timer.ClaimRowID != e.RowIdentity {
		return hostbox.ErrTypedInventory
	}
	return nil
}
