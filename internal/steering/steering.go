// Package steering builds the desired DNS-steering state for the
// multi-region ingress design's Part 4 (docs/superpowers/specs/
// 2026-08-20-multi-region-ingress-design.md): a fold of steered routes
// (Route.Steering == "latency") across armed edges (boxes publishing a
// usable control/edges/<box>.json — EIP present, Region a real AWS
// region) into the Route53 latency A records the converger should want.
//
// Everything in this file is a PURE function: no AWS calls, no
// release.Store I/O, no registry writes. desiredState is table-testable
// with plain literals, by design — Task 5 (internal/steering/route53.go)
// is the only place an AWS SDK call is allowed to appear, and Task 6 wires
// this package into the host housekeeper. As of this task, nothing calls
// desiredState: it is SINGLE-BOX INERT, exactly like every other stage of
// this plan until its own wiring task lands.
package steering

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// A desiredRecord is one latency A record: name -> eip, keyed by the
// edge that serves it. SetIdentifier is the box label; Region is the
// edge's AWS region; HealthCheckRef ties it to the edge's check.
//
// Name is ALWAYS a trailing-dot FQDN (Route53's own wire shape,
// "app.example.com."). desiredState normalizes it exactly once, here —
// Task 5's converger must never re-normalize a Name, and must never treat
// a bare (dot-less) Name as anything but a bug upstream of this fold.
type desiredRecord struct {
	Name   string // fqdn, trailing-dot normalized
	EIP    string
	Box    string // SetIdentifier
	Region string // AWS region for latency routing
}

// edgesFileView is this package's own reader of internal/host's edgesFile
// wire shape (internal/host/edgesfile.go is the writer contract — schema
// v1, one flat object per box at control/edges/<box>.json). A separate
// declaration from internal/edge/homemap.go's own edgesFileView is
// deliberate, not an oversight: internal/steering depends on registry and
// release only (never internal/edge — the import direction the plan
// fixes for this task), and homemap.go's reader does not yet carry the
// Region field this fold needs (it is a Task 1 addition homemap.go has no
// consumer for). Hosts is deliberately absent: steering is any-edge-
// any-app (the spec's home-boxed-kinds-steer-via-backhaul rule), so this
// fold never needs to know which hosts an edge homes.
type edgesFileView struct {
	V      int    `json:"v"`
	Box    string `json:"box"`
	EIP    string `json:"eip"`
	Region string `json:"region,omitempty"`
}

// parseEdgesFileView decodes one box's edges file body into the fields
// this package needs. Pure — no store I/O — mirroring
// internal/edge/homemap.go's parseEdgesFile contract: V < 1 (no version
// field at all) is refused as not a file this reader understands; a
// HIGHER version is accepted, because the schema grows additively and a
// newer box's file still carries box/eip/region verbatim.
func parseEdgesFileView(body []byte) (edgesFileView, error) {
	var f edgesFileView
	if err := json.Unmarshal(body, &f); err != nil {
		return edgesFileView{}, fmt.Errorf("steering: parse edges file: %w", err)
	}
	if f.V < 1 {
		return edgesFileView{}, fmt.Errorf("steering: unversioned edges file")
	}
	return f, nil
}

// awsRegionPattern matches an AWS region name shape (e.g. "eu-west-1",
// "us-gov-west-1") — never a CARLOS placement code ("ie", "fleet/<name>").
// Task 1's RULED block (plan review catch, 2026-08-23): a bare non-empty
// check would let a placement code leak straight into a
// ChangeResourceRecordSets call, which Route53 would reject batch-wide.
// The gate matches SHAPE, never mere presence.
var awsRegionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)

// armedEdges filters edges to the set that can receive latency records:
// EIP present (there is an address to answer with) and Region matching
// the AWS-region shape. An edge failing either check is UNARMED for
// steering — logged once per edge, naming the bad value, so a leaking
// placement code (or a probe that never resolved) is loud rather than
// silently folded into a record nobody can trust. The result is sorted by
// Box so desiredState's output is deterministic regardless of input
// order (harmless for Route53, load-bearing for tests).
func armedEdges(edges []edgesFileView) []edgesFileView {
	out := make([]edgesFileView, 0, len(edges))
	for _, e := range edges {
		if e.EIP == "" {
			log.Printf("steering: edge %s unarmed: no EIP", e.Box)
			continue
		}
		if !awsRegionPattern.MatchString(e.Region) {
			log.Printf("steering: edge %s unarmed: region %q is not an AWS region (a CARLOS placement code cannot receive latency records)", e.Box, e.Region)
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Box < out[j].Box })
	return out
}

// steeredHosts filters routes to the concrete hosts eligible for a
// latency record:
//
//   - Steering must be exactly "latency" (provision.ValidSteering's own
//     vocabulary, not re-imported here — see the package doc for the
//     import-direction rule). "" is the common, unopted-in case and is
//     skipped silently; anything else is hand-written bucket state (a
//     value no door would ever write) and is skipped LOUDLY.
//   - The host must not be a wildcard row ("*.parent") — steering is
//     per-concrete-host (the spec's per-host DNS rule: a wildcard cannot
//     resolve to more than one A record set without per-request
//     knowledge Route53 does not have). Registry wildcard entries live in
//     route_aliases today, never in Route.Host, so this is a defensive
//     check, not a reachable one — kept anyway, loudly, per the plan.
//   - Pool must be "" (the shared pool). The console door and CLI already
//     refuse steering:"latency" on a pool-scoped route (Task 3); this
//     fold refuses it AGAIN, because a hand-edited bucket record can
//     still carry both — the door guards the write path, not the bucket.
//
// The result is sorted by Host for the same determinism armedEdges keeps.
func steeredHosts(routes []registry.Route) []registry.Route {
	out := make([]registry.Route, 0, len(routes))
	for _, r := range routes {
		switch r.Steering {
		case "":
			continue
		case "latency":
			// candidate — remaining checks below
		default:
			log.Printf("steering: route %s excluded: invalid steering value %q", r.Host, r.Steering)
			continue
		}
		if strings.HasPrefix(r.Host, "*.") {
			log.Printf("steering: route %s excluded: wildcard host cannot receive a per-host latency record", r.Host)
			continue
		}
		if r.Pool != "" {
			log.Printf("steering: route %s excluded: pool %q set (steering requires the shared pool)", r.Host, r.Pool)
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// fqdn normalizes host to a trailing-dot FQDN, Route53's own wire shape —
// exactly once, here, so every desiredRecord.Name downstream consumer
// (Task 5) never has to reason about whether a Name is already
// normalized.
func fqdn(host string) string {
	return strings.TrimSuffix(host, ".") + "."
}

// desiredState folds steered routes × armed edges. The steering
// hostname edge.<apps-domain> is ALWAYS present when any edge is
// armed (custom-domain CNAME target). Non-shared-pool routes are
// excluded defensively (the door refuses them; the bucket may not
// have) with a loud log.
//
// appsDomain empty with at least one armed edge is treated the same as
// any other missing input: no synthetic edge.<apps-domain> records are
// minted (there is no domain to build the hostname from), logged once —
// steered per-host records are unaffected either way.
func desiredState(routes []registry.Route, edges []edgesFileView, appsDomain string) []desiredRecord {
	armed := armedEdges(edges)
	if len(armed) == 0 {
		return nil
	}

	var out []desiredRecord

	if domain := strings.TrimSpace(strings.TrimSuffix(appsDomain, ".")); domain == "" {
		log.Printf("steering: no apps domain configured — the edge.<apps-domain> steering hostname is not minted this pass")
	} else {
		edgeHost := fqdn("edge." + domain)
		for _, e := range armed {
			out = append(out, desiredRecord{Name: edgeHost, EIP: e.EIP, Box: e.Box, Region: e.Region})
		}
	}

	for _, r := range steeredHosts(routes) {
		name := fqdn(r.Host)
		for _, e := range armed {
			out = append(out, desiredRecord{Name: name, EIP: e.EIP, Box: e.Box, Region: e.Region})
		}
	}

	return out
}
