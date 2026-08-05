package host

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// FleetBinding is the deployment-bucket object a fleet box publishes to say
// "as of BoundAt, Box (a status.Label) is the box currently serving Host".
// Fleet boxes are outbound-only — they dial the platform edge over a
// reverse tunnel and can never write the platform box's registry directly
// (customer-fleets design spec, "Routing to N boxes: the lease stamp") — so
// this bucket object is the ONLY channel a fleet box has to tell the
// platform which of its boxes currently holds a given hostname's lease.
// ReconcileFleetBindings is the platform-side reader that turns it back
// into registry.Route.FleetBox.
type FleetBinding struct {
	Host    string `json:"host"`
	Fleet   string `json:"fleet"`
	Box     string `json:"box"`      // status.Label of the holding box
	BoundAt int64  `json:"bound_at"` // unix seconds
}

// fleetBindingKey is the one place the object's key is spelled, shared by
// the writer and the reader below: fleets/<fleet>/bindings/<host>.json,
// ABSOLUTE in the deployment bucket.
//
// Deliberately not routed through release.NewPrefixStore's
// CARLOS_STATUS_PREFIX rebasing: that wrapper exists so a fleet box's own
// status/metrics/alerts heartbeats land under its private
// "fleets/<name>/" corner instead of the platform's shared paths — but a
// binding is not a heartbeat, it is a cross-box MESSAGE the platform box
// must read back, and it already carries its own fleet name (b.Fleet) in
// the struct. Both WriteFleetBinding and ReconcileFleetBindings take an
// UNPREFIXED release.Store and compute this absolute key themselves, so
// there is exactly one key format to keep in sync, and a fleet box's own
// CARLOS_STATUS_PREFIX (which does apply to its status/metrics stores) has
// no bearing on where its bindings land.
func fleetBindingKey(fleet, host string) string {
	return path.Join("fleets", fleet, "bindings", host+".json")
}

// WriteFleetBinding publishes b to the deployment bucket, replacing whatever
// is currently at its key (create-or-replace). s must be an UNPREFIXED
// store handle — see fleetBindingKey's doc comment. The read-etag-then-Put
// dance mirrors status.WriteBox exactly, and for the same reason: a box
// republishes to the SAME key on every wake and once more at startup, so a
// bare create-only Put (ifMatch "") would fail every write after the first
// with ErrCASConflict.
func WriteFleetBinding(ctx context.Context, s release.Store, b FleetBinding) error {
	body, err := json.Marshal(b)
	if err != nil {
		return err
	}
	key := fleetBindingKey(b.Fleet, b.Host)
	etag, err := currentBindingEtag(ctx, s, key)
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
		// Lost the race against a concurrent republish (another wake, or the
		// startup pass, writing the same key) — re-read once and retry, the
		// same single-retry contract status.WriteBox uses.
		etag, err = currentBindingEtag(ctx, s, key)
		if err != nil {
			return err
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			return err
		}
	}
	return nil
}

// currentBindingEtag reads key's current etag for a replace-only Put,
// folding "doesn't exist yet" into "" (create-only) — the same convention
// status.currentEtag and metrics' currentAlertEtag each carry locally rather
// than sharing.
func currentBindingEtag(ctx context.Context, s release.Store, key string) (string, error) {
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return etag, nil
}

// ReconcileFleetBindings is the platform-side half of fleet routing: list
// every fleet's fleets/<fleet>/bindings/*.json object, and for each host
// whose newest binding names a fleet box THIS platform box doesn't already
// have stamped, call registry.SetFleetBox to catch it up.
//
// s must be an UNPREFIXED store handle (see fleetBindingKey) — this walks
// the same absolute "fleets/" keys WriteFleetBinding writes, and is only
// ever called on platform boxes, which never set CARLOS_STATUS_PREFIX in
// the first place.
//
// Newest BoundAt wins when more than one fleet's binding names the same
// host — a bare hostname collision across fleets should never happen in
// practice, but nothing enforces it at the bucket layer, so ties are broken
// deterministically rather than by map/listing order. A host with NO
// binding object at all (a non-fleet route, or a fleet route this platform
// box hasn't heard from yet) is left completely alone — this function only
// ever calls SetFleetBox for a host it found a binding for.
//
// Corrupt objects and per-key read failures are logged and skipped, never
// fatal — the loadBoxes precedent (internal/status/fleet.go:197-216): one
// bad binding must not blank out routing for every other fleet host. A
// missing route (the binding names a host this platform box doesn't carry)
// is silently skipped too — it isn't this platform box's route to stamp.
func ReconcileFleetBindings(ctx context.Context, s release.Store, reg *registry.Registry) error {
	fleetDirs, err := s.ListDirs(ctx, "fleets/")
	if err != nil {
		return err
	}
	best := make(map[string]FleetBinding)
	for _, dir := range fleetDirs {
		keys, err := s.List(ctx, dir+"bindings/")
		if err != nil {
			log.Printf("host: fleet bindings: list %s: %v", dir, err)
			continue
		}
		for _, key := range keys {
			body, _, err := s.Get(ctx, key)
			if err != nil {
				log.Printf("host: fleet bindings: skipping %s: read failed: %v", key, err)
				continue
			}
			var b FleetBinding
			if err := json.Unmarshal(body, &b); err != nil {
				log.Printf("host: fleet bindings: skipping %s: corrupt binding: %v", key, err)
				continue
			}
			if cur, ok := best[b.Host]; !ok || b.BoundAt > cur.BoundAt {
				best[b.Host] = b
			}
		}
	}
	for host, b := range best {
		rt, err := reg.Get(host)
		if err != nil {
			log.Printf("host: fleet bindings: read route %s: %v", host, err)
			continue
		}
		if rt == nil || rt.FleetBox == b.Box {
			continue
		}
		if err := reg.SetFleetBox(host, b.Box); err != nil {
			log.Printf("host: fleet bindings: stamp %s -> %s: %v", host, b.Box, err)
		}
	}
	return nil
}

// fleetBindingHook builds the activator's OnWake hook for a fleet box: on
// every successful wake, publish a FleetBinding naming this box as the
// current holder. activator.Service already invokes OnWake in its own
// goroutine (see activator.go's wake), so this function runs off the wake
// path entirely — a slow or failing bucket Put can never delay or fail a
// request. Errors are logged only: a binding is eventually-consistent by
// design (the design spec's failure sequence — box goes dark, heartbeat
// ages, lease expires, the next request wakes a surviving box, which
// restamps — is exactly the fallback that covers a dropped write here).
func fleetBindingHook(store release.Store, fleet, box string) func(host string) {
	return func(host string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		b := FleetBinding{Host: host, Fleet: fleet, Box: box, BoundAt: time.Now().Unix()}
		if err := WriteFleetBinding(ctx, store, b); err != nil {
			log.Printf("agent: fleet binding for %s: %v", host, err)
		}
	}
}

// publishResidentFleetBindings runs once at fleet-box agent startup: every
// route already present in this box's local registry gets a binding
// written immediately, without waiting for an activator wake. Two gaps this
// closes that a wake-only publish would miss:
//   - an agent restart discards activator.Service's in-memory entries, but
//     an already-running exec child (or a unit-backed tenant) keeps serving
//     — its host would otherwise have no fresh binding until its NEXT idle
//     wake, which may be a long time coming, or never for an always-awake
//     sidecar host;
//   - a route that isn't activator-managed at all (Hibernate unset, or a
//     unit-backed Backing) never goes through activator.wake in the first
//     place, so it would never get a binding published any other way.
//
// Best-effort and non-fatal per host: a failed List aborts the whole pass
// (logged; the next restart tries again), but one host's write failure does
// not stop the rest of the pass from covering everyone else.
func publishResidentFleetBindings(store release.Store, fleet, box string, reg *registry.Registry) {
	routes, err := reg.List()
	if err != nil {
		log.Printf("agent: fleet bindings startup pass: list routes: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now().Unix()
	for _, rt := range routes {
		b := FleetBinding{Host: rt.Host, Fleet: fleet, Box: box, BoundAt: now}
		if err := WriteFleetBinding(ctx, store, b); err != nil {
			log.Printf("agent: fleet binding for %s: %v", rt.Host, err)
		}
	}
}
