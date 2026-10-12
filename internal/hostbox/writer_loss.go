package hostbox

import (
	"context"
	"crypto/ed25519"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostclaim"
)

// LossAdmissionSources validates every frozen source against its remote baseline.
// The writer verifies a signed declaration or the claim's consumed automatic fence.
type LossAdmissionSources func(context.Context, hostclaim.Observed, hostclaim.LossRecord, hostclaim.Admission, *genselect.Plan) ([]hostclaim.ValidatedWriteSource, error)

type LossAdmission struct {
	PublicKey ed25519.PublicKey
	Owner     hostclaim.LossRecoveryOwner
	Sources   LossAdmissionSources
}

func (w Writer) admitLoss(ctx context.Context, o hostclaim.Observed, in hostclaim.Admission, baseline *genselect.Plan, id string) (hostclaim.Observed, error) {
	if w.Loss == nil || w.Loss.Owner == nil || w.Loss.Sources == nil || len(w.Loss.PublicKey) != ed25519.PublicKeySize {
		return hostclaim.Observed{}, hostclaim.ErrLossOwnerRequired
	}
	if o.Claim.Op.Kind != hostclaim.KindRestoring || o.Claim.Op.Phase != hostclaim.PhaseProbing || in.Coverage != "" || in.KeepStamp || (in.LossID != "" && in.LossID != id) {
		return hostclaim.Observed{}, hostclaim.ErrLossRecord
	}
	loss, err := hostclaim.ReadLossRecord(ctx, w.Claims, w.Loss.PublicKey, id)
	if err != nil {
		return hostclaim.Observed{}, err
	}
	r := loss.Record
	if r.State != "committed" || r.Host != o.Host || r.OpID != o.Claim.Op.ID || r.HolderIncarnation != o.Claim.Holder.Incarnation {
		return hostclaim.Observed{}, hostclaim.ErrLossRecord
	}
	sources, err := w.Loss.Sources(ctx, o, r, in, baseline)
	if err != nil {
		return hostclaim.Observed{}, err
	}
	p := hostclaim.AdmissionRecord{Box: o.Claim.Holder.WriterBox, Session: o.Claim.Holder.Session, Generation: o.Claim.Holder.Generation}
	if a := o.Claim.Holder.Admissions; len(a) > 0 {
		p = a[len(a)-1]
	}
	// Select validates the restore point; loss sources describe independent baselines.
	if baseline == nil || baseline.MaxTXID != in.RemoteMaxTXID {
		return hostclaim.Observed{}, ErrChanged
	}
	in.AdditionalWritesLost = nil
	for _, s := range sources {
		if s.Box == p.Box && s.Session == p.Session && s.Generation == p.Generation {
			in.RemoteMaxTXID = s.RemoteMaxTXID
		} else {
			in.AdditionalWritesLost = append(in.AdditionalWritesLost, hostclaim.WritesLost{Box: s.Box, Session: s.Session, Generation: s.Generation, RemoteMaxTXID: s.RemoteMaxTXID})
		}
	}
	if err := w.AdmissionEvidence(ctx, o, in, baseline); err != nil {
		return hostclaim.Observed{}, err
	}
	return hostclaim.AdmitWriterWithLoss(ctx, w.Claims, w.Loss.PublicKey, o, in, id, sources, w.Loss.Owner)
}

func (w Writer) admitFencedLoss(ctx context.Context, o hostclaim.Observed, in hostclaim.Admission, baseline *genselect.Plan, record hostclaim.LossRecord) (hostclaim.Observed, error) {
	if w.Loss == nil || w.Loss.Sources == nil {
		return hostclaim.Observed{}, hostclaim.ErrLossOwnerRequired
	}
	if baseline == nil || baseline.MaxTXID != in.RemoteMaxTXID {
		return hostclaim.Observed{}, ErrChanged
	}
	sources, err := w.Loss.Sources(ctx, o, record, in, baseline)
	if err != nil {
		return hostclaim.Observed{}, err
	}
	if len(sources) != 1 {
		return hostclaim.Observed{}, hostclaim.ErrFence
	}
	in.RemoteMaxTXID = sources[0].RemoteMaxTXID
	if err = w.AdmissionEvidence(ctx, o, in, baseline); err != nil {
		return hostclaim.Observed{}, err
	}
	return hostclaim.AdmitWriterWithFencedTargetLoss(ctx, w.Claims, o, in, sources)
}
