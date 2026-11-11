package console

// Linked deployments slice 1, Task 3 (spec §6.2): a link's channel name and
// credential are never a fleet identity. fleetIdentityOK, the box doors'
// and the replica coordinator's one check, refuses a link channel name
// before it reads anything, even from a registry that would vouch for it as
// a fleet box.

import (
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	fiLinkID  = "0123456789ab"
	fiLinkTok = "link-token"
)

// linkAsFleet is a registry that, besides the real one, claims a fleet
// named after the link's channel ("link:<id>", label "home") owned by acct,
// with an active box whose token hash is the link's: what a fleet check that
// parsed the link's name as "<fleet>/<label>" would find.
type linkAsFleet struct {
	consoleRegistry
	acct string
}

func (l linkAsFleet) FleetOwners() (map[string]string, error) {
	return map[string]string{"link:" + fiLinkID: l.acct}, nil
}

func (l linkAsFleet) ListFleetBoxes(fleet string) ([]registry.FleetBox, error) {
	if fleet != "link:"+fiLinkID {
		return nil, nil
	}
	return []registry.FleetBox{{Fleet: fleet, Label: "home", TokenHash: hashToken(fiLinkTok), Status: "active"}}, nil
}

func TestFleetIdentityRefusesLinkChannel(t *testing.T) {
	acct := domains.Sqid(7)
	reg, err := openRegistry(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := reg.PutLinkChannel(registry.LinkChannel{LinkID: fiLinkID, Account: acct,
		TokenHash: hashToken(fiLinkTok), Status: "active", Generation: 1}); err != nil || !applied {
		t.Fatalf("PutLinkChannel = %v, %v", applied, err)
	}
	name := registry.LinkChannelName(fiLinkID)
	for _, r := range []struct {
		what string
		reg  consoleRegistry
	}{{"the registry", reg}, {"a registry that vouches for the name as a fleet box", linkAsFleet{reg, acct}}} {
		for _, fleet := range []string{"link:" + fiLinkID, "link", fiLinkID, "home", "", name} {
			if fleetIdentityOK(r.reg, name, fiLinkTok, fleet, acct) {
				t.Errorf("%s: fleetIdentityOK(%s, link token, fleet %q) = true, want false", r.what, name, fleet)
			}
		}
	}
}
