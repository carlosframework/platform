package edge

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"github.com/carlosframework/platform/internal/unixdial"
)

const replicaProbePath = "/__carlos/replica-probe"
const replicaProbeTimeout = time.Second

// ReplicaHealth is the hub's current assignment-scoped health view.
type ReplicaHealth interface {
	Snapshot(host string) replicas.Snapshot
}

type copyProbeSource interface {
	ProbeCopy(context.Context, string) (replicas.Copy, error)
}

func (e *Edge) serveReplicaProbe(w http.ResponseWriter, r *http.Request, host string, rt registry.Route, authenticated bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !authenticated || r.Method != http.MethodGet || r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	source, ok := e.act.(copyProbeSource)
	if !ok || rt.Host != host || rt.Kind != "instance" || rt.FleetBoxes == "" || !rt.ReplicaContains(e.box) || rt.Hibernate || rt.HA {
		UnavailableHeader(w, "replica-probe-route", 2)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replicaProbeTimeout)
	defer cancel()
	initial, err := source.ProbeCopy(ctx, host)
	if err != nil || !e.replicaCopyMatches(initial, rt) {
		UnavailableHeader(w, "replica-probe-copy", 2)
		return
	}
	// A held leg is cancelled on stop or generation switch, without keeping
	// the instance awake or entering request accounting. Check awake first
	// so a sleeping or waking copy never enters the held-leg wait loop.
	leg, err := e.act.AdmitHeldLeg(ctx, rt)
	if err != nil {
		UnavailableHeader(w, "replica-probe-leg", 2)
		return
	}
	defer leg.Done()
	c, err := source.ProbeCopy(leg.Context(), host)
	if err != nil || !e.replicaCopyMatches(c, rt) || c.Generation != initial.Generation || c.Socket != initial.Socket {
		UnavailableHeader(w, "replica-probe-changed", 2)
		return
	}
	transport := &http.Transport{DisableKeepAlives: true, DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return unixdial.Checked(ctx, &net.Dialer{}, c.Socket)
		}}
	defer transport.CloseIdleConnections()
	probe, err := http.NewRequestWithContext(leg.Context(), http.MethodGet, "http://"+host+"/", nil)
	if err != nil {
		UnavailableHeader(w, "replica-probe-request", 2)
		return
	}
	// RoundTrip never follows redirects. A fresh request carries no visitor
	// credentials or probe marker, and bypasses every edge gate and cache.
	resp, probeErr := transport.RoundTrip(probe)
	if resp != nil {
		_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
		_ = resp.Body.Close()
		c.Healthy = probeErr == nil && replicas.HealthyStatus(resp.StatusCode)
	}
	after, err := source.ProbeCopy(leg.Context(), host)
	if err != nil || leg.Context().Err() != nil || !e.replicaCopyMatches(after, rt) || after.Generation != c.Generation || after.Socket != c.Socket || after.BootID != c.BootID || after.Version != c.Version || after.Digest != c.Digest {
		UnavailableHeader(w, "replica-probe-after", 2)
		return
	}
	if !c.Healthy {
		c.Reason = replicaFailed
	}
	c.ObservedAt = time.Now()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c)
}

func (e *Edge) replicaCopyMatches(c replicas.Copy, rt registry.Route) bool {
	fleet, ok := registry.FleetPlacement(rt.Region)
	return ok && c.Fleet == fleet && c.Host == rt.Host && c.Account != "" && c.Account == rt.Account && c.App != "" && c.App == rt.App && c.Box == e.box && rt.ReplicaContains(c.Box) && c.Incarnation == rt.ReplicaIncarnation && c.AssignmentRevision == rt.ReplicaRevision && c.State == "running" && c.BootID != "" && c.Generation != 0 && c.Version != "" && c.Digest != "" && c.Socket != ""
}

// The context mark alone also accompanies ordinary visitor traffic.
func replicaProbeAuthenticated(r *http.Request) bool {
	return tunnelclient.FromTunnel(r.Context()) && r.Header.Get(tunnelclient.ReplicaProbeHeader) == "1"
}
