package host

// Linked deployments slice 1, Task 3 (spec §6.2, §6.8): a link-placed
// forward row is served on the hub only, so the hub's edges file publishes
// its host for backhaul exactly as it does a fleet row's, from the same
// verdict the hub's Reload serves by (link owners included).

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	elLinkID   = "0123456789ab"
	elLinkHost = "notes.bah.example.com"
)

func elLinkWorld(t *testing.T) *registry.Registry {
	t.Helper()
	reg := fpRegistry(t)
	if applied, err := reg.PutLinkChannel(registry.LinkChannel{LinkID: elLinkID, Account: fpOwner,
		TokenHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Status: "active", Generation: 1}); err != nil || !applied {
		t.Fatalf("PutLinkChannel = %v, %v", applied, err)
	}
	fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
	fpPutForward(t, reg, registry.Route{Host: elLinkHost, Kind: registry.KindForward, Slug: "notes", App: "notes",
		Account: fpOwner, Region: registry.LinkPlacementPrefix + elLinkID, Channel: "production"})
	return reg
}

func TestLinkHostsPublishedForBackhaul(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	body := fpWrite(t, elLinkWorld(t))
	hosts, raw := fpHosts(t, body)
	fleetEntry, ok := hosts[fpEligible]
	if !ok {
		t.Fatalf("control: the fleet row %s is not published:\n%s", fpEligible, body)
	}
	h, ok := hosts[elLinkHost]
	if !ok {
		t.Fatalf("the link row %s is not published:\n%s", elLinkHost, body)
	}
	if h.Role != fleetEntry.Role || h.Role != "home" || h.Account != fpOwner || h.App != "notes" || !h.Platform {
		t.Errorf("%s = %+v, want what a fleet row gets (role home, platform), account %s, app notes", elLinkHost, h, fpOwner)
	}
	if _, ok := raw[elLinkHost]["assets"]; ok {
		t.Errorf("%s carries an assets block: %s", elLinkHost, body)
	}

	// Off the hub (a fleet box), the hub's rows are not published.
	setHubEnv(t, fpTunnel, "home")
	hosts, _ = fpHosts(t, fpWrite(t, elLinkWorld(t)))
	if _, ok := hosts[elLinkHost]; ok {
		t.Errorf("a fleet box published the link row %s", elLinkHost)
	}
}
