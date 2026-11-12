package provision

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaAssignmentManifestKey struct{}
type replicaAssignmentManifest struct {
	id                    replicas.Identity
	channel, pin, runtime string
}

// WithReplicaAssignmentManifest carries the caller's already-authorized,
// selected canonical manifest. The caller holds publication exclusion while
// using this context; channel selection and fleet ownership are its checks.
// It is bound to the observed lifetime and selector, not a reusable mode flag.
// This helper reads no store and never verifies an untrusted manifest itself.
func WithReplicaAssignmentManifest(ctx context.Context, rec Record, m *release.Manifest) (context.Context, error) {
	if err := replicaAssignmentShape(&rec); err != nil {
		return ctx, err
	}
	if m == nil || m.Schema != 1 || m.App != rec.App || m.Version == "" || !m.Stateless || m.Hibernate || (rec.Pin != "" && rec.Pin != m.Version) {
		return ctx, replicas.ErrInvalid
	}
	if (rec.Runtime == "" && m.Kind != "binary") || (rec.Runtime == RuntimeRootfsV1 && m.Kind != release.KindRootfs) {
		return ctx, replicas.ErrInvalid
	}
	inc, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return ctx, err
	}
	evidence := replicaAssignmentManifest{replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}, rec.Channel, rec.Pin, rec.Runtime}
	return context.WithValue(ctx, replicaAssignmentManifestKey{}, evidence), nil
}

func replicaAssignmentShape(rec *Record) error {
	if _, ok := registry.FleetPlacement(rec.Region); !ok {
		return replicas.ErrInvalid
	}
	if rec.Demo != nil || rec.Schema != 1 || rec.Retired || !rec.DerivesPaths() || rec.Pool != "" || rec.HA || rec.Role != "" || len(rec.Replicas) != 0 || rec.Unit != "" || rec.Move != nil || rec.Seed != nil || rec.HibernateOrDefault() || (rec.Runtime != "" && rec.Runtime != RuntimeRootfsV1) {
		return replicas.ErrInvalid
	}
	return ValidateShape(*rec)
}

func replicaAssignmentEligible(ctx context.Context, rec *Record, id replicas.Identity) error {
	if err := replicaIdentity(rec, id); err != nil {
		return err
	}
	if err := replicaAssignmentShape(rec); err != nil {
		return err
	}
	evidence, ok := ctx.Value(replicaAssignmentManifestKey{}).(replicaAssignmentManifest)
	if !ok || evidence.id != id || evidence.channel != rec.Channel || evidence.pin != rec.Pin || evidence.runtime != rec.Runtime {
		return replicas.ErrFenced
	}
	if rec.ReplicaAssignment != nil {
		if rec.ReplicaAssignment.HasUnknownFields() {
			return replicas.ErrInvalid
		}
		return replicas.ValidateAssignment(*rec.ReplicaAssignment)
	}
	return nil
}

func SetRecordReplicaAssignment(ctx context.Context, s release.Store, id replicas.Identity, want replicas.Expect, next replicas.Assignment) (*Record, error) {
	if next.HasUnknownFields() {
		return nil, replicas.ErrInvalid
	}
	next.Boxes, next.Retiring = slices.Clone(next.Boxes), slices.Clone(next.Retiring)
	if err := replicas.ValidateAssignment(next); err != nil {
		return nil, err
	}
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.SetRecordReplicaAssignment", func(ctx context.Context) error {
		ctx = context.WithValue(WithRecordSequence(ctx), replicaWriteKey{}, "replica_assignment")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaAssignmentEligible(ctx, rec, id); err != nil {
				return err
			}
			// A halted permit unfreezes membership; its box may only move to
			// Retiring (below), whose stop proof resolves the permit.
			if ReplicaSwapFrozen(rec) {
				return replicas.ErrFenced
			}
			old := rec.ReplicaAssignment
			revision := uint64(0)
			if old != nil {
				revision = old.Revision
			}
			if want.Incarnation != id.Incarnation || want.Region != rec.Region || want.RecordSeq != rec.RecordSeq || want.Revision != revision {
				return replicas.ErrFenced
			}
			if next.Revision != revision {
				return replicas.ErrFenced
			}
			if old != nil && old.Desired == next.Desired && slices.Equal(old.Boxes, next.Boxes) && slices.Equal(old.Retiring, next.Retiring) {
				return errRecordUnchanged
			}
			if revision == math.MaxUint64 {
				return replicas.ErrFenced
			}
			if old != nil {
				for _, box := range old.Boxes {
					if !next.Contains(box) && !slices.Contains(next.Retiring, box) {
						return replicas.ErrInvalid
					}
				}
				for _, box := range old.Retiring {
					if !slices.Contains(next.Retiring, box) {
						return replicas.ErrInvalid
					}
				}
			} else if rec.FleetBox != "" && !next.Contains(rec.FleetBox) && !slices.Contains(next.Retiring, rec.FleetBox) {
				return replicas.ErrInvalid
			}
			// Do not change next: a store conflict retries with the original request.
			assigned := next
			assigned.Revision = revision + 1
			if old == nil {
				assigned.Revision = max(assigned.Revision, rec.RecordSeq)
			}
			rec.ReplicaAssignment = &assigned
			return nil
		})
		return err
	})
	return result, err
}

// RecordReplicaRetired persists an authenticated root termination ACK. The
// caller verifies the proof for this lifetime, revision and box before entry;
// a down/lost report is never a caller of this primitive.
func RecordReplicaRetired(ctx context.Context, s release.Store, id replicas.Identity, revision uint64, box string) (*Record, error) {
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.RecordReplicaRetired", func(ctx context.Context) error {
		ctx = context.WithValue(WithRecordSequence(ctx), replicaWriteKey{}, "replica_retired")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			if ReplicaSwapFrozen(rec) {
				return replicas.ErrFenced
			}
			old := rec.ReplicaAssignment
			if old == nil || old.HasUnknownFields() || replicas.ValidateAssignment(*old) != nil || old.Revision != revision {
				return replicas.ErrFenced
			}
			// This root termination proof is the halted permit's stop proof:
			// the permit resolves without completing, and no permit is granted.
			if d := rec.ReplicaDeploy; d.PermitOutstanding() && d.Swap.ActiveBox == box && slices.Contains(old.Retiring, box) {
				if d.Revision == math.MaxUint64 {
					return replicas.ErrFenced
				}
				resolved := d.Clone()
				resolved.Swap.ActiveBox = ""
				resolved.Revision++
				rec.ReplicaDeploy = &resolved
			}
			i := slices.Index(old.Retiring, box)
			if i < 0 {
				return errRecordUnchanged
			}
			if revision == math.MaxUint64 {
				return replicas.ErrFenced
			}
			next := *old
			next.Retiring = slices.Delete(slices.Clone(old.Retiring), i, i+1)
			next.Revision++
			rec.ReplicaAssignment = &next
			return nil
		})
		return err
	})
	return result, err
}

func replicaAssignmentMoveRefusal(rec *Record) error {
	if a := rec.ReplicaAssignment; a != nil {
		if err := replicas.ValidateAssignment(*a); err != nil {
			return err
		}
		if a.Desired > 1 || len(a.Boxes) > 1 || len(a.Retiring) != 0 {
			return replicas.ErrFenced
		}
	}
	return nil
}

// P14: the console's typed writer authorized the selected manifest before
// committing this assignment. Admit the atomic record observation, not a
// second manifest read: lifetime and region come from that same judged record,
// and every assignment edit advanced its record sequence. This authorizes a
// set projection only. Exec still verifies the staged storage declaration;
// startrule fences a stateful generation on any set row.
func replicaAssignmentAdmitted(rec Record) bool {
	a := rec.ReplicaAssignment
	if a == nil {
		return true
	}
	if a.HasUnknownFields() || replicas.ValidateAssignment(*a) != nil || a.Revision == 0 || rec.RecordSeq < a.Revision {
		return false
	}
	return replicaAssignmentShape(&rec) == nil && RouteFor(rec, "", "", false, nil).ValidReplicaProjection()
}

func projectReplicaAssignment(rt *registry.Route, rec Record) {
	if rec.ReplicaAssignment == nil {
		return
	}
	// A rejected assignment must never look like an absent one to a caller
	// whose signature cannot return an error (RouteFor/forwardRowFor).
	rt.FleetBoxes = "null"
	boxes, err := registry.ReplicaBoxes(*rec.ReplicaAssignment)
	inc, e := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil || e != nil {
		return
	}
	rt.FleetBoxes, rt.Copies, rt.ReplicaRevision, rt.ReplicaIncarnation = boxes, rec.ReplicaAssignment.Desired, rec.ReplicaAssignment.Revision, inc
	rt.Stateless = true
	rt.FleetBox, rt.FleetLabel = "", ""
}

// A record is authority only for its own owner and lifetime. Hash identities
// have no ordering; only the existing monotonic incarnation counter proves a
// different projected lifetime older. An unprojected legacy row follows the
// current record's membership, without being mistaken for a different hash.
func replicaRowLifetimeAllowed(rec Record, rt registry.Route) bool {
	if !rt.Provisioned || rt.Kind != "instance" || rt.Platform || rt.Canary || rt.Account != rec.Account || rt.App != rec.App || rt.Host != rec.Host || rt.Incarnation > rec.Incarnation {
		return false
	}
	inc, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return false
	}
	return (rt.FleetBoxes == "" && rt.ReplicaIncarnation == "") || rt.ReplicaIncarnation == inc || replicaRowOlder(rec, rt)
}

func replicaRowOlder(rec Record, rt registry.Route) bool {
	return rt.ReplicaIncarnation != "" && rt.Incarnation > 0 && rt.Incarnation < rec.Incarnation
}

func ClearRecordReplicaAssignment(ctx context.Context, s release.Store, id replicas.Identity, want replicas.Expect) (*Record, error) {
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.ClearRecordReplicaAssignment", func(ctx context.Context) error {
		ctx = context.WithValue(WithRecordSequence(ctx), replicaWriteKey{}, "replica_assignment")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaAssignmentEligible(ctx, rec, id); err != nil {
				return err
			}
			a := rec.ReplicaAssignment
			if a == nil || want.Incarnation != id.Incarnation || want.Region != rec.Region || want.RecordSeq != rec.RecordSeq || want.Revision != a.Revision || a.Desired != 1 || len(a.Boxes) != 1 || len(a.Retiring) != 0 || ReplicaSwapActive(rec) {
				return replicas.ErrFenced
			}
			if c := rec.Coordinator; c != nil && c.Box != a.Boxes[0] && time.Now().Before(c.ExpiresAt) {
				return replicas.ErrFenced
			}
			if rec.FleetBox != a.Boxes[0] {
				rec.FleetBoxMoved = rec.FleetBox != ""
				rec.FleetBoxAt = time.Now().UTC().Format(time.RFC3339Nano)
			}
			rec.FleetBox = a.Boxes[0]
			rec.ReplicaAssignment = nil
			return nil
		})
		return err
	})
	return result, err
}

// ReplicaSwapActive reports an unresolved swap permit, halted or not. Only
// the permit's matching ACK, or its box's retirement stop proof after a halt,
// resolves it; a release phase never does. No new attempt starts meanwhile.
func ReplicaSwapActive(rec *Record) bool {
	return rec.ReplicaDeploy.PermitOutstanding()
}

// ReplicaSwapFrozen reports an unresolved permit that is not halted: the
// membership stays fixed until its step settles or placement halts it.
func ReplicaSwapFrozen(rec *Record) bool {
	return ReplicaSwapActive(rec) && !rec.ReplicaDeploy.Swap.Halted
}

func HaltRecordReplicaDeploy(ctx context.Context, s release.Store, id replicas.Identity, want replicas.Expect, deployRevision uint64) (*Record, error) {
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.HaltRecordReplicaDeploy", func(ctx context.Context) error {
		ctx = context.WithValue(WithRecordSequence(ctx), replicaWriteKey{}, "replica_deploy")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			a, d := rec.ReplicaAssignment, rec.ReplicaDeploy
			if a == nil || want.Incarnation != id.Incarnation || want.Region != rec.Region || want.RecordSeq != rec.RecordSeq || want.Revision != a.Revision || !ReplicaSwapFrozen(rec) || d.Incarnation != id.Incarnation || d.Revision != deployRevision || d.Revision == math.MaxUint64 {
				return replicas.ErrFenced
			}
			// The release phase is kept: a halted swap after a passed release
			// is not an unknown release. The permit stays unresolved.
			next := d.Clone()
			next.Swap.Halted = true
			next.Revision++
			rec.ReplicaDeploy = &next
			return nil
		})
		return err
	})
	return result, err
}

func ReplicaCoordinatorBox(rec *Record, now time.Time) string {
	a := rec.ReplicaAssignment
	if a == nil {
		return rec.FleetBox
	}
	if a.HasUnknownFields() || replicas.ValidateAssignment(*a) != nil {
		return ""
	}
	if c := rec.Coordinator; c != nil && now.Before(c.ExpiresAt) {
		if a.Contains(c.Box) {
			return c.Box
		}
		return ""
	}
	if a.Contains(rec.FleetBox) {
		return rec.FleetBox
	}
	if len(a.Boxes) != 0 {
		return a.Boxes[0]
	}
	return ""
}
