package host

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/registry"
)

var armedFixedAdmission atomic.Pointer[fixedAdmission]

type fixedAdmission struct {
	group         bool
	mu            sync.Mutex
	state         groupadmission.State
	health        *lbhealth.State
	life          hadeparture.Lifecycle
	role          boxroles.Role
	known, closed bool
	refusal       string
	opened        chan struct{}
	waitingAt     time.Time
}

func newFixedAdmission(getenv func(string) string, health *lbhealth.State) *fixedAdmission {
	if getenv("CARLOS_GROUP_ADMISSION") != "1" {
		return nil
	}
	a := &fixedAdmission{opened: make(chan struct{}), health: health, role: boxroles.Booting, group: getenv("CARLOS_BOX_REFERENCE") == "group"}
	health.SetHosting(false)
	enabled, _ := strconv.ParseBool(getenv("CARLOS_REGION_HA"))
	switch {
	case getenv("CARLOS_BOX_REFERENCE") == "group":
		a.refusal = "tenant admission is closed. this release does not support admission for group boxes. remove CARLOS_BOX_REFERENCE=group or use a release that supports group admission"
	case !enabled:
		a.refusal = "tenant admission is closed. CARLOS_GROUP_ADMISSION=1 requires CARLOS_REGION_HA=true. set CARLOS_REGION_HA=true or remove CARLOS_GROUP_ADMISSION=1"
	}
	return a
}
func (a *fixedAdmission) bind(s *activator.Service, b *activator.ExecBackend) {
	if a == nil {
		return
	}
	s.TenantAdmittedFunc = a.state.Admitted
	s.TenantAdmissionStartingFunc = a.TenantAdmissionStarting
	s.TenantStartAllowed = a.startAllowed
	s.TenantExempt = a.exempt
	s.TenantAdmissionClose = a.Close
	b.TenantStartAllowed = func(rt registry.Route) bool { return a.exempt(rt) || a.startAllowed() }
}
func (a *fixedAdmission) exempt(rt registry.Route) bool {
	return !a.group && (rt.Platform || rt.Unit != "" || rt.Backing == registry.BackingUnit)
}
func (a *fixedAdmission) setLifecycle(l hadeparture.Lifecycle) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.life = l
}
func (a *fixedAdmission) observe(f groupadmission.Facts) {
	if a == nil {
		return
	}
	a.state.Observe(f)
}
func (a *fixedAdmission) applyRole(role boxroles.Role, known bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if known && role != boxroles.Serve && role != boxroles.Drain && role != boxroles.Platform {
		return errors.New("admission_invalid_role")
	}
	if known {
		a.role = role
	}
	a.known = known
	return nil
}
func (a *fixedAdmission) startAllowed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.closed && a.refusal == "" && a.known && a.role == boxroles.Serve && a.state.Admitted()
}
func (a *fixedAdmission) EdgesRole() (boxroles.Role, bool, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.state.Admitted() {
		return boxroles.Booting, false, false
	}
	return a.role, true, false
}
func (a *fixedAdmission) EdgesPublished(role boxroles.Role, admitted, drained bool) {
	// Only a successful booting write proves the initial withdrawal. Later
	// successes or shared-store failures never clear this acknowledgment.
	if role == boxroles.Booting && !admitted && !drained {
		a.observe(groupadmission.Facts{RolePublished: true})
	}
}
func (a *fixedAdmission) tick(ctx context.Context) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.refusal != "" {
		return
	}
	if a.life != nil {
		select {
		case <-a.life.Started():
			a.state.Observe(groupadmission.Facts{TerminationStarted: true})
		default:
		}
	}
	if !a.state.Ready() {
		a.logWaitingLocked(time.Now())
		return
	}
	a.health.SetHosting(true)
	if a.state.Admitted() {
		return
	}
	if !a.known {
		a.logWaitingLocked(time.Now())
		return
	}
	if err := a.state.Admit(ctx, nil, nil, func() bool { return len(a.health.Failing(time.Now())) == 0 }); err == nil {
		close(a.opened)
		log.Print("tenant admission is open. accepting tenant work")
	} else {
		a.logWaitingLocked(time.Now())
	}
}
func (a *fixedAdmission) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.closed = true
	a.state.Close()
	a.health.SetHosting(false)
	log.Print("tenant admission is closed for shutdown")
}
func (a *fixedAdmission) armRoles(ctx context.Context, getenv func(string) string, ref string) {
	if a == nil {
		return
	}
	if a.refusal != "" {
		log.Print(a.refusal)
		return
	}
	if err := armBoxRoles(ctx, getenv, ref, a.applyRole); err != nil {
		a.mu.Lock()
		a.refusal = err.Error()
		a.mu.Unlock()
		log.Print(err)
		return
	}
	a.observe(groupadmission.Facts{EnvLoaded: true})
}

func (a *fixedAdmission) TenantAdmitted() bool                         { return a.state.Admitted() }
func (a *fixedAdmission) TenantAdmissionExempt(rt registry.Route) bool { return a.exempt(rt) }
func (a *fixedAdmission) CloseTenantAdmission()                        { a.Close() }

func wireAgentAdmission(admission *fixedAdmission, svc *activator.Service, eb *activator.ExecBackend, arm func() hadeparture.Lifecycle) edge.RunOption {
	if svc != nil {
		admission.bind(svc, eb)
	}
	if arm != nil {
		admission.setLifecycle(arm())
	}
	if admission == nil {
		return nil
	}
	return edge.WithHAAdmission(admission)
}
func runWorkerBootPassAfterAdmission(ctx context.Context, admission *fixedAdmission, list func() ([]registry.Route, error), wake func(registry.Route) error) {
	if admission != nil {
		select {
		case <-ctx.Done():
			return
		case <-admission.opened:
		}
		if ctx.Err() != nil || !admission.TenantAdmitted() {
			return
		}
	}
	// Reconcile can add workers while admission is closed.
	routes, err := list()
	if err != nil {
		log.Printf("agent: worker boot pass: list routes: %v", err)
		return
	}
	runWorkerBootPass(routes, wake)
}

func (a *fixedAdmission) TenantAdmissionStarting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.closed && !a.state.Admitted()
}

func (a *fixedAdmission) logWaitingLocked(now time.Time) {
	if !a.waitingAt.IsZero() && now.Sub(a.waitingAt) < time.Minute {
		return
	}
	a.waitingAt = now
	f := a.state.Facts()
	missing := []string{}
	for _, fact := range []struct {
		name  string
		ready bool
	}{
		{"EnvLoaded", f.EnvLoaded}, {"Reconciled", f.Reconciled},
		{"RolePublished", f.RolePublished}, {"TerminationStarted", f.TerminationStarted},
	} {
		if !fact.ready {
			missing = append(missing, fact.name)
		}
	}
	if !a.known {
		missing = append(missing, "KnownRole")
	}
	for _, failure := range a.health.Failing(now) {
		missing = append(missing, string(failure))
	}
	log.Printf("tenant admission is still closed. waiting for: %s", strings.Join(missing, ", "))
}
