package console

// The console's live view of each copy of a replicated instance (stateless
// replicas Plan 4, Task 3 as trimmed by R17). The hub is the console's own
// box: its edge probes every assigned copy once a second and serves the
// result on the agent's private snapshot socket (internal/host,
// replicahealth_linux.go). This file joins that reading to the instance
// records a caller already holds. It reads no bucket object and adds no
// cadence: one local socket read per page view or list call, and none at all
// when no record has more than one copy.
//
// Copy health shown to people comes from this reading only. The five-minute
// status report's copy evidence (status.BoxMetrics.ReplicaCopies) is history
// and is never read here, so a copy with no live reading is "unknown", never
// "running".

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// The copy states a view carries. Anything else a hub says reads unknown.
const (
	copyStateRunning = "running" // copy SR-4-C07
	copyStateDown    = "down"    // copy SR-4-C08
	copyStateFailed  = "failed"  // copy SR-4-C09
	copyStateUnknown = "unknown" // copy SR-4-C10
	copyStateMissing = "missing" // copy SR-4-C11
	// A copy that has never passed its health check, inside the hub's cap
	// (#1061). Older consoles read it unknown.
	copyStateStarting = "starting" // copy SR-6-C02
)

// restartCopiesRefusal refuses `carlos restart` for an app with more than
// one copy of an instance: the restart reaches every box on the same serial
// move, so it would cycle every copy at once. copy SR-4-C47
const restartCopiesRefusal = "this app runs more than one copy of an instance, so a restart would stop every copy at the same time. deploy a new build instead: its copies switch one box at a time"

// restartCopiesRefusalPage is restartCopiesRefusal as the app page's flash
// says it. copy SR-4-C48
const restartCopiesRefusalPage = "This app runs more than one copy of an instance, so a restart would stop every copy at the same time. Deploy a new build instead: its copies switch one box at a time."

// restartCopies is the restart doors' check (F2). Every box serving the app
// reads an app-wide restart on the same serial move, and a narrowed one by
// environment is matched by every box against its own routes, so either
// would cycle every copy of a replicated instance at once rather than one
// box at a time. It refuses while the app's copies setting is above 1, or
// while any record still holds more than one box, assigned or retiring, as
// it does while a count of 1 takes effect. An app that never set a count is
// one read (its config); only an app that did lists its records. Evidence
// that cannot be read refuses, and nothing is cycled.
func (s *Server) restartCopies(ctx context.Context, acct, app string) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusBadGateway, Msg: "could not request the restart — nothing was cycled; try again"}
	cfg, err := s.copiesDefault(ctx, acct, app)
	switch {
	case err != nil:
		log.Printf("console: restart %s/%s: copies setting: %v", acct, app, err)
		return unread
	case !cfg.explicit:
		return nil
	case appconfig.CopiesOf(&cfg.manifest) > 1:
		return &doorRefusal{Status: http.StatusConflict, Msg: restartCopiesRefusal}
	}
	recs, truncated, skipped, err := s.listRecordsComplete(ctx, acct, app, instanceListMax)
	if err != nil || truncated || len(skipped) > 0 {
		log.Printf("console: restart %s/%s: records: %v (truncated %v, unreadable %v)", acct, app, err, truncated, skipped)
		return unread
	}
	for _, rec := range recs {
		if a := rec.ReplicaAssignment; a != nil && len(a.Boxes)+len(a.Retiring) > 1 {
			return &doorRefusal{Status: http.StatusConflict, Msg: restartCopiesRefusal}
		}
	}
	return nil
}

// lockRestartCopies takes the exclusion every copies change takes
// (beginCopiesMutation: the app lock and the app-name lock), then asks
// restartCopies under it. On nil the caller holds the exclusion until it has
// published the restart, and must call unlock after: a copies change waits
// for it, so a count raised between the check and the publication cannot
// let every copy consume the restart. On a refusal nothing is held.
func (s *Server) lockRestartCopies(ctx context.Context, acct *Account, app string) (context.Context, func(), *doorRefusal) {
	ctx, unlock, ref := s.beginCopiesMutation(ctx, acct, app)
	if ref != nil {
		return ctx, func() {}, ref
	}
	if ref := s.restartCopies(ctx, acct.Sqid, app); ref != nil {
		unlock()
		return ctx, func() {}, ref
	}
	if s.restartHeld != nil {
		s.restartHeld()
	}
	return ctx, unlock, nil
}

// replicaHealthSocket is Plan 3's snapshot socket on the hub, the agent's
// (internal/host replicaHealthSocket). Only its path is shared: the console
// dials it and never chooses a path from data.
const replicaHealthSocket = "/run/carlos/.replicas/health.sock"

// errNoHubReading says the console has no live copy table: no agent on this
// box, a platform without the socket, or a socket this console may not use.
var errNoHubReading = errors.New("replica health: no hub reading")

// replicatedRecord reports whether rec has more than one copy. A copies=1
// record keeps its legacy view and costs no socket read.
func replicatedRecord(rec provision.Record) bool {
	a := rec.ReplicaAssignment
	return a != nil && a.Desired > 1
}

// desiredCopies is how many copies a replicated record asks for, else 0.
func desiredCopies(rec provision.Record) int {
	if !replicatedRecord(rec) {
		return 0
	}
	return rec.ReplicaAssignment.Desired
}

// replicaSnapshots is the hub's live copy table: the test hook when set,
// else the private socket.
func (s *Server) replicaSnapshots(ctx context.Context) (map[string]replicas.Snapshot, error) {
	if s.replicaHealth != nil {
		return s.replicaHealth(ctx)
	}
	return readReplicaHealthSocket(ctx, replicaHealthSocket)
}

// replicaViews is the live view of every record in recs with more than one
// copy, keyed by host. Each view has one copy per assigned box, in label
// order, then one "missing" copy per slot no box holds; it never invents a
// box label. A copy's state and health come from the hub's reading only when
// that reading names the record's own account, app, host, lifetime and
// assignment revision, and the copy's own fleet and box; otherwise the copy
// is unknown and not healthy. The views are always usable: err only says
// the hub could not be read, and every copy then reads unknown.
func (s *Server) replicaViews(ctx context.Context, recs []provision.Record) (map[string]replicas.Snapshot, error) {
	var want []provision.Record
	for _, rec := range recs {
		if replicatedRecord(rec) {
			want = append(want, rec)
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	live, err := s.replicaSnapshots(ctx)
	if err != nil {
		live = nil
	}
	out := make(map[string]replicas.Snapshot, len(want))
	for _, rec := range want {
		reading, ok := live[rec.Host]
		out[rec.Host] = replicaView(rec, reading, ok)
	}
	return out, err
}

// replicaViewsLogged is replicaViews for a read-only page or list: a hub
// that cannot be read is logged once per call, and every copy reads unknown.
func (s *Server) replicaViewsLogged(ctx context.Context, recs []provision.Record) map[string]replicas.Snapshot {
	views, err := s.replicaViews(ctx, recs)
	if err != nil {
		log.Printf("console: replica health: %v; copies read unknown", err)
	}
	return views
}

// replicaView joins one record to the hub's reading of its host.
func replicaView(rec provision.Record, live replicas.Snapshot, ok bool) replicas.Snapshot {
	a := rec.ReplicaAssignment
	inc, incErr := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	fleet, _ := registry.FleetPlacement(rec.Region)
	v := replicas.Snapshot{Host: rec.Host, Account: rec.Account, App: rec.App, Incarnation: inc, Revision: a.Revision, Desired: a.Desired}
	blank := replicas.Copy{Host: rec.Host, Account: rec.Account, App: rec.App, Fleet: fleet, Incarnation: inc, AssignmentRevision: a.Revision}
	var boxes []string
	if replicas.ValidateAssignment(*a) == nil {
		boxes = a.Boxes
	}
	joined := ok && incErr == nil && fleet != "" && live.Host == rec.Host && live.Account == rec.Account &&
		live.App == rec.App && live.Incarnation == inc && live.Revision == a.Revision
	byBox := map[string]replicas.Copy{}
	twice := map[string]bool{}
	if joined {
		for _, c := range live.Copies {
			if c.Host != rec.Host || c.Account != rec.Account || c.App != rec.App || c.Fleet != fleet ||
				c.Incarnation != inc || c.AssignmentRevision != a.Revision || !slices.Contains(boxes, c.Box) {
				continue
			}
			if _, seen := byBox[c.Box]; seen {
				twice[c.Box] = true
			}
			byBox[c.Box] = c
		}
	}
	for _, box := range boxes {
		c, ok := byBox[box]
		if !ok || twice[box] {
			// No reading for this copy, or two that disagree: unknown.
			c = blank
			c.Box, c.State = box, copyStateUnknown
		}
		c.Socket, c.BootID = "", ""
		switch c.State {
		case copyStateRunning, copyStateDown, copyStateFailed, copyStateStarting:
		default:
			c.State = copyStateUnknown
		}
		// Healthy only as the hub's verdict on a running copy.
		c.Healthy = c.Healthy && c.State == copyStateRunning
		if !c.Healthy && c.State == copyStateRunning {
			c.State = copyStateUnknown
		}
		v.Copies = append(v.Copies, c)
	}
	for i := len(boxes); i < a.Desired; i++ {
		c := blank
		c.State = copyStateMissing
		v.Copies = append(v.Copies, c)
	}
	return v
}

// copiesRunning is a view's running count: Desired minus the missing or
// unhealthy entries, never the number of assigned boxes.
func copiesRunning(v replicas.Snapshot) int {
	n := 0
	for _, c := range v.Copies {
		if c.Healthy && c.Box != "" {
			n++
		}
	}
	return min(n, v.Desired)
}

// copyVersions is the version each of a view's running copies serves, ""
// for one that names none. It has copiesRunning entries.
func copyVersions(v replicas.Snapshot) []string {
	var out []string
	for _, c := range v.Copies {
		if c.Healthy && c.Box != "" {
			out = append(out, c.Version)
		}
	}
	return out[:copiesRunning(v)]
}

// copiesUnknown is how many of a view's assigned copies have no live
// reading. A starting copy has no verdict yet either, so it counts here,
// never as down or failed (#1061).
func copiesUnknown(v replicas.Snapshot) int {
	n := 0
	for _, c := range v.Copies {
		if c.State == copyStateUnknown || c.State == copyStateStarting {
			n++
		}
	}
	return n
}

// replicaHealthWord is the instance-level health word of a replicated
// record, from its live view only: Running while any copy is healthy, Not
// responding when the hub reads every assigned copy down or failed, and
// otherwise that it cannot tell. A starting copy reads as an unknown one.
// A box report saying the instance is awake never makes it Running.
func replicaHealthWord(v replicas.Snapshot) string {
	if copiesRunning(v) > 0 {
		return "Running"
	}
	known := 0
	for _, c := range v.Copies {
		if c.State == copyStateDown || c.State == copyStateFailed {
			known++
		}
	}
	if known > 0 && copiesUnknown(v) == 0 {
		return "Not responding"
	}
	return healthUnknown
}
