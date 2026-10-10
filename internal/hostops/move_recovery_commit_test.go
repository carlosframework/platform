package hostops

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

func TestMoveRecoveryCommitUsesSharedSealValidation(t *testing.T) {
	for _, unknownField := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "unknown-seal-field"}[unknownField], func(t *testing.T) {
			w := newLossWorld(t, "landing", func(c *hostclaim.Claim, r *provision.Record, _ *AppAdmission) {
				c.Op.Phase = hostclaim.PhaseLandingProbed
				r.Move.State = provision.MoveCommitted
				r.Move.CommittedAt = r.Move.FlippedAt
				if unknownField {
					raw := c.Op.Journal[hostclaim.JournalSeal]
					c.Op.Journal[hostclaim.JournalSeal] = `{"unknown":true,` + raw[1:]
				}
			})
			before := w.claim(t)
			rec, tag := w.record(t)
			err := w.control.RunRecovery(context.Background(), func(ctx context.Context) error {
				return runMoveRecovery(ctx, before, func(ctx context.Context, g *MoveRecoveryGrant) error {
					return g.Claim(ctx, RecoveryMoveCommit)
				})
			})
			after := w.claim(t)
			if unknownField {
				if err == nil || after.ETag != before.ETag {
					t.Fatalf("unsupported seal changed claim: err=%v, before=%s, after=%s", err, before.ETag, after.ETag)
				}
				return
			}
			if err != nil || after.Claim.Op.Phase != hostclaim.PhaseCommitted {
				t.Fatalf("commit: %v, claim=%+v", err, after.Claim)
			}
			source, staging, err := moves.CommitScopes(before.Claim, rec.Move.FlippedAt)
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]bool{}
			for _, chore := range after.Claim.Obligations {
				if chore.Kind == "park-replica" && chore.Park != nil {
					if *chore.Park == source || *chore.Park == staging {
						found[chore.Park.Location] = true
					}
				}
			}
			if !found[source.Location] || !found[staging.Location] {
				t.Fatalf("commit parks differ from shared scopes: %+v", after.Claim.Obligations)
			}
			if _, nextTag := w.record(t); nextTag != tag {
				t.Fatal("claim commit wrote the record")
			}
		})
	}
}
