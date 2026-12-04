package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type admissionLife struct{ started chan struct{} }

func (l admissionLife) Started() <-chan struct{}   { return l.started }
func (l admissionLife) Done() <-chan struct{}      { return nil }
func (l admissionLife) Running() bool              { return true }
func (l admissionLife) Stop(context.Context) error { return nil }
func admissionEnv(k string) string {
	switch k {
	case "CARLOS_GROUP_ADMISSION":
		return "1"
	case "CARLOS_REGION_HA":
		return "true"
	case "CARLOS_CHANGE_INDEX":
		return "read"
	}
	return ""
}
func admissionHealth() *lbhealth.State {
	h := &lbhealth.State{}
	h.MapLoaded()
	h.KeyLoaded()
	h.CertsLoaded()
	h.EdgeBeat(time.Now())
	h.RefreshAttempted(time.Now())
	h.SetActivator(time.Now)
	return h
}
func TestAdmissionFixedOptIn(t *testing.T) {
	for _, v := range []string{"", "false", "invalid"} {
		get := func(k string) string {
			if k == "CARLOS_REGION_HA" {
				return v
			}
			return admissionEnv(k)
		}
		a := newFixedAdmission(get, admissionHealth())
		svc := activator.New(activator.Config{}, nil, nil)
		eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence}
		a.bind(svc, eb)
		if a == nil || a.refusal == "" || svc.TenantAdmitted() || svc.TenantStartAllowed() {
			t.Fatal(v)
		}
		if _, err := eb.Acquire(t.Context(), registry.Route{Host: "shop.example.com"}); !errors.Is(err, activator.ErrTenantAdmission) {
			t.Fatal(err)
		}
	}
	get := func(k string) string {
		if k == "CARLOS_BOX_REFERENCE" {
			return "group"
		}
		return admissionEnv(k)
	}
	a := newFixedAdmission(get, admissionHealth())
	if !strings.Contains(a.refusal, "group_configuration_required") {
		t.Fatal(a.refusal)
	}
}

// TestAdmissionGroupMember: the edge reads GroupMember to decide whether a
// fleet-arm row may skip tenant admission on a hub (hub HA spec §3.3); only
// a box whose reference is "group" is a member.
func TestAdmissionGroupMember(t *testing.T) {
	for ref, want := range map[string]bool{"": false, "group": true} {
		get := func(k string) string {
			if k == "CARLOS_BOX_REFERENCE" {
				return ref
			}
			return admissionEnv(k)
		}
		var a interface{ GroupMember() bool } = newFixedAdmission(get, admissionHealth())
		if got := a.GroupMember(); got != want {
			t.Errorf("CARLOS_BOX_REFERENCE=%q: GroupMember() = %v, want %v", ref, got, want)
		}
	}
}
func TestAdmissionFlagshipUnchanged(t *testing.T) {
	for _, flag := range []string{"", "0", "true", "01"} {
		for _, ha := range []string{"", "true"} {
			get := func(k string) string {
				if k == "CARLOS_GROUP_ADMISSION" {
					return flag
				}
				if k == "CARLOS_REGION_HA" {
					return ha
				}
				return ""
			}
			h := admissionHealth()
			h.SetHosting(true)
			if a := newFixedAdmission(get, h); a != nil || !h.Hosting() {
				t.Fatal(flag, ha)
			}
			svc := activator.New(activator.Config{}, nil, nil)
			var a *fixedAdmission
			a.bind(svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence})
			if svc.TenantStartAllowed != nil || svc.TenantAdmittedFunc != nil || !svc.TenantAdmitted() {
				t.Fatal("switch-off callbacks")
			}
		}
	}
}
func TestAdmissionFactsWiring(t *testing.T) {
	for missing := 0; missing < 4; missing++ {
		a := newFixedAdmission(admissionEnv, admissionHealth())
		l := admissionLife{make(chan struct{})}
		a.setLifecycle(l)
		_ = a.applyRole(boxroles.Serve, true)
		f := groupadmission.Facts{EnvLoaded: missing != 0, Reconciled: missing != 1}
		a.observe(f)
		if missing != 2 {
			a.EdgesPublished(boxroles.Booting, false, false)
		}
		if missing != 3 {
			close(l.started)
		}
		a.tick(t.Context())
		if a.state.Admitted() || a.health.Hosting() {
			t.Fatalf("missing %d admitted", missing)
		}
		a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true})
		a.EdgesPublished(boxroles.Booting, false, false)
		if missing == 3 {
			close(l.started)
		}
		a.tick(t.Context())
		if !a.state.Admitted() || !a.health.Hosting() {
			t.Fatalf("facts did not admit %d", missing)
		}
	}
}
func TestAdmissionSharedDependencyHealth(t *testing.T) {
	a := newFixedAdmission(admissionEnv, admissionHealth())
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	a.tick(t.Context())
	if !a.state.Admitted() {
		t.Fatal("not admitted")
	}
	_ = a.applyRole(boxroles.Serve, false)
	a.observe(groupadmission.Facts{})
	a.tick(t.Context())
	if !a.state.Admitted() || len(a.health.Failing(time.Now())) != 0 || a.startAllowed() {
		t.Fatal("shared outage changed health or enabled starts")
	}
	_ = a.applyRole(boxroles.Drain, true)
	if !a.state.Admitted() || a.startAllowed() || len(a.health.Failing(time.Now())) != 0 {
		t.Fatal("drain")
	}
	a.Close()
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	a.tick(t.Context())
	if a.state.Admitted() || a.health.Hosting() {
		t.Fatal("shutdown reopened")
	}
}
func TestAdmissionPublishedRole(t *testing.T) {
	a := newFixedAdmission(admissionEnv, admissionHealth())
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, TerminationStarted: true})
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	var last []byte
	f := edgesFile{Box: "box", RoleSource: a, RolePublishRequired: true}
	if err := edgesFilePass(t.Context(), s, reg, f, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(t.Context(), edgesFileKey("box"))
	if err != nil {
		t.Fatal(err)
	}
	var got edgesFile
	if json.Unmarshal(body, &got) != nil || got.BoxRole != boxroles.Booting || *got.Admitted {
		t.Fatal(string(body))
	}
	a.tick(t.Context())
	if !a.state.Admitted() {
		t.Fatal("no publication ack")
	}
	if err = edgesFilePass(t.Context(), s, reg, f, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, _ = s.Get(t.Context(), edgesFileKey("box"))
	json.Unmarshal(body, &got)
	if got.BoxRole != boxroles.Serve || !*got.Admitted {
		t.Fatal(string(body))
	}
}
func TestAdmissionFixedRouteScope(t *testing.T) {
	a := newFixedAdmission(admissionEnv, admissionHealth())
	for _, rt := range []registry.Route{{Platform: true}, {Unit: "console.service"}, {Backing: registry.BackingUnit}} {
		if !a.exempt(rt) {
			t.Fatal(rt)
		}
	}
	if a.exempt(registry.Route{Host: "shop.example.com"}) {
		t.Fatal("legacy exec exempt")
	}
}

func TestAdmissionSixConditions(t *testing.T) {
	for _, missing := range []string{"forwarding", "certificates", "edge", "activator", "refresh", "none"} {
		t.Run(missing, func(t *testing.T) {
			h := &lbhealth.State{}
			now := time.Now()
			if missing != "forwarding" {
				h.MapLoaded()
				h.KeyLoaded()
			}
			if missing != "certificates" {
				h.CertsLoaded()
			}
			if missing != "edge" {
				h.EdgeBeat(now)
			}
			if missing != "activator" {
				h.SetActivator(func() time.Time { return now })
			}
			if missing != "refresh" {
				h.RefreshAttempted(now)
			}
			a := newFixedAdmission(admissionEnv, h)
			_ = a.applyRole(boxroles.Serve, true)
			a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
			a.tick(t.Context())
			if a.state.Admitted() != (missing == "none") {
				t.Fatal(missing, h.Failing(now))
			}
		})
	}
}
func TestAdmissionDisarmed(t *testing.T) {
	old := armedChangeWatch.Swap(nil)
	defer armedChangeWatch.Store(old)
	a := newFixedAdmission(admissionEnv, admissionHealth())
	a.armRoles(t.Context(), admissionEnv, "box")
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	_ = a.applyRole(boxroles.Serve, true)
	a.tick(t.Context())
	if a.state.Admitted() || a.refusal == "" || a.health.Hosting() {
		t.Fatal("unarmed admitted")
	}
}

type admissionQueue struct {
	release   chan struct{}
	receiving chan struct{}
	once      sync.Once
}

func (q *admissionQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	q.once.Do(func() { close(q.receiving) })
	select {
	case <-q.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (q *admissionQueue) Delete(context.Context, string) error { return nil }
func TestAdmissionTerminationStarted(t *testing.T) {
	cfg, _, _ := departureArmFixture(t)
	q := &admissionQueue{release: make(chan struct{}), receiving: make(chan struct{})}
	cfg.MakeQueue = func(context.Context) (hadeparture.Queue, error) { return q, nil }
	a := newFixedAdmission(admissionEnv, admissionHealth())
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true})
	_, life, err := armHADepartures(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer life.Stop(context.Background())
	a.setLifecycle(life)
	select {
	case <-q.receiving:
	case <-time.After(3 * time.Second):
		t.Fatal("no receive")
	}
	if !life.Running() {
		t.Fatal("not running")
	}
	a.tick(t.Context())
	if a.state.Admitted() {
		t.Fatal("Running substituted for Started")
	}
	close(q.release)
	select {
	case <-life.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	a.tick(t.Context())
	if !a.state.Admitted() {
		t.Fatal("real first receive did not admit")
	}
}
func TestAdmissionFirstReconcile(t *testing.T) {
	a := newFixedAdmission(admissionEnv, admissionHealth())
	old := armedFixedAdmission.Swap(a)
	defer armedFixedAdmission.Store(old)
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, RolePublished: true, TerminationStarted: true})
	a.tick(t.Context())
	if a.state.Admitted() {
		t.Fatal("no reconcile")
	}
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	if err := reconcileSerialized(t.Context(), s, reg, provision.ReconcileConfig{DataDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	a.tick(t.Context())
	if !a.state.Admitted() {
		t.Fatal("complete instance and sidecar pass did not acknowledge")
	}
}

func TestAdmissionFixedRootAdopt(t *testing.T) {
	t.Setenv("CARLOS_GROUP_ADMISSION", "1")
	t.Setenv("CARLOS_REGION_HA", "true")
	a := newFixedAdmission(admissionEnv, admissionHealth())
	old := armedFixedAdmission.Swap(a)
	defer armedFixedAdmission.Store(old)
	t.Run("adopt", TestFastSweepHandsANamedUnitToRoot)
	t.Run("restart", TestRestartPassCyclesOnMovement)
	if a.state.Admitted() {
		t.Fatal("root exemptions opened tenant admission")
	}
}

func TestAdmissionFlagshipMetricBytes(t *testing.T) {
	now := time.Unix(1234567890, 0)
	var baseline []byte
	for _, ha := range []string{"", "true"} {
		for _, flag := range []string{"", "0"} {
			t.Setenv("CARLOS_REGION_HA", ha)
			t.Setenv("CARLOS_GROUP_ADMISSION", flag)
			h := admissionHealth()
			if a := newFixedAdmission(os.Getenv, h); a != nil {
				t.Fatal("armed")
			}
			f := &fakePutter{}
			w := memwatch{put: f, instanceID: "i-0123", mem: func() (*int64, *int64) { tot, av := int64(4000), int64(1000); return &tot, &av }, pressure: func() (string, error) { return "some avg60=7.5", nil }}
			w.tick(t.Context(), now)
			if len(f.calls) != 1 {
				t.Fatal(len(f.calls))
			}
			body, err := json.Marshal(f.calls[0])
			if err != nil {
				t.Fatal(err)
			}
			if baseline == nil {
				baseline = body
			} else if !bytes.Equal(baseline, body) {
				t.Fatal("PutMetricData changed", string(body))
			}
		}
	}
}

// From step 1 of an ingress drain until the process exits, the box starts
// no tenant unit, platform and unit routes included: their units are bound
// to the edge, and a start job would wait behind the drain unit's stop and
// could cancel the edge's stop (W6 final review F4). Requests that need a
// wake get 503 with Retry-After.
func TestIngressDrainClosesEveryStart(t *testing.T) {
	a := newFixedAdmission(admissionEnv, admissionHealth())
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	a.tick(t.Context())
	s, b := &activator.Service{}, &activator.ExecBackend{}
	a.bind(s, b)
	routes := []registry.Route{{Host: "shop.example.com"}, {Platform: true}, {Unit: "console.service"}, {Backing: registry.BackingUnit}}
	if !a.startAllowed() {
		t.Fatal("admission is not open")
	}
	for _, rt := range routes {
		if !b.TenantStartAllowed(rt) {
			t.Fatalf("%+v refused before the drain", rt)
		}
	}
	if s.TenantStartsClosed == nil || s.TenantStartsClosed() {
		t.Fatal("the service's starts are closed before the drain")
	}
	a.closeStartsForIngressDrain()
	if a.startAllowed() || !s.TenantStartsClosed() {
		t.Fatal("starts open during the drain")
	}
	for _, rt := range routes {
		if b.TenantStartAllowed(rt) {
			t.Fatalf("%+v allowed during the drain", rt)
		}
	}
	// Admission itself stays open: running instances are served.
	if !a.TenantAdmitted() {
		t.Fatal("the drain closed admission")
	}
	var none *fixedAdmission
	none.closeStartsForIngressDrain()
}
