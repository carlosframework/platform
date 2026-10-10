package hostops

import (
	"context"
	"slices"

	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostresolve"
)

// MoveLossKind reports a claim op kind whose target loss the moves owner
// resolves. Doors use it only to route; the typed methods check again.
func MoveLossKind(kind string) bool { return slices.Contains(moveLossKinds, kind) }

// InspectMoveLoss is ControlWriter.InspectMoveLoss under the authority's
// own root signer and deployment bucket.
func (a *ProductionAuthority) InspectMoveLoss(ctx context.Context, actor, account, app, host, box string) (hostresolve.Inspection, error) {
	if a == nil || a.Control == nil {
		return hostresolve.Inspection{}, ErrContract
	}
	return a.Control.InspectMoveLoss(ctx, a.Signer, a.Directory.Bucket, actor, account, app, host, box)
}

// DeclareMoveLoss is ControlWriter.DeclareMoveLoss under the authority's
// own root signer and deployment bucket.
func (a *ProductionAuthority) DeclareMoveLoss(ctx context.Context, actor, account, app, host, box string, in hostfence.Submission) error {
	if a == nil || a.Control == nil {
		return ErrContract
	}
	_, err := a.Control.DeclareMoveLoss(ctx, a.Signer, a.Directory.Bucket, actor, account, app, host, box, in)
	return err
}
