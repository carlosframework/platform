package host

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"modernc.org/sqlite"
)

func demoControlFixFixture(t *testing.T) (*demoWorker, demo.ServingControl, registry.Route, time.Time) {
	t.Helper()
	store, err := openDemoTraffic(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	w := &demoWorker{traffic: store, cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", EdgeProtections: true}, box: "box"}
	now := time.Now()
	w.beginDemoServing()
	id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
	rt := registry.Route{Host: id.Host, DemoHost: id.Host, DemoID: id.ID, DemoLifetime: id.Lifetime, DemoExpiresAt: now.Add(time.Hour).Unix(), FleetBox: "box", Region: "fleet/demo", Account: "shop"}
	c := demo.ServingControl{Revision: 1, Probe: w.demoHeartbeat(now).ServingProbe, ValidUntil: now.Add(30 * time.Second).Unix(), Enabled: true, Demos: []demo.ServingDemo{{Identity: id, Caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}, ExpiresAt: rt.DemoExpiresAt, Initialize: true}}}
	if err := w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	return w, c, rt, now
}

func TestDemoTrafficCancelledRequestIsolation(t *testing.T) {
	for _, admit := range []bool{false, true} {
		for _, deadline := range []bool{false, true} {
			name := "debit"
			if admit {
				name = "admit"
			}
			if deadline {
				name += "-deadline"
			}
			t.Run(name, func(t *testing.T) {
				w, c, _, _ := demoControlFixFixture(t)
				id := c.Demos[0].Identity
				other := demo.TrafficIdentity{ID: "shop2", Lifetime: "life2", Host: "shop2.example.com"}
				if err := w.traffic.Initialize(t.Context(), other, c.Demos[0].Caps); err != nil {
					t.Fatal(err)
				}
				conn, err := w.traffic.db.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				var ctx context.Context
				var cancel context.CancelFunc
				if deadline {
					ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
				} else {
					ctx, cancel = context.WithCancel(t.Context())
				}
				defer cancel()
				done := make(chan error, 1)
				waits := w.traffic.db.Stats().WaitCount
				go func() {
					if admit {
						done <- w.traffic.Admit(ctx, id)
					} else {
						n, err := w.traffic.DebitBytes(ctx, id, 17)
						if n != 0 {
							t.Errorf("cancelled debit authorized %d bytes", n)
						}
						done <- err
					}
				}()
				until := time.Now().Add(time.Second)
				for w.traffic.db.Stats().WaitCount == waits && time.Now().Before(until) {
					runtime.Gosched()
				}
				if w.traffic.db.Stats().WaitCount == waits {
					t.Fatal("debit did not wait for connection")
				}
				if !deadline {
					cancel()
				}
				err = <-done
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("cancellation: %v", err)
				}
				conn.Close()
				if w.traffic.failed.Load() {
					t.Error("request cancellation poisoned shared store")
				}
				if err = w.traffic.Admit(t.Context(), other); err != nil {
					t.Errorf("other demo refused: %v", err)
				}
				c.Revision++
				if err = w.applyDemoServing(c, time.Now()); err != nil {
					t.Errorf("control persistence refused: %v", err)
				}
				if err = w.traffic.Fence(t.Context(), id); err != nil {
					t.Errorf("fence refused: %v", err)
				}
				if err = w.traffic.Purge(t.Context(), id); err != nil {
					t.Errorf("purge refused: %v", err)
				}
			})
		}
	}
}

func TestDemoServingStreamRevisionPreservesAuthority(t *testing.T) {
	w, c, rt, _ := demoControlFixFixture(t)
	cancelled := false
	w.serving.cancel = func(...demo.TrafficIdentity) { cancelled = true }
	c.Revision++
	if err := w.applyDemoServing(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	if cancelled {
		t.Fatal("unrelated revision cancelled authorized response")
	}
	if !w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("unchanged lifetime lost authority")
	}
}

func TestDemoServingStreamOutOfOrderSamples(t *testing.T) {
	w, _, rt, _ := demoControlFixFixture(t)
	now := time.Now()
	if !w.demoServingAllowed(rt, now.Add(2*time.Millisecond)) {
		t.Fatal("fresh sample refused")
	}
	if !w.demoServingAllowed(rt, now.Add(time.Millisecond)) {
		t.Fatal("scheduling order mistaken for clock rollback")
	}
	if !w.demoJobAllowed(demobuild.Job{DemoID: rt.DemoID, Lifetime: rt.DemoLifetime, Host: rt.Host}, now) {
		t.Fatal("job sample order closed serving")
	}
	if !w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("fresh request remains closed")
	}
}

func TestDemoServingStreamEntryIsolation(t *testing.T) {
	for _, fault := range []string{"missing-counter", "invalid", "expired", "duplicate", "rounding", "wrong-host", "caps"} {
		t.Run(fault, func(t *testing.T) {
			w, c, rt, now := demoControlFixFixture(t)
			c.Revision++
			bad := c.Demos[0]
			bad.Identity = demo.TrafficIdentity{ID: "shop2", Lifetime: "life2", Host: "shop2.example.com"}
			bad.Initialize = false
			switch fault {
			case "invalid":
				bad.Caps.Requests = 0
			case "expired":
				bad.ExpiresAt = now.Unix()
			case "duplicate":
				bad.Initialize = true
				c.Demos = append(c.Demos, bad)
			case "rounding":
				c.ValidUntil = now.Add(31 * time.Second).Unix()
			case "wrong-host":
				bad.Identity.Host = "shop.other.example.com"
			case "caps":
				if err := w.traffic.Initialize(t.Context(), bad.Identity, bad.Caps); err != nil {
					t.Fatal(err)
				}
				bad.Caps.Requests++
			}
			if fault != "rounding" {
				c.Demos = append(c.Demos, bad)
			}
			if err := w.applyDemoServing(c, now); err != nil {
				t.Fatalf("one entry rejected whole control: %v", err)
			}
			if !w.demoServingAllowed(rt, time.Now()) {
				t.Fatal("healthy lifetime closed")
			}
			if _, ok := w.serving.demos[bad.Identity]; ok {
				t.Fatal("bad lifetime accepted")
			}
			if w.serving.until.After(now.Add(30 * time.Second)) {
				t.Fatal("rounding extended probe bound")
			}
			if ack := w.demoHeartbeat(time.Now()).ServingAck; ack != c.Revision {
				t.Fatalf("permanent refusal left revision unacknowledged: %d", ack)
			}
		})
	}
}

func TestDemoServingStreamInitializeRetry(t *testing.T) {
	w, c, rt, now := demoControlFixFixture(t)
	id := c.Demos[0].Identity
	if err := w.traffic.Admit(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	next := c.Demos[0]
	next.Identity = demo.TrafficIdentity{ID: "shop2", Lifetime: "life2", Host: "shop2.example.com"}
	c.Demos = append([]demo.ServingDemo{next}, c.Demos...)
	c.Revision++
	// Fail only the new counter insert, leaving control persistence and the
	// following entry usable. Removing the fault lets the next control retry.
	if _, err := w.traffic.db.Exec(`CREATE TRIGGER fail_initialize BEFORE INSERT ON demo_traffic WHEN NEW.demo_id='shop2' BEGIN SELECT RAISE(ABORT, 'initialize storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	ready := w.demoHeartbeat(time.Now())
	if ready.ServingAck != 0 {
		t.Errorf("failed initialization acknowledged: %d", ready.ServingAck)
	}
	if _, ok := w.serving.demos[next.Identity]; ok {
		t.Fatal("failed initialization admitted demo")
	}
	if !w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("failed initialization blocked following entry")
	}
	if _, err := w.traffic.db.Exec(`DROP TRIGGER fail_initialize`); err != nil {
		t.Fatal(err)
	}
	c.Probe = ready.ServingProbe
	c.ValidUntil++
	if err := w.applyDemoServing(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	rt.Host, rt.DemoHost, rt.DemoID, rt.DemoLifetime = next.Identity.Host, next.Identity.Host, next.Identity.ID, next.Identity.Lifetime
	if !w.demoServingAllowed(rt, time.Now()) || w.demoHeartbeat(time.Now()).ServingAck != c.Revision {
		t.Fatal("later control did not serve and acknowledge recovered demo")
	}
	if err := w.traffic.Admit(t.Context(), next.Identity); err != nil {
		t.Fatalf("recovered demo cannot dispatch: %v", err)
	}
	var requests int64
	if err := w.traffic.db.QueryRow(`SELECT requests FROM demo_traffic WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime).Scan(&requests); err != nil || requests != 1 {
		t.Fatalf("Initialize retry reset existing allowance: %d %v", requests, err)
	}
}

func TestDemoServingStreamPermanentRefusalAcknowledged(t *testing.T) {
	w, c, rt, _ := demoControlFixFixture(t)
	bad := c.Demos[0]
	bad.Identity = demo.TrafficIdentity{ID: "shop2", Lifetime: "life2", Host: "shop2.example.com"}
	if err := w.traffic.Initialize(t.Context(), bad.Identity, bad.Caps); err != nil {
		t.Fatal(err)
	}
	bad.Caps.Requests++ // A persisted assignment mismatch cannot be retried away.
	c.Demos = append([]demo.ServingDemo{bad}, c.Demos...)
	c.Revision++
	for range 2 {
		if err := w.applyDemoServing(c, time.Now()); err != nil {
			t.Fatal(err)
		}
		ready := w.demoHeartbeat(time.Now())
		if ready.ServingAck != c.Revision || !w.demoServingAllowed(rt, time.Now()) {
			t.Fatal("permanent refusal blocked acknowledgement or healthy serving")
		}
		if _, ok := w.serving.demos[bad.Identity]; ok {
			t.Fatal("mismatched assignment accepted")
		}
		// The console stops requesting initialization once this ack arrives.
		for i := range c.Demos {
			c.Demos[i].Initialize = false
		}
		c.Probe = ready.ServingProbe
		c.ValidUntil++
	}
}

func TestDemoServingStreamRegistryRetry(t *testing.T) {
	w, c, rt, _ := demoControlFixFixture(t)
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	w.reg = reg
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	// This revision was already acknowledged. A failed renewal must clear
	// that ack too, so it cannot acknowledge the console's latest issuance.
	c.ValidUntil++
	if err := w.applyDemoServing(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	ready := w.demoHeartbeat(time.Now())
	if ready.ServingAck != 0 || w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("registry error acknowledged or served")
	}
	w.reg, err = registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.reg.Close() })
	c.Probe = ready.ServingProbe
	c.ValidUntil++
	if err := w.applyDemoServing(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w.demoHeartbeat(time.Now()).ServingAck != c.Revision || !w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("registry recovery did not serve and acknowledge")
	}
}

func TestDemoTrafficStoragePoisonStillRetires(t *testing.T) {
	w, c, _, _ := demoControlFixFixture(t)
	id := c.Demos[0].Identity
	_, err := w.traffic.db.Exec(`CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(id INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER failed_commit BEFORE UPDATE ON demo_traffic BEGIN INSERT INTO child VALUES(1); END`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := w.traffic.DebitBytes(t.Context(), id, 17); err == nil || n != 0 {
		t.Fatalf("failed commit authorized output: %d %v", n, err)
	}
	if !w.traffic.failed.Load() {
		t.Fatal("constraint failure did not close traffic")
	}
	if _, err := w.traffic.db.Exec(`DROP TRIGGER failed_commit`); err != nil {
		t.Fatal(err)
	}
	if err := w.traffic.Admit(t.Context(), id); err == nil {
		t.Fatal("storage failure reopened traffic")
	}
	if err := w.traffic.Fence(t.Context(), id); err != nil {
		t.Fatalf("traffic poison blocked fence: %v", err)
	}
	if err := w.traffic.Purge(t.Context(), id); err != nil {
		t.Fatalf("traffic poison blocked purge: %v", err)
	}
}

func TestDemoServingStreamScopedCancellation(t *testing.T) {
	for _, mode := range []string{"removed", "expired", "retired", "off"} {
		t.Run(mode, func(t *testing.T) {
			w, c, _, now := demoControlFixFixture(t)
			other := c.Demos[0]
			other.Identity = demo.TrafficIdentity{ID: "shop2", Lifetime: "life2", Host: "shop2.example.com"}
			c.Revision++
			c.Demos = append(c.Demos, other)
			if err := w.applyDemoServing(c, now); err != nil {
				t.Fatal(err)
			}
			cancelled := make(map[demo.TrafficIdentity]bool)
			all := false
			w.serving.cancel = func(ids ...demo.TrafficIdentity) {
				if len(ids) == 0 {
					all = true
				}
				for _, id := range ids {
					cancelled[id] = true
				}
			}
			c.Revision++
			switch mode {
			case "removed":
				c.Demos = c.Demos[1:]
			case "expired":
				c.Demos[0].ExpiresAt = now.Unix()
			case "retired":
				if err := w.fenceDemoServing(t.Context(), c.Demos[0].Identity); err != nil {
					t.Fatal(err)
				}
			case "off":
				c.Enabled = false
			}
			if err := w.applyDemoServing(c, now); err != nil {
				t.Fatal(err)
			}
			if mode == "off" {
				if !all {
					t.Fatal("off did not cancel all")
				}
				return
			}
			id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
			if all || !cancelled[id] || cancelled[other.Identity] {
				t.Fatalf("wrong cancellation set: all=%t ids=%v", all, cancelled)
			}
		})
	}
}

func TestDemoServingStreamReconnectBackoff(t *testing.T) {
	w, c, _, now := demoControlFixFixture(t)
	w.closeDemoServing()
	if got := w.demoReconnectDelay(15 * time.Second); got != time.Second {
		t.Fatalf("healthy session backoff %s", got)
	}
	w.beginDemoServing()
	if got := w.demoReconnectDelay(time.Second); got != 2*time.Second {
		t.Fatalf("failed session backoff %s", got)
	}
	c.Probe = w.demoHeartbeat(now).ServingProbe
	c.Revision++
	if err := w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	w.closeDemoServing()
	if got := w.demoReconnectDelay(15 * time.Second); got != time.Second {
		t.Fatalf("recovery did not reset backoff: %s", got)
	}
}

// Cancel at the first debit UPDATE, after BEGIN has succeeded. The wrapper
// forwards every database operation to the real SQLite driver.
type demoCancelConnector struct {
	cancelBegin bool
	path        string
	cancel      context.CancelFunc
	once        sync.Once
	driver      sqlite.Driver
}

func (c *demoCancelConnector) Driver() driver.Driver { return &c.driver }
func (c *demoCancelConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.path)
	if err != nil {
		return nil, err
	}
	return &demoCancelConn{Conn: conn, owner: c}, nil
}

type demoCancelConn struct {
	driver.Conn
	owner *demoCancelConnector
}

func (c *demoCancelConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.owner.cancelBegin && query == "BEGIN IMMEDIATE" {
		result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
		if err != nil {
			return result, err
		}
		cancelled := false
		c.owner.once.Do(func() { c.owner.cancel(); cancelled = true })
		if cancelled {
			return nil, ctx.Err()
		}
		return result, nil
	}
	if !c.owner.cancelBegin && strings.HasPrefix(query, "UPDATE demo_traffic SET") {
		c.owner.once.Do(c.owner.cancel)
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c *demoCancelConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestDemoTrafficCancellationAfterBegin(t *testing.T) {
	w, c, _, _ := demoControlFixFixture(t)
	id := c.Demos[0].Identity
	var path string
	if err := w.traffic.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := w.traffic.db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.traffic.db = sql.OpenDB(&demoCancelConnector{path: path, cancel: cancel})
	w.traffic.db.SetMaxOpenConns(1)
	if _, err := w.traffic.db.Exec(`PRAGMA synchronous=FULL; PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	n, err := w.traffic.DebitBytes(ctx, id, 17)
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request authorized output: %d %v", n, err)
	}
	var spent int64
	if err := w.traffic.db.QueryRow(`SELECT body_bytes FROM demo_traffic`).Scan(&spent); err != nil || spent != 17 {
		t.Fatalf("in-flight transaction did not finish conservatively: %d %v", spent, err)
	}
	if w.traffic.failed.Load() {
		t.Fatal("in-flight cancellation poisoned traffic")
	}
	if err := w.traffic.Admit(t.Context(), id); err != nil {
		t.Fatalf("next request refused: %v", err)
	}
}

func TestDemoTrafficCancelledBeginIsolation(t *testing.T) {
	w, c, _, _ := demoControlFixFixture(t)
	id := c.Demos[0].Identity
	var path string
	if err := w.traffic.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := w.traffic.db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.traffic.db = sql.OpenDB(&demoCancelConnector{path: path, cancel: cancel, cancelBegin: true})
	w.traffic.db.SetMaxOpenConns(1)
	// SQLite can finish BEGIN, then report ctx.Err() from its deferred check.
	n, err := w.traffic.DebitBytes(ctx, id, 17)
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled BEGIN authorized output: %d %v", n, err)
	}
	if err := w.traffic.Admit(t.Context(), id); err != nil {
		t.Fatalf("cancelled BEGIN leaked transaction into next request: %v", err)
	}
	if err := w.traffic.Fence(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := w.traffic.Purge(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}
