package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// Deploy status and refusal text for a replicated deploy (stateless
// replicas Plan 4). Every string is a pending row of the series copy deck.
const (
	// copy SR-4-C35
	replicaDeployPending = "release pending"
	// copy SR-4-C36
	replicaDeployReleasing = "release running"
	// copy SR-4-C38
	replicaDeployUnknown = "release result unknown"
	// copy SR-4-C15
	replicaDeployFailed = "the release command failed, so no copy switched to the new build"
	// copy SR-4-C18
	replicaDeploySwapping = "release complete. copies are switching one box at a time"
	// copy SR-4-C39
	replicaDeployBootstrap = "release complete. no copy was running, so the first copy is starting on its own"
	// copy SR-4-C17
	replicaDeploySwitching = "switching %s to %s"
	// copy SR-4-C16
	replicaDeployHalted = "this copy's switch has not been confirmed. other copies keep serving and the deploy is stopped"
	// copy SR-4-C37
	replicaDeployDone = "deploy complete"
	// copy SR-4-C46
	replicaDeployWorkersFailed = "the new build's workers failed on %s, so the deploy stopped. other copies keep serving"
	// copy SR-4-C79
	replicaDeployWebFailed = "the new build stopped working on %s after its switch, so the deploy stopped. other copies keep serving"
)

// replicaDeployStatus is the one-line deploy state of a record with a copy
// assignment, or "" for a record whose deploys do not switch box by box.
func replicaDeployStatus(rec provision.Record) string {
	d := rec.ReplicaDeploy
	if rec.ReplicaAssignment == nil || d == nil {
		return ""
	}
	switch d.Phase {
	case "pending":
		return replicaDeployPending
	case "releasing":
		return replicaDeployReleasing
	case "unknown":
		return replicaDeployUnknown
	case "failed":
		return replicaDeployFailed
	case "done":
		return replicaDeployDone
	case "released":
		switch {
		case d.Swap.Halted && d.Swap.WebFailed != "":
			return fmt.Sprintf(replicaDeployWebFailed, d.Swap.WebFailed)
		case d.Swap.Halted && d.Swap.WorkersFailed != "":
			return fmt.Sprintf(replicaDeployWorkersFailed, d.Swap.WorkersFailed)
		case d.Swap.Halted:
			return replicaDeployHalted
		case d.Swap.ActiveBox != "":
			return fmt.Sprintf(replicaDeploySwitching, d.Swap.ActiveBox, d.Target.Version)
		case d.Swap.Bootstrap:
			return replicaDeployBootstrap
		}
		return replicaDeploySwapping
	}
	return ""
}

// handleReplicaDeploy is POST /api/fleet/replicas/{account}/{app}/{host}/deploy:
// the swap transitions after a passed release. It authenticates the box as
// handleReplicaRelease does, then writes one typed transition under the
// record lock. Coordinator ops need the box's live term; an ack is
// authenticated as the permit's box by the writer. Only boxes at
// StatelessReplicasFloor call it; /release stays for copies=1.
func (s *Server) handleReplicaDeploy(w http.ResponseWriter, r *http.Request) {
	rec, box, _, ok := s.replicaFleetRecord(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Incarnation string `json:"incarnation"`
		replicas.DeployChange
	}
	// The order comes from the console's roster, never from the payload.
	if !replicaPayload(r, &req) || (req.Box != "" && req.Box != box) || len(req.Order) != 0 || req.Bootstrap {
		http.NotFound(w, r)
		return
	}
	req.Box = box
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: req.Incarnation}
	var result *provision.Record
	unauthorized := false
	changed := false
	err := s.withRecordLock(id.Account, id.App, func() error {
		current, _, proof, ok := s.replicaFleetRecord(r)
		if !ok {
			unauthorized = true
			return replicas.ErrFenced
		}
		change := req.DeployChange
		if change.Op != "ack" && (current.Coordinator == nil || current.Coordinator.Box != box || current.Coordinator.Term != change.Term) {
			return replicas.ErrFenced
		}
		if change.Op == "order" {
			var err error
			if change.Order, change.Bootstrap, err = s.replicaDeployOrder(r.Context(), *current, box); err != nil {
				return err
			}
		}
		var err error
		result, err = provision.SetRecordReplicaDeploy(r.Context(), s.cfg.Releases, id, change.Revision, change, time.Now(), proof...)
		if err == nil {
			changed = result.RecordSeq != current.RecordSeq
		}
		return err
	})
	if unauthorized {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrInvalid) {
			status = http.StatusConflict
		}
		jsonError(w, status, replicaReleaseChanged)
		return
	}
	if changed {
		s.bumpSerial(r.Context())
	}
	writeJSON(w, http.StatusOK, result.ReplicaDeploy)
}

// replicaDeployOrder is the swap order: the record's assigned boxes that
// the fleet roster lists as active and whose heartbeat is fresh
// (fleetBoxView.Fresh, as replicaMemberLost judges a member), in label
// order. A box already down, or active but silent, is left out and gets no
// permit; the coordinator keeps its normal place. With no such box the
// coordinator's own copy starts first, alone, as a bootstrap. Heartbeats
// that cannot be read whole refuse.
func (s *Server) replicaDeployOrder(ctx context.Context, rec provision.Record, coordinator string) ([]string, bool, error) {
	a := rec.ReplicaAssignment
	fleet, ok := registry.FleetPlacement(rec.Region)
	if a == nil || !ok || s.cfg.Releases == nil {
		return nil, false, replicas.ErrFenced
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return nil, false, err
	}
	boxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return nil, false, err
	}
	var views []fleetBoxView
	for _, b := range boxes {
		if b.Status == "active" && a.Contains(b.Label) {
			views = append(views, fleetBoxViewOf(b))
		}
	}
	hbs, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil {
		return nil, false, err
	}
	if !complete {
		return nil, false, replicas.ErrFenced
	}
	joinBeats(views, hbs, time.Now())
	var order []string
	for _, v := range views {
		if v.Fresh {
			order = append(order, v.Label)
		}
	}
	slices.Sort(order)
	order = slices.Compact(order)
	if len(order) == 0 {
		if !a.Contains(coordinator) {
			return nil, false, replicas.ErrFenced
		}
		return []string{coordinator}, true, nil
	}
	return order, false, nil
}

// hostReplicaRetryTargets is the read-only half of `carlos instances
// retry` and the instance page's Retry for a replicated release (R1): it
// refuses an open switch, or a record it cannot read, before anything is
// written or signed.
func (s *Server) hostReplicaRetryTargets(ctx context.Context, acct, app, host, build string) ([]provision.Record, error) {
	rec, _, err := s.readRecord(ctx, acct, app, host)
	if err != nil {
		return nil, err
	}
	return provision.ReplicaRetryTargets([]provision.Record{*rec}, nil, "", build, "")
}

// channelReplicaRetryTargets is the read-only half of `carlos promote
// --retry`: every instance on channel whose replicated attempt for build
// this request would retry. It reads the whole app strictly: a record that
// cannot be read or decoded refuses the request. The caller holds the app
// lock.
func (s *Server) channelReplicaRetryTargets(ctx context.Context, acct, app, channel, build, request string) ([]provision.Record, error) {
	recs, unreadable, err := s.listRecordsStrict(ctx, acct, app, math.MaxInt)
	if err != nil {
		return nil, provision.ErrReplicaRetryUnreadable
	}
	return provision.ReplicaRetryTargets(recs, unreadable, channel, build, request)
}

// armReplicaRetriesLocked writes the retry intent of request once the
// door's own preconditions passed and before any box is told. Running the
// same request again finishes a partly written one. The caller holds the
// app lock.
func (s *Server) armReplicaRetriesLocked(ctx context.Context, targets []provision.Record, request string) error {
	return provision.RequestReplicaRetries(ctx, s.cfg.Releases, targets, request)
}

// promoteRetryRequest is the key of one `carlos promote --retry` request:
// the CLI's request_id for this channel and version, so the CLI's resend of
// the same request finishes it rather than starting another; without one,
// a fresh key.
func promoteRetryRequest(channel, version, requestID string) string {
	if requestID == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		return "promote:" + hex.EncodeToString(b[:])
	}
	sum := sha256.Sum256([]byte(channel + "\x00" + version + "\x00" + requestID))
	return "promote:" + hex.EncodeToString(sum[:16])
}
