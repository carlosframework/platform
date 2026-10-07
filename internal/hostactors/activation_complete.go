package hostactors

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"slices"
	"strings"
	"time"
)

func (d Directory) ReleaseActivation(ctx context.Context, sg release.Signer, id string, now time.Time) error {
	o, err := d.Read(ctx)
	if err != nil {
		return err
	}
	h, ok := o.Roster.Activations[id]
	if !ok {
		return nil
	}
	floor, err := hostfloor.Read(ctx, d.Store, d.PublicKey, d.Bucket)
	if err != nil {
		return err
	}
	evidence := ExactEvidence{PublicKey: d.PublicKey, Store: d.Store, Boxes: d.PrivateBoxReport}
	for actor, enrollment := range h.Actors {
		ref, ok := strings.CutPrefix(actor, "box:")
		if !ok {
			return ErrRoster
		}
		box, ok := o.Roster.Boxes[ref]
		if !ok || box.Enrollment != enrollment {
			return ErrRoster
		}
		r, err := d.PrivateBoxReport(ctx, ref, box)
		if err != nil {
			return err
		}
		if err = VerifyReport(ctx, evidence, d.PublicKey, floor, r, enrollment, box.Cloud.InstanceID, now); err != nil {
			return err
		}
		if r.ActivationID != id || !r.ActivationComplete || !slices.Contains(h.Hashes[actor], r.BinarySHA256) {
			return ErrRoster
		}
	}
	next := Clone(o.Roster)
	delete(next.Activations, id)
	_, err = d.Replace(ctx, sg, o, next)
	return err
}
