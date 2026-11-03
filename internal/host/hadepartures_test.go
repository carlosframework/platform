package host

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/termfence"
)

type departureEmptyQueue struct{ calls atomic.Int32 }

func (q *departureEmptyQueue) Receive(ctx context.Context, d time.Duration) ([]hadeparture.Message, error) {
	q.calls.Add(1)
	return nil, nil
}
func (q *departureEmptyQueue) Delete(context.Context, string) error {
	return errors.New("unexpected_delete")
}
func TestTerminationConsumerStartupBoundJournal(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	var reads atomic.Int32
	c, err := NewController(DepartureConfig{Registry: reg, Identities: &departureIdentities{Registry: reg}, Confirmer: &termfence.Confirmer{}, Cache: &termfence.ProofCache{}, Self: hadeparture.Box{Ref: "self", InstanceID: "i-0123456789abcdef0", Account: "111122223333", Scope: hadeparture.Scope{CloudRegion: "eu-west-1", DataBucket: "data", SecretsKeyFP: "fp"}}, DeploymentBucket: "deployment", Inventory: func() provision.InventorySnapshot { reads.Add(1); return provision.InventorySnapshot{} }, Policy: func() LocalPolicy { return LocalPolicy{} }})
	if err != nil {
		t.Fatal(err)
	}
	q := &departureEmptyQueue{}
	life, err := c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) { return q, nil })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-life.Started():
	case <-time.After(time.Second):
		t.Fatal("startup waited for inventory")
	}
	if !life.Running() || reads.Load() != 0 {
		t.Fatalf("startup running %v inventory %d", life.Running(), reads.Load())
	}
	if _, err = c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) { return q, nil }); err == nil {
		t.Fatal("second receiver")
	}
	if err = life.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if q.calls.Load() != 1 || life.Running() {
		t.Fatalf("lifecycle calls %d running %v", q.calls.Load(), life.Running())
	}
}
func TestDepartureCoverageIsolation(t *testing.T) {
	at := time.Now()
	scope := hadeparture.Scope{CloudRegion: "eu-west-1", Placement: "", DataBucket: "data", SecretsKeyFP: "fp"}
	p := LocalPolicy{Scope: scope, Pools: []string{"hapair"}}
	supported := provision.DepartureHost{Host: "shop.example.com", Kind: "instance", Placement: "", Pool: "hapair", Lifetime: "life", HA: true}
	if !CanAdopt(supported, p) {
		t.Fatal("hapair policy refused")
	}
	supported.Pool = "cohort1"
	if CanAdopt(supported, p) {
		t.Fatal("pool widened")
	}
	for _, pool := range []string{"", "hapair", "cohort1"} {
		h := provision.DepartureHost{Kind: "sidecar", Placement: "", Pool: pool}
		if !departureCoverageGap(h, scope) {
			t.Fatal("lockless sidecar hidden", pool)
		}
		h.Placement = "us"
		if departureCoverageGap(h, scope) {
			t.Fatal("foreign sidecar blocked departure")
		}
	}
	if CanCompleteDeparture(RescanResult{Inventory: provision.InventorySnapshot{Complete: true, WalkStartedAt: at.Add(time.Second), SourceReadStartedAt: at.Add(time.Second)}, EvidenceAt: at, Finished: true, Unresolved: 1}) {
		t.Fatal("unresolved certified complete")
	}
	cloud := boxid.Cloud{Provider: "aws", Account: "111122223333", Region: "eu-west-1", InstanceID: "i-0123456789abcdef0"}
	_ = cloud
}
