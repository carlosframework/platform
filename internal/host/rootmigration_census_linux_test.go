package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type migrationSeeds struct {
	journal []string
	routes  []registry.Route
}

func (s *migrationSeeds) ImportJournalHosts() ([]string, error) { return s.journal, nil }
func (s *migrationSeeds) List() ([]registry.Route, error)       { return s.routes, nil }

func TestPlan14RootMigrationCensusSeeds(t *testing.T) {
	store, _, owners, _ := fix4JournalFixture(t)
	actor, err := owners.Identity.Verify(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	plan := hostops.BackfillPlan{V: 1, ID: "migration", Phase: "collecting", DirectoryRevision: 1, CreatedAt: time.Now(), Hosts: map[string]hostops.BackfillHost{}}
	raw, err := release.SignRootEnvelope(release.RootSigner(key), plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(t.Context(), hostops.BackfillKey, raw, ""); err != nil {
		t.Fatal(err)
	}
	seeds := &migrationSeeds{}
	c := rootMigrationCollector{store: store, directory: owners.RetirementAuthority.Directory, identity: rootMigrationIdentity{Deployment: actor.ControlBucket, Box: actor.Box, Enrollment: actor.Enrollment, Generation: 1}, seeds: seeds, installations: func(context.Context) ([]hostguard.FenceView, error) { return nil, nil }, launches: func(context.Context) ([]hostbox.LaunchInventory, error) { return nil, nil }, reservations: func(context.Context) ([]release.GenerationReservation, error) { return nil, nil }, boot: func() (string, error) { return "boot", nil }}
	s, err := c.collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.preflight(c.identity); err != nil {
		t.Fatal(err)
	}
	if s.Report.Seeds == nil || s.Report.Seeds.Journaled == nil || s.Report.Seeds.Gated == nil {
		t.Fatal("missing seed census", s.Report)
	}
	if err := hostops.PublishCensusReport(t.Context(), store, c.directory, s.Report, owners.EvidenceKey); err != nil {
		t.Fatal(err)
	}
	keys, err := store.List(t.Context(), "control/host-census/")
	if err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	body, _, err := store.Get(t.Context(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	var envelope hostops.CensusEnvelope
	if json.Unmarshal(body, &envelope) != nil || envelope.Report.Seeds == nil {
		t.Fatal("not a real signed seeds report")
	}
	for _, kind := range []string{"journal", "gate", "unknown-launch", "reservation"} {
		t.Run(kind, func(t *testing.T) {
			cc := c
			defer func() { seeds.journal = nil; seeds.routes = nil }()
			switch kind {
			case "journal":
				seeds.journal = []string{"a.example"}
			case "gate":
				seeds.routes = []registry.Route{{Host: "a.example", ImportGate: "closed"}}
			case "unknown-launch":
				cc.launches = func(context.Context) ([]hostbox.LaunchInventory, error) {
					return []hostbox.LaunchInventory{{Target: hostguard.FenceTarget{Host: "unknown.example", Op: "move"}}}, nil
				}
			case "reservation":
				cc.reservations = func(context.Context) ([]release.GenerationReservation, error) {
					return []release.GenerationReservation{{}}, nil
				}
			}
			s, err := cc.collect(t.Context())
			if err == nil {
				err = s.preflight(c.identity)
			}
			if err == nil {
				t.Fatal("unsafe census accepted")
			}
		})
	}
}
