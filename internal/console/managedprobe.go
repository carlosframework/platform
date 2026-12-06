package console

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/managedboot"
)

// The storage and router_probe readiness checks of a managed box (managed
// fleets 2b-2 Task 5), bridged into managedExtraChecks.
//
// One probe per call: the console signs a fresh request with the mesh key
// (the edge's signing rule over its mirrored keys) and POSTs it to the fleet
// hub's probe door, which sends it down the box's own channel and nowhere
// else (internal/edge's fleetprobe.go). router_probe passes only on a 200
// whose X-Carlos-Probe-Channel names that exact channel and whose reply
// echoes the request's fleet, label, op and nonce. The heartbeat never
// passes either check (ledger ruling C4): every box of a fleet can write
// every other box's status object, but none can answer on another box's
// channel. storage passes only on such a reply, when the box proved its
// bucket with an access key the console delivered to this fleet, and has
// installed the fleet's registered secrets key.
//
// The probe costs the hub one request and the box three fleet-bucket
// requests. The worker reaches it at most once a minute per enrolled box
// (the LastHeartbeatAt attempt budget) and never for a ready or failed box;
// Checks itself refuses any box that is not enrolled or publishing. Every
// failure to learn anything is a pending check with no error, so 2a's
// "pending unless pass" applies.

// managedProbeTimeout bounds one probe, hub and box included.
const managedProbeTimeout = 10 * time.Second

// COPY: readiness reasons await controller copy review.
const (
	managedProbeRouterWaiting   = "waiting for the box to answer a probe through its own tunnel"                         // COPY
	managedProbeRouterNoTunnel  = "the fleet hub has no tunnel to this box right now"                                    // COPY
	managedProbeRouterBadAnswer = "the box did not answer the probe correctly"                                           // COPY
	managedProbeRouterNoHub     = "the console could not reach the fleet hub"                                            // COPY
	managedProbeStorageWaiting  = "waiting for the box to answer a storage probe"                                        // COPY
	managedProbeStorageFailed   = "the box could not write, read back and delete a test object in the fleet bucket (%s)" // COPY
	managedProbeKeyNotDelivered = "the box is using an access key that was not delivered to this fleet"                  // COPY
	managedProbeKeyUnconfirmed  = "waiting to confirm the box's access key"                                              // COPY
	managedProbeNoSecretsKey    = "waiting for the box to install the fleet's secrets key"                               // COPY
	managedProbeNoFleetKey      = "waiting for the fleet's secrets key to be registered"                                 // COPY
	managedProbeWrongSecretsKey = "the box's secrets key is not the fleet's registered key"                              // COPY
)

type managedProbeChecks struct {
	s      *Server
	url    string
	client *http.Client
}

// managedExtraFor is the storage and router readiness bridge, built from
// the live server it probes for. With no hub host there is nothing to probe
// through, and the result is a true nil interface (never a typed nil), so
// both checks stay pending. NewServer sets s.managedExtra from it.
func managedExtraFor(s *Server) managedExtraChecks {
	if s.cfg.TunnelHost == "" {
		return nil
	}
	return newManagedProbeChecks(s)
}

// newManagedProbeChecks is the bridge for s, probing through the hub at
// s.cfg.TunnelHost. It follows no redirect.
func newManagedProbeChecks(s *Server) *managedProbeChecks {
	return &managedProbeChecks{
		s:   s,
		url: "https://" + s.cfg.TunnelHost + edge.FleetProbePath,
		client: &http.Client{
			Timeout:       managedProbeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Checks implements managedExtraChecks. A publishing box is probed too:
// when its passing checks have gone stale before the ready object was
// written, the worker's refreshManagedPublication observes it again
// (within the same once-a-minute attempt budget) before a new PUT.
func (p *managedProbeChecks) Checks(ctx context.Context, b managedBox) (storage, router managedCheck, err error) {
	storage = managedCheck{State: "pending", Reason: managedProbeStorageWaiting}
	router = managedCheck{State: "pending", Reason: managedProbeRouterWaiting}
	if p.s.cfg.HostClaim || (b.State != "enrolled" && b.State != "publishing") {
		return storage, router, nil
	}
	reply, why := p.probe(ctx, b)
	if why != "" {
		router.Reason = why
		return storage, router, nil
	}
	router = managedCheck{State: "pass"}
	return p.storage(ctx, b, reply), router, nil
}

// probe sends one signed request and returns the reply only when the hub
// attests b's own channel and the reply echoes the request exactly; else
// the router reason for what went wrong.
func (p *managedProbeChecks) probe(ctx context.Context, b managedBox) (managedboot.ProbeReply, string) {
	none := managedboot.ProbeReply{}
	current, next := p.s.edgeProofKeys(ctx)
	nonce, err := managedboot.NewProbeNonce()
	if err != nil {
		return none, managedProbeRouterWaiting
	}
	req := managedboot.ProbeRequest{Fleet: b.Fleet, Label: b.Label, Op: b.OpID, Nonce: nonce, Storage: true}
	body, err := managedboot.EncodeProbeRequest(req)
	if err != nil {
		return none, managedProbeRouterWaiting
	}
	channel := req.Channel()
	auth := edge.SignFleetProbe(current, next, channel, body, time.Now())
	if auth == "" {
		return none, managedProbeRouterWaiting
	}
	ctx, cancel := context.WithTimeout(ctx, managedProbeTimeout)
	defer cancel()
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return none, managedProbeRouterWaiting
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set(edge.FleetProbeAuthHeader, auth)
	resp, err := p.client.Do(hr)
	if err != nil {
		return none, managedProbeRouterNoHub
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusServiceUnavailable:
		return none, managedProbeRouterNoTunnel
	case http.StatusBadGateway:
		return none, managedProbeRouterBadAnswer
	}
	attested := resp.Header.Values(edge.FleetProbeChannelHeader)
	if resp.StatusCode != http.StatusOK || len(attested) != 1 || attested[0] != channel {
		return none, managedProbeRouterWaiting
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, managedboot.MaxProbeReply+1))
	if err != nil || len(raw) > managedboot.MaxProbeReply {
		return none, managedProbeRouterWaiting
	}
	reply, err := managedboot.ParseProbeReply(raw)
	if err != nil || !reply.Echoes(req) {
		return none, managedProbeRouterWaiting
	}
	return reply, ""
}

// storage judges an authentic reply's storage half.
func (p *managedProbeChecks) storage(ctx context.Context, b managedBox, reply managedboot.ProbeReply) managedCheck {
	if !reply.Storage.OK {
		return managedCheck{State: "fail", Reason: fmt.Sprintf(managedProbeStorageFailed, reply.Storage.Code)}
	}
	delivered, err := p.s.store.managedDeliveredKeys(ctx, b.Fleet, b.Account)
	if err != nil {
		return managedCheck{State: "pending", Reason: managedProbeKeyUnconfirmed}
	}
	if !slices.Contains(delivered, reply.Storage.KeyID) {
		return managedCheck{State: "fail", Reason: managedProbeKeyNotDelivered}
	}
	if reply.SecretsKeyFP == "" {
		return managedCheck{State: "pending", Reason: managedProbeNoSecretsKey}
	}
	reg := p.s.store.managedRegistry
	if reg == nil {
		return managedCheck{State: "pending", Reason: managedProbeNoFleetKey}
	}
	fleet, err := reg.GetFleetContext(ctx, b.Fleet)
	if err != nil || fleet == nil || !fleet.Managed || fleet.Account != b.Account || fleet.SecretsKeyFP == "" {
		return managedCheck{State: "pending", Reason: managedProbeNoFleetKey}
	}
	if fleet.SecretsKeyFP != reply.SecretsKeyFP {
		return managedCheck{State: "fail", Reason: managedProbeWrongSecretsKey}
	}
	return managedCheck{State: "pass"}
}

// managedHoldSender is the production managedHolder (managed fleets 2c-lite
// Task 4, Paul's rule 21): the readiness probe's path and client rules for
// the box's hold. The hold is signed with the console's release key, which
// the box's root verifies against its own identity, and MAC'd with the
// mesh key in the hold's own domain for the hub. The hub forwards it down
// the box's own channel only, and nothing it says is a proof.
type managedHoldSender struct {
	s      *Server
	url    string
	client *http.Client
}

// newManagedHoldSender is the hold sender for s, through the hub at
// s.cfg.TunnelHost; with no hub host it is a true nil interface, and no
// hold is ever sent (a removal then stops hold_unconfirmed). NewServer
// sets s.managedHold from it.
func newManagedHoldSender(s *Server) managedHolder {
	if s.cfg.TunnelHost == "" {
		return nil
	}
	return &managedHoldSender{
		s:   s,
		url: "https://" + s.cfg.TunnelHost + edge.FleetHoldPath,
		client: &http.Client{
			Timeout:       managedProbeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// SendHold implements managedHolder: one POST of b's signed hold, issued at
// now (UTC). ok only for a 200 whose single X-Carlos-Probe-Channel is b's
// channel and whose body parses strictly as a reply naming b's fleet, label
// and op; committed is that reply's hold id. Anything else (no hub, 401,
// 404 or 502 from a box without the hold branch, 503, a mismatch) is not
// ok, with no reason kept.
func (h *managedHoldSender) SendHold(ctx context.Context, b managedBox, now time.Time) (string, bool) {
	if h.s.cfg.HostClaim || b.Removal == nil {
		return "", false
	}
	rec := managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: b.Fleet, Label: b.Label, Op: b.OpID,
		HoldID: b.Removal.HoldID, DrainStart: b.Removal.DrainStart, IssuedAt: now.UTC()}
	wire, err := managedboot.SignHold(h.s.cfg.Key, rec)
	if err != nil {
		return "", false
	}
	current, next := h.s.edgeProofKeys(ctx)
	channel := rec.Channel()
	auth := edge.SignFleetHold(current, next, channel, wire, time.Now())
	if auth == "" {
		return "", false
	}
	// The hold is one-way, so it is never posted at or after the removal's
	// WaitUntil (Astra branch r3 P3-1): the clock is read afresh after the
	// attempt write, the row reload and the key fetch, just before the POST,
	// and the request may run only for the wait that is left.
	at := h.s.managedCurrentTime(ctx, now)
	if at.Before(now) {
		at = now
	}
	left := b.Removal.WaitUntil.Sub(at)
	if left <= 0 {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, min(managedProbeTimeout, left))
	defer cancel()
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(wire))
	if err != nil {
		return "", false
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set(edge.FleetProbeAuthHeader, auth)
	resp, err := h.client.Do(hr)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	attested := resp.Header.Values(edge.FleetProbeChannelHeader)
	if resp.StatusCode != http.StatusOK || len(attested) != 1 || attested[0] != channel {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, managedboot.MaxProbeReply+1))
	if err != nil || len(raw) > managedboot.MaxProbeReply {
		return "", false
	}
	reply, err := managedboot.ParseHoldReply(raw)
	if err != nil || !reply.Answers(rec) {
		return "", false
	}
	return reply.HoldID, true
}
