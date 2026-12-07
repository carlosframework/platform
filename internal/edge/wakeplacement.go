package edge

import (
	"bytes"
	"encoding/json"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// wakePlacementFields is a secondary view of additive placement evidence.
// It never changes the strict decoder or compatibility policy for holders.
type wakePlacementFields struct {
	generation   string
	capabilities []string
	configured   bool
	localDenied  bool
	headroom     boxchoice.Headroom
	valid        bool
}

// placementField keeps absence distinct from an explicit null or wrong type.
// Optional fields keep their caller-supplied defaults when absent.
func placementField[T any](raw json.RawMessage, dst *T) bool {
	return len(raw) == 0 || (!bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && json.Unmarshal(raw, dst) == nil)
}

func decodeWakePlacement(f edgesFileView) wakePlacementFields {
	p := wakePlacementFields{valid: true}
	role := "serve"
	var draining, drained, haDrained bool
	// Safety fields are read even when other evidence is invalid or stale.
	// draining is the box-level drain state (region HA §25.4 step 1) and
	// ha_drained its last step; drained is admission's.
	roleOK := placementField(f.Role, &role)
	drainingOK := placementField(f.Draining, &draining)
	drainedOK := placementField(f.Drained, &drained)
	haDrainedOK := placementField(f.HADrained, &haDrained)
	p.localDenied = !roleOK || !drainingOK || !drainedOK || !haDrainedOK || role != "serve" || draining || drained || haDrained || !f.HomeEligible()
	p.valid = roleOK && drainingOK && drainedOK && haDrainedOK
	p.valid = placementField(f.Generation, &p.generation) && p.valid
	var capabilities []json.RawMessage
	p.valid = placementField(f.Capabilities, &capabilities) && p.valid
	for _, raw := range capabilities {
		var capability string
		p.valid = placementField(raw, &capability) && p.valid
		p.capabilities = append(p.capabilities, capability)
	}
	p.valid = placementField(f.HibernationConfigured, &p.configured) && p.valid
	if len(f.Headroom) == 0 {
		return p
	}
	var h struct {
		MemFreeMiB   json.RawMessage `json:"mem_free_mib"`
		MemTotalMiB  json.RawMessage `json:"mem_total_mib"`
		DiskFreeMiB  json.RawMessage `json:"disk_free_mib"`
		DiskTotalMiB json.RawMessage `json:"disk_total_mib"`
		Awake        json.RawMessage `json:"awake"`
		Apps         json.RawMessage `json:"apps"`
	}
	if !placementField(f.Headroom, &h) {
		p.valid = false
		return p
	}
	p.valid = placementField(h.MemFreeMiB, &p.headroom.MemFreeMiB) && p.valid
	p.valid = placementField(h.MemTotalMiB, &p.headroom.MemTotalMiB) && p.valid
	p.valid = placementField(h.DiskFreeMiB, &p.headroom.DiskFreeMiB) && p.valid
	p.valid = placementField(h.DiskTotalMiB, &p.headroom.DiskTotalMiB) && p.valid
	p.valid = placementField(h.Awake, &p.headroom.Awake) && p.valid
	// Apps is advisory spread only. Bad maps never invalidate headroom.
	var apps map[string]json.RawMessage
	if placementField(h.Apps, &apps) {
		counts := make(map[string]int, len(apps))
		for app, raw := range apps {
			var n int
			if !placementField(raw, &n) {
				return p
			}
			if n > 0 {
				counts[app] = n
			}
		}
		p.headroom.Apps = counts
	}
	return p
}

func (p wakePlacementFields) compatible(now time.Time) bool {
	return p.valid && p.configured && slices.Contains(p.capabilities, boxchoice.Capability) && boxchoice.HeadroomFresh(p.generation, now)
}

func (p wakePlacementFields) candidate(f edgesFileView) boxchoice.Candidate {
	return boxchoice.Candidate{
		BoxID: f.Box, Region: f.Region, Generation: p.generation,
		MemFreeMiB: p.headroom.MemFreeMiB, MemTotalMiB: p.headroom.MemTotalMiB,
		DiskFreeMiB: p.headroom.DiskFreeMiB, DiskTotalMiB: p.headroom.DiskTotalMiB, Awake: p.headroom.Awake,
		RefusesGenerationsLock: slices.Contains(p.capabilities, boxchoice.RefusesGenerationsLockCapability),
	}
}

// wakeSnapshot projects one immutable fold for a local route. No membership,
// registry or signing-key reads are made on the request path.
func (m *homeMap) wakeSnapshot(rt registry.Route, now time.Time) boxchoice.WakeSnapshot {
	return m.dutySnapshot(rt, now, "")
}

func (m *homeMap) dutySnapshot(rt registry.Route, now time.Time, sidecarPlacement string) boxchoice.WakeSnapshot {
	out := boxchoice.WakeSnapshot{LocalDenied: rt.IsSidecar()}
	if m == nil {
		return out
	}
	out.Enabled = m.privateDial
	out.Self = m.self
	snap := m.snapshot()
	// Sorted keys make duplicate file evidence deterministic, as in foldHomes.
	keys := make([]string, 0, len(snap.files))
	for k := range snap.files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var own edgesFileView
	found := false
	for _, k := range keys {
		f := snap.files[k]
		if m.self != "" && f.Box == m.self {
			own = f
			found = true
		}
	}
	if !found {
		return out
	}
	p := decodeWakePlacement(own)
	out.LocalDenied = p.localDenied || !own.ServedPools.Serves(rt.Pool)
	if rt.IsSidecar() {
		out.LocalDenied = out.LocalDenied || !sidecarBoxEligible(own, rt, sidecarPlacement)
	}
	out.Region = own.Region
	// Missing identity declines toward Base. An empty placement is not missing
	// identity: it is the home region's placement scope (CARLOS_REGION unset,
	// published by omission), and peers must still match it exactly below.
	// An explicit null is malformed evidence, not the home scope.
	if own.placementNull || own.Region == "" || own.DataBucket == "" || own.SecretsKeyFP == "" || !p.compatible(now) {
		return out
	}
	out.Usable = true
	out.Running = make(map[string]boxchoice.Load)
	out.Peers = make(map[string]bool)
	reader := edgesfile.Reader{Box: m.self, Self: own.dialPoint(), SelfKnown: true, PrivateDial: m.privateDial}
	hasKey := len(signingKey(m.meshKeys())) > 0
	host, account := canonicalizeHopHost(rt.Host), release.RouteAccount(rt)
	// Collapse references using the same sorted last-file rule as the own file.
	files := make(map[string]edgesFileView, len(keys))
	for _, k := range keys {
		f := snap.files[k]
		files[f.Box] = f
	}
	refs := make([]string, 0, len(files))
	for ref := range files {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	for _, ref := range refs {
		f := files[ref]
		if ref == "" || f.placementNull || f.Region != own.Region || f.Placement != own.Placement || f.DataBucket != own.DataBucket || f.SecretsKeyFP != own.SecretsKeyFP {
			continue
		}
		fields := decodeWakePlacement(f)
		if !fields.compatible(now) {
			continue
		}
		out.Peers[ref] = true
		if fields.localDenied || !f.ServedPools.Serves(rt.Pool) {
			continue
		}
		if rt.IsSidecar() {
			if !sidecarBoxEligible(f, rt, sidecarPlacement) {
				continue
			}
		} else if ref != m.self {
			if !hasKey || reader.Dial(f.dialPoint()) == "" {
				continue
			}
			h, ok := f.Hosts[host]
			var replica bool
			if !ok || h.Role != edgeRoleHome || h.Alias || h.Wildcard || h.Account != account || h.App != rt.App || !placementField(h.Replica, &replica) || replica {
				continue
			}
		}
		out.Serving = append(out.Serving, fields.candidate(f))
		// The decoder creates fresh maps, so returned loads cannot mutate the fold.
		out.Running[ref] = boxchoice.Load{Hosts: fields.headroom.Awake, Apps: fields.headroom.Apps}
	}
	return out
}

// DutySnapshot uses the same per-host serving evidence as cold placement.
func (e *Edge) DutySnapshot(rt registry.Route) boxchoice.WakeSnapshot {
	return e.homes.Load().wakeSnapshot(rt, time.Now())
}

func sidecarBoxEligible(f edgesFileView, rt registry.Route, placement string) bool {
	if !rt.Provisioned || !rt.HA || rt.Socket != "" || rt.Addr != "" || rt.Tunnel != "" || rt.Replica || rt.Region != f.Placement || f.placementNull || !provision.ValidSidecarHost(rt.Host, rt.App, rt.Account) || !f.ServedPools.Serves(rt.Pool) {
		return false
	}
	switch placement {
	case provision.PlacementAny:
		return true
	case provision.PlacementNoInbound:
		var inbound bool
		return len(f.AcceptsInbound) > 0 && placementField(f.AcceptsInbound, &inbound) && !inbound
	default:
		return false
	}
}

func (e *Edge) SidecarDutySnapshot(rt registry.Route, placement string) boxchoice.WakeSnapshot {
	return e.homes.Load().dutySnapshot(rt, time.Now(), placement)
}
