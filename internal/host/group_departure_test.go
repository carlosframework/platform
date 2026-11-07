package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type groupHintQueue struct {
	once    sync.Once
	deletes atomic.Int32
	message hadeparture.Message
}

func (q *groupHintQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	var first bool
	q.once.Do(func() { first = true })
	if first {
		return []hadeparture.Message{q.message}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q *groupHintQueue) Delete(context.Context, string) error { q.deletes.Add(1); return nil }
func TestGroupDepartureAdmission(t *testing.T) {
	t.Run("shared visibility and production import", func(t *testing.T) { testDepartureWiringImportMode(t, true) })
	for _, body := range []string{string(terminationHint("i-1123456789abcdef0")), `invalid`} {
		t.Run(body, func(t *testing.T) {
			cfg, _, _ := departureArmFixture(t)
			a := readyGroupAdmission(t)
			cfg.Admitted = a.startAllowed
			cfg.BeginWork = a.beginDepartureWork
			q := &groupHintQueue{message: hadeparture.Message{ID: "hint", Receipt: "receipt", Body: []byte(body)}}
			cfg.MakeQueue = func(context.Context) (hadeparture.Queue, error) { return q, nil }
			c, life, err := armHADepartures(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer life.Stop(context.Background())
			select {
			case <-life.Started():
			case <-time.After(3 * time.Second):
				t.Fatal("journal receive must close Started")
			}
			if _, err = c.ScanPass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err = c.adoptMeasured(t.Context(), provision.DepartureHost{}, registry.HADeparture{}, hafresh.View{}); err == nil {
				t.Fatal("closed import")
			}
			_ = c.ackIID(t.Context(), "i-1123456789abcdef0")
			if q.deletes.Load() != 0 {
				t.Fatal("closed ack")
			}
			if len(c.cfg.Inventory().Records) != 0 {
				t.Fatal("fixture")
			}
			a.setLifecycle(life)
			a.tick(t.Context())
			if !a.startAllowed() {
				t.Fatal("did not admit after durable receive")
			}
			if err = c.record(t.Context(), q.message); err != nil {
				t.Fatal(err)
			}
			a.Close()
			if q.deletes.Load() > 1 {
				t.Fatal("duplicate ack")
			}
			if err = life.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			select {
			case <-life.Done():
			default:
				t.Fatal("Done synthesized")
			}
		})
	}
	t.Run("close joins import", func(t *testing.T) {
		a := readyGroupAdmission(t)
		a.observe(groupadmission.Facts{TerminationStarted: true})
		a.tick(t.Context())
		ctx, done, ok := a.beginDepartureWork(t.Context())
		if !ok {
			t.Fatal("not open")
		}
		closed := make(chan struct{})
		go func() { a.Close(); close(closed) }()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("import not cancelled")
		}
		select {
		case <-closed:
			t.Fatal("did not join import")
		default:
		}
		done()
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("close not joined")
		}
	})
}

func TestAdmissionFixedDepartureAck(t *testing.T) {
	for _, role := range []boxroles.Role{boxroles.Serve, boxroles.Drain, boxroles.Platform} {
		t.Run(string(role), func(t *testing.T) {
			cfg, _, _ := departureArmFixture(t)
			a := newFixedAdmission(admissionEnv, admissionHealth())
			if err := a.applyRole(role, true); err != nil {
				t.Fatal(err)
			}
			cfg.Admitted, cfg.BeginWork = a.departureAllowed, a.beginDepartureWork
			q := &groupHintQueue{message: hadeparture.Message{ID: "invalid", Receipt: "receipt", Body: []byte("invalid")}}
			cfg.MakeQueue = func(context.Context) (hadeparture.Queue, error) { return q, nil }
			c, life, err := armHADepartures(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer life.Stop(context.Background())
			select {
			case <-life.Started():
			case <-time.After(time.Second):
				t.Fatal("not started")
			}
			if q.deletes.Load() != 1 {
				t.Fatalf("fixed %s did not acknowledge before admission: %d", role, q.deletes.Load())
			}
			a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
			a.tick(t.Context())
			if !a.TenantAdmitted() {
				t.Fatal("fixed admission did not open")
			}
			if err := c.record(t.Context(), q.message); err != nil {
				t.Fatal(err)
			}
			if q.deletes.Load() != 2 {
				t.Fatalf("fixed %s did not acknowledge after admission", role)
			}
		})
	}
}

func TestGroupDepartureStepAndComplete(t *testing.T) {
	for _, entry := range []string{"step", "complete"} {
		t.Run(entry, func(t *testing.T) {
			x := newScanRig(t, 1)
			x.c.cfg.Identities = &departureIdentities{Registry: x.r}
			a := readyGroupAdmission(t)
			x.c.cfg.Admitted, x.c.cfg.BeginWork = a.departureAllowed, a.beginDepartureWork
			var q *scanQueue
			if entry == "complete" {
				q = x.start(t, "receipt")
				scan, err := x.r.DepartureScan(t.Context(), x.d.ID)
				if err != nil {
					t.Fatal(err)
				}
				scan.Generation = departureInventoryDigest(x.inv)
				scan.Rescan = true
				scan.Visited = map[string]registry.HADepartureVisit{}
				for _, h := range x.inv.Records {
					scan.Visited[h.Host] = registry.HADepartureVisit{RecordDigest: scanDigest(h)}
				}
				if err := x.r.SaveDepartureScan(t.Context(), x.d.ID, "scanning", scan); err != nil {
					t.Fatal(err)
				}
				scan.Version++
				if err := x.r.SaveDepartureScan(t.Context(), x.d.ID, "authority_complete", scan); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := x.r.RecordTermination(t.Context(), "invalid", []byte("invalid"), x.now); err != nil {
					t.Fatal(err)
				}
			}
			before, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			scanBefore, err := x.r.DepartureScan(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			run := func() error {
				if entry == "step" {
					return x.c.step(t.Context())
				}
				return x.c.complete(t.Context(), x.d.ID)
			}
			err = run()
			if entry == "step" && err != nil {
				t.Fatal(err)
			}
			if entry == "complete" && !errors.Is(err, errDeparturePending) {
				t.Fatalf("closed complete: %v", err)
			}
			after, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			scanAfter, err := x.r.DepartureScan(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if q != nil && q.deleted.Load() != 0 {
				t.Fatal("closed completion acknowledged")
			}
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(scanBefore, scanAfter) || x.imports != 0 || x.locks.reads != 0 {
				t.Fatal("closed controller changed departure or imported duties")
			}
			if _, _, err := x.store.Get(t.Context(), x.d.EdgesKey); err != nil {
				t.Fatalf("closed controller deleted evidence: %v", err)
			}
			if entry == "step" {
				rows, err := x.r.TerminationInbox(t.Context(), x.now.Add(time.Hour), 32)
				if err != nil || len(rows) != 1 {
					t.Fatalf("closed step changed journal: %v %v", rows, err)
				}
			}
			a.observe(groupadmission.Facts{TerminationStarted: true})
			a.tick(t.Context())
			if !a.startAllowed() {
				t.Fatal("not admitted")
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			if entry == "step" {
				rows, err := x.r.TerminationInbox(t.Context(), x.now.Add(time.Hour), 32)
				if err != nil || len(rows) != 0 {
					t.Fatalf("admitted step did not process journal: %v %v", rows, err)
				}
				if x.imports != 1 || x.locks.reads == 0 {
					t.Fatalf("admitted step did not import: imports=%d reads=%d", x.imports, x.locks.reads)
				}
			} else {
				after, err := x.r.Departure(t.Context(), x.d.ID)
				if err != nil || after.Phase != "complete" {
					t.Fatalf("admitted completion: %+v %v", after, err)
				}
				if q.deleted.Load() != 1 {
					t.Fatalf("admitted completion acknowledgments=%d", q.deleted.Load())
				}
				if _, _, err := x.store.Get(t.Context(), x.d.EdgesKey); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("admitted completion retained evidence: %v", err)
				}
			}
		})
	}
}
