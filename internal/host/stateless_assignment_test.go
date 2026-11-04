package host

import (
	"context"
	"encoding/json"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"path/filepath"
	"testing"
	"time"
)

// Pickup uses an inline exec fixture, so its duty boundary does not wake a
// backend. Membership still uses the real Service.CheckReplicaAssignment.
type replicaPickupFixture struct {
	*activator.Service
	duties int
}

func (f *replicaPickupFixture) WithDuty(ctx context.Context, rt registry.Route, work func(context.Context) error) error {
	f.duties++
	return work(ctx)
}

func TestStatelessAssignmentCommandPickup(t *testing.T) {
	for _, member := range []bool{true, false} {
		t.Run(map[bool]string{true: "member", false: "removed"}[member], func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			rec, _ := queueRun(t, s, time.Now().Add(time.Minute))
			rec.Region = "fleet/pi"
			rec.Hibernate = new(bool)
			rec.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}
			raw, _ := json.Marshal(rec)
			_, tag, _ := s.Get(context.Background(), provision.RecordKey(rec.Account, rec.App, rec.Host))
			if _, err := s.Put(context.Background(), provision.RecordKey(rec.Account, rec.App, rec.Host), raw, tag); err != nil {
				t.Fatal(err)
			}
			rt := provision.RouteFor(rec, t.TempDir(), "", true, nil)
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			current := rec
			if !member {
				current.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"b"}}
			}
			reads := 0
			svc := &activator.Service{Routes: reg, Fleet: activator.FleetWake{Mode: activator.FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) { reads++; return &current, nil }}}
			var log execLog
			w := testWorker(s, reg.Get, "a", "boot", &log)
			launcher := &replicaPickupFixture{Service: svc}
			w.launch = launcher
			w.consider(context.Background(), rec)
			if (log.count() == 1) != member || reads != 1 {
				t.Fatalf("launches=%d reads=%d", log.count(), reads)
			}
			wantDuties := 1
			if member {
				wantDuties = 2
			}
			if launcher.duties != wantDuties {
				t.Fatalf("duty boundaries=%d want=%d", launcher.duties, wantDuties)
			}
			if !member && currentRun(t, s).State != provision.RunQueued {
				t.Fatal("stale member picked queued command")
			}
		})
	}
}
