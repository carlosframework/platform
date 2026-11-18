package registry

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"

	"github.com/carlosframework/platform/internal/replicas"
)

var ErrReplicaAssignment = errors.New("registry: invalid or stale replica assignment")

func ReplicaBoxes(a replicas.Assignment) (string, error) {
	if err := replicas.ValidateAssignment(a); err != nil {
		return "", err
	}
	boxes := a.Boxes
	if boxes == nil {
		boxes = []string{}
	}
	raw, err := json.Marshal(boxes)
	return string(raw), err
}

func (t Route) ValidReplicaProjection() bool {
	if t.FleetBoxes == "" {
		return t.Copies == 0 && t.ReplicaRevision == 0 && t.ReplicaIncarnation == ""
	}
	var boxes []string
	if json.Unmarshal([]byte(t.FleetBoxes), &boxes) != nil || boxes == nil {
		return false
	}
	canonical, err := ReplicaBoxes(replicas.Assignment{Desired: t.Copies, Boxes: boxes})
	_, fleet := FleetPlacement(t.Region)
	return !t.IsDemo() && err == nil && canonical == t.FleetBoxes && t.ReplicaIncarnation != "" && t.ReplicaRevision > 0 && t.ReplicaRevision <= math.MaxInt64 && t.Stateless && fleet
}

func (t Route) ReplicaContains(box string) bool {
	if !t.ValidReplicaProjection() || t.FleetBoxes == "" {
		return false
	}
	var boxes []string
	if json.Unmarshal([]byte(t.FleetBoxes), &boxes) != nil {
		return false
	}
	return slices.Contains(boxes, box)
}

func (r *Registry) SetReplicaAssignment(host, incarnation string, assignment replicas.Assignment, stateless bool) error {
	return r.setReplicaAssignment(host, incarnation, assignment, stateless, nil)
}

// SeedReplicaAssignment converts only the exact legacy row the pass observed.
func (r *Registry) SeedReplicaAssignment(observed Route, incarnation string, assignment replicas.Assignment) error {
	if observed.ReplicaIncarnation != "" || observed.FleetBoxes != "" || observed.ReplicaRevision != 0 || observed.Copies != 0 {
		return ErrReplicaAssignment
	}
	return r.setReplicaAssignment(observed.Host, incarnation, assignment, true, &observed)
}

func (r *Registry) setReplicaAssignment(host, incarnation string, assignment replicas.Assignment, stateless bool, observed *Route) error {
	boxes, err := ReplicaBoxes(assignment)
	if err != nil || incarnation == "" || !stateless || assignment.Revision == 0 || assignment.Revision > math.MaxInt64 {
		return ErrReplicaAssignment
	}
	if r.remote != nil {
		q := remoteRequest{Method: "SetReplicaAssignment", Host: host, ReplicaLife: incarnation, Assignment: assignment, On: stateless}
		if observed != nil {
			q.Method = "SeedReplicaAssignment"
			q.Observed = *observed
		}
		_, err := r.remote.call(context.Background(), q, nil)
		return err
	}
	return r.inImmediateTx(func(tx txer) error {
		rt, err := scanRoute(tx.QueryRow(`SELECT `+routeCols+` FROM routes WHERE host=?`, host).Scan)
		if err != nil {
			return err
		}
		if rt.IsForward() {
			return ErrForwardRow
		}
		if _, ok := FleetPlacement(rt.Region); !ok {
			return ErrReplicaAssignment
		}
		if rt.IsDemo() || rt.Kind != "instance" || !rt.Provisioned || rt.Platform || rt.Canary || rt.HA || rt.Hibernate || rt.Unit != "" || rt.Backing != "" || rt.Tunnel != "" || (observed == nil && rt.ReplicaIncarnation != incarnation) || (observed != nil && rt != *observed) || rt.ReplicaRevision > assignment.Revision {
			return ErrReplicaAssignment
		}
		if rt.ReplicaRevision == assignment.Revision && (rt.FleetBoxes != boxes || rt.Copies != assignment.Desired || rt.Stateless != stateless) {
			return ErrReplicaAssignment
		}
		_, err = tx.Exec(`UPDATE routes SET replica_incarnation=?, fleet_boxes=?, copies=?, replica_revision=?, stateless=?, fleet_box='', fleet_label='' WHERE host=? AND kind <> 'forward'`, incarnation, boxes, assignment.Desired, assignment.Revision, b2iDB(stateless), host)
		return err
	})
}

// DeleteReplicaAssignment retires only the unchanged local projection. It
// does not acknowledge termination or alter the assignment record.
func (r *Registry) DeleteReplicaAssignment(observed Route) (bool, error) {
	if observed.Kind != "instance" || observed.Platform || observed.Canary || !observed.Provisioned || observed.FleetBoxes == "" {
		return false, ErrReplicaAssignment
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "DeleteReplicaAssignment", Observed: observed}, nil)
		return out.Changed, err
	}
	deleted := false
	err := r.inImmediateTx(func(tx txer) error {
		rt, err := scanRoute(tx.QueryRow(`SELECT `+routeCols+` FROM routes WHERE host=?`, observed.Host).Scan)
		if err != nil {
			return err
		}
		if rt != observed {
			return nil
		}
		if _, err = tx.Exec(`DELETE FROM routes WHERE host=? AND kind <> 'forward'`, observed.Host); err != nil {
			return err
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// ReplaceReplicaAssignment replaces a proven older local projection without
// an absent-row window in which another writer's new lifetime could be lost.
func (r *Registry) ReplaceReplicaAssignment(observed, next Route) (bool, error) {
	if observed.Kind != "instance" || next.Kind != "instance" || !observed.Provisioned || !next.Provisioned || observed.Platform || next.Platform || observed.Canary || next.Canary || observed.HoldOp != "" || next.HoldOp != "" || next.HA || next.Hibernate || next.Unit != "" || next.Backing != "" || next.Tunnel != "" || observed.FleetBoxes == "" || !next.ValidReplicaProjection() || next.FleetBoxes == "" || observed.Host != next.Host || observed.Account != next.Account || observed.App != next.App || observed.Incarnation == 0 || observed.Incarnation >= next.Incarnation || observed.ClaimOwnership != (ClaimOwnership{}) || next.ClaimOwnership != (ClaimOwnership{}) {
		return false, ErrReplicaAssignment
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "ReplaceReplicaAssignment", Observed: observed, TValue: next}, nil)
		return out.Changed, err
	}
	changed := false
	err := r.inImmediateTx(func(tx txer) error {
		current, err := getRouteTx(tx, observed.Host)
		if err != nil {
			return err
		}
		if current == nil || *current != observed {
			return nil
		}
		if _, err := tx.Exec(`DELETE FROM routes WHERE host=? AND kind <> 'forward'`, observed.Host); err != nil {
			return err
		}
		if err := upsertRoute(tx, next, ""); err != nil {
			return err
		}
		if carriesAliases(next) {
			current, err = getRouteTx(tx, next.Host)
			if err != nil {
				return err
			}
			if err := carryAliasesTx(tx, *current, LayoutSibling(current.Host, current.Socket)); err != nil {
				return err
			}
		}
		changed = true
		return nil
	})
	return changed, err
}

func (r *Registry) ClearReplicaAssignment(observed Route, box string) error {
	if observed.Kind != "instance" || !observed.Provisioned || observed.Platform || observed.Canary || !observed.ValidReplicaProjection() || observed.HoldOp != "" || observed.Unit != "" || observed.Backing != "" || observed.Tunnel != "" || !observed.ReplicaContains(box) {
		return ErrReplicaAssignment
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "ClearReplicaAssignment", Observed: observed, Host: box}, nil)
		return err
	}
	return r.inImmediateTx(func(tx txer) error {
		rt, err := getRouteTx(tx, observed.Host)
		if err != nil {
			return err
		}
		if rt != nil && rt.IsForward() {
			return ErrForwardRow
		}
		if rt == nil || *rt != observed {
			return ErrReplicaAssignment
		}
		_, err = tx.Exec(`UPDATE routes SET fleet_boxes='',copies=0,replica_revision=0,replica_incarnation='',fleet_box=?,fleet_label=? WHERE host=? AND kind <> 'forward'`, box, box, observed.Host)
		return err
	})
}
