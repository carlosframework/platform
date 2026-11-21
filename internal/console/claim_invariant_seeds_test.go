package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// claimSeedsDoorRefusal is the fleet seeds door's claim fixture: an owning
// box's valid report, which a host-claim console refuses with the seed
// doors' claim sentence after its owner gate and before it reads or writes
// anything. No seed is ever admitted on such a console (seedFleetReady
// refuses it first), so the setup writes the record a fleet's create would
// have.
func claimSeedsDoorRefusal(operation string) *claimRefusalFixture {
	const host = "seeded.shop.example.com"
	return &claimRefusalFixture{
		apps: claimRefs("bab/titogo"),
		setup: func(t *testing.T, cx *claimCase) {
			cx.fleet(t)
			token, hash, err := mintFleetToken()
			if err != nil {
				t.Fatal(err)
			}
			reg, err := openRegistry(cx.srv.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: "pi-1", TokenHash: hash}); err != nil {
				t.Fatal(err)
			}
			id, err := seeds.NewID()
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			rec := provision.Record{Schema: 1, Account: "bab", App: "titogo", Host: host, Slug: "seeded", Region: "fleet/pi",
				FleetBox: "pi-1", Channel: "stable", CreatedAt: now,
				Seed: &provision.SeedSource{ID: id, Kind: seeds.KindFile, State: seeds.StateReady, SHA256: strings.Repeat("a", 64),
					Bytes: 4, By: "paul@keymail.dev", At: now}}
			if err := provision.CreateRecord(context.Background(), cx.rel, rec); err != nil {
				t.Fatal(err)
			}
			cx.vars["seed-token"], cx.vars["seed-id"] = token, id
		},
		do: func(t *testing.T, cx *claimCase) (int, string) {
			body := map[string]string{"id": cx.vars["seed-id"]}
			if operation == provision.FleetSeedFailed {
				body["code"] = provision.SeedCodeMismatch
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			status, _, out := rawReqHeader(t, http.MethodPost, cx.ts.URL+"/api/fleet/seeds/bab/titogo/"+host+"/"+operation,
				cx.vars["seed-token"], string(raw), map[string]string{"Carlos-Tunnel-Name": "pi/pi-1"})
			return status, out
		},
		status: http.StatusConflict,
		msg:    seedClaimConsoleRefusal().Msg,
	}
}
