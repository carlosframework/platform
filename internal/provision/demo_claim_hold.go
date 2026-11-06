package provision

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
)

type demoClaimHoldWrite struct{ before, after *democlaim.Hold }

// SetDemoClaimHold changes only the exact demo's claim hold. A caller must
// already own the console operation and source lifecycle lock.
func SetDemoClaimHold(ctx context.Context, store release.Store, account, app string, desc demo.Descriptor, box string, hold democlaim.Hold, clear bool) error {
	rec, raw, tag, err := GetRecordRaw(ctx, store, account, app, desc.Host)
	if err != nil {
		return err
	}
	if rec.Retired || rec.Demo == nil || *rec.Demo != desc || rec.FleetBox != box {
		return democlaim.ErrWork
	}
	before := rec.DemoClaim
	if before != nil && *before != hold {
		return democlaim.ErrWork
	}
	if clear {
		rec.DemoClaim = nil
	} else {
		rec.DemoClaim = &hold
	}
	if reflect.DeepEqual(before, rec.DemoClaim) {
		return nil
	}
	if err = ValidateShape(*rec); err != nil {
		return err
	}
	body, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, demoClaimHoldWrite{}, demoClaimHoldWrite{before, rec.DemoClaim})
	_, _, err = WriteRecord(ctx, store, RecordKey(account, app, desc.Host), raw, body, tag)
	return err
}

func demoFixedForWrite(ctx context.Context, before, after []byte) error {
	permit, ok := ctx.Value(demoClaimHoldWrite{}).(demoClaimHoldWrite)
	if !ok {
		return demoFixed(before, after)
	}
	var a, b Record
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil || a.Demo == nil || b.Demo == nil ||
		!reflect.DeepEqual(a.DemoClaim, permit.before) || !reflect.DeepEqual(b.DemoClaim, permit.after) {
		return democlaim.ErrWork
	}
	b.DemoClaim = a.DemoClaim
	// WriteRecord owns this counter; all other bytes of the decoded record
	// must match. Neither a hold change nor its permit can edit identity.
	b.RecordSeq = a.RecordSeq
	if !reflect.DeepEqual(a, b) {
		return democlaim.ErrWork
	}
	return nil
}
