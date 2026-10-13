package hostbox

import (
	"context"
	"github.com/carlosframework/platform/internal/hostguard"
)

type InventoryExpectation struct {
	Revision              uint64
	RecordKey, RecordETag string
	Target                hostguard.FenceTarget
}

func (d *StopInventoryDB) Snapshot(ctx context.Context, host string, captured hostguard.Captured) (StopInventory, uint64, error) {
	if d == nil {
		return StopInventory{}, 0, ErrUnsupported
	}
	target := hostguard.FenceTarget{Host: host, Incarnation: captured.Incarnation, Stamp: captured.Stamp}
	var out JournalResponse
	var err error
	if d.remote != nil {
		out, err = journalCall(ctx, d.remote, JournalRequest{Op: "inventory-version", Target: target})
	} else {
		out, err = d.inventoryVersion(ctx, target)
	}
	return out.Inventory, out.Revision, err
}

func (d *StopInventoryDB) WriteExpected(ctx context.Context, in StopInventory, expected InventoryExpectation) (uint64, error) {
	if d == nil || d.remote == nil || expected.Target.Host != in.Host || expected.Target.Incarnation != in.Incarnation || expected.Target.Stamp != in.InstallationStamp {
		return 0, ErrTypedInventory
	}
	out, err := journalCall(ctx, d.remote, JournalRequest{Op: "inventory-write", Inventory: in, Revision: expected.Revision, Target: expected.Target, RecordKey: expected.RecordKey, RecordETag: expected.RecordETag})
	if err != nil {
		return 0, err
	}
	if out.Revision != expected.Revision+1 {
		return 0, ErrChanged
	}
	return out.Revision, nil
}

func (d *StopInventoryDB) Remote() bool { return d != nil && d.remote != nil }

func (d *StopInventoryDB) SnapshotRequest(ctx context.Context, target hostguard.FenceTarget) (JournalResponse, error) {
	if d == nil {
		return JournalResponse{}, ErrUnsupported
	}
	if d.remote != nil {
		return journalCall(ctx, d.remote, JournalRequest{Op: "inventory-version", Target: target})
	}
	return d.inventoryVersion(ctx, target)
}
