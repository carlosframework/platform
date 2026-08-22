package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The multi-region ingress spec (2026-08-20, Part 3, closes the design half
// of #238): every platform box publishes what it homes so any edge can fold
// the fleet's per-box files into a deployment-wide host→home map. v1 writes
// only `role: "home"` — the anticipated read-local role values are Task 3's
// concern, not this file's.
func edgesFileKey(box string) string { return "control/edges/" + box + ".json" }

// edgeHost is the per-host entry in edgesFile.Hosts. An object, not a bare
// string, is deliberately load-bearing: it is read-local anticipation —
// Task 3's mirror and later roles (e.g. a "read" role) need somewhere to
// grow into without a wire-shape break.
type edgeHost struct {
	Role string `json:"role"`
}

// edgesFile is the wire shape at edgesFileKey(box), schema v1 (spec Part 3):
//
//	{"v":1,"box":"annie-welding","eip":"99.81.104.219","generation":"2026-08-22T09:00:00Z","hosts":{"app.example.com":{"role":"home"}}}
type edgesFile struct {
	V          int                 `json:"v"`
	Box        string              `json:"box"`
	EIP        string              `json:"eip"`
	Generation string              `json:"generation"`
	Hosts      map[string]edgeHost `json:"hosts"`
}

// edgesFilePass builds this box's edges file from the routes currently in
// reg (every row this box serves, ALL kinds — the serving-class split
// belongs to the reader, Task 3, not to this writer) and publishes it at
// edgesFileKey(box) when it changed.
//
// The change gate is the marshaled body WITH Generation cleared: Generation
// is a fresh RFC3339 stamp every pass, so comparing the full body would
// write on every tick even when the box's homed hosts and EIP are
// identical — a timestamp-only refresh is not a change worth a bucket
// write. *last holds the previous pass's gate body (also Generation-
// cleared) and is updated only after a successful write, mirroring
// registrySnapshotPass's *lastFP contract.
//
// eip may be "" (readPublicIP's "unknown" case, e.g. not on EC2 or IMDS
// disabled) — the file is still published, with `"eip":""`, so the DR
// runbook's hosts list never depends on IMDS working.
func edgesFilePass(ctx context.Context, s release.Store, reg *registry.Registry, box, eip string, last *[]byte) error {
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("edges: list: %w", err)
	}
	hosts := make(map[string]edgeHost, len(routes))
	for _, r := range routes {
		hosts[r.Host] = edgeHost{Role: "home"}
	}

	f := edgesFile{V: 1, Box: box, EIP: eip, Hosts: hosts}
	gate, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("edges: marshal: %w", err)
	}
	if bytes.Equal(gate, *last) {
		return nil
	}

	f.Generation = time.Now().UTC().Format(time.RFC3339)
	body, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("edges: marshal: %w", err)
	}
	if err := putReplacing(ctx, s, edgesFileKey(box), body); err != nil {
		return err
	}
	*last = gate
	return nil
}

// edgesFileLoop publishes this box's edges file every 5 minutes + jitter —
// the same cadence and arming site as registrySnapshotLoop (home moves are
// placement events, not per-request events; the backhaul hop's stale-map
// 503 + converge heals faster than this loop could anyway). Platform-box
// job, retentionLoop's rules: skipped on fleet boxes, disabled with a log
// line when there is no deployment bucket. Single-box deployments: the file
// is published and nothing reads it yet — inert until Task 3's mirror
// ships.
func edgesFileLoop(reg *registry.Registry) {
	ctx := context.Background()
	if shouldSkipPublisherElection(os.Getenv) {
		log.Printf("agent: edges file loop is a platform-box job — skipped on a fleet box")
		return
	}
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: edges file loop disabled: %v", err)
		return
	}
	box := metricsBoxLabel(os.Getenv, readMachineID())
	log.Printf("agent: edges file loop armed (5min + jitter, %s)", edgesFileKey(box))
	var last []byte
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)
		eip := readPublicIP()
		if err := edgesFilePass(ctx, store, reg, box, eip, &last); err != nil {
			log.Printf("agent: edges file pass: %v", err)
		}
	}
}
