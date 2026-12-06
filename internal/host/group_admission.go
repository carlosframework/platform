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
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/registry"
)

var armedFixedAdmission atomic.Pointer[fixedAdmission]

type fixedAdmission struct {
	hairpinRetryState
	hairpin       func(bool) error
	hairpinCancel context.CancelFunc
	hairpinMu     sync.Mutex
	hairpinReady  atomic.Bool
	launchFailure string
	workMu        sync.Mutex
	workCtx       context.Context
	workCancel    context.CancelFunc
	workWG        sync.WaitGroup
	group         bool
	launch        *groupadmission.Launch
	completer     groupadmission.Completer
	allowed       atomic.Bool
	// startsClosed is set by the ingress drain's step 1 and never cleared:
	// the process exits after the drain (closeStartsForIngressDrain).
	startsClosed  atomic.Bool
	openOnce      sync.Once
	knownReaders  []string
	readers       func() edgesfile.ReaderSnapshot
	readerSelf    string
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
		a.refusal = "group_configuration_required"
	case !enabled:
		a.refusal = "tenant admission is closed. CARLOS_GROUP_ADMISSION=1 requires CARLOS_REGION_HA=true. set CARLOS_REGION_HA=true or remove CARLOS_GROUP_ADMISSION=1"
	}
	return a
}
func (a *fixedAdmission) bind(s *activator.Service, b *activator.ExecBackend) {
	if a == nil {
		return
	}
	s.TenantAdmittedFunc = a.TenantAdmitted
	s.TenantAdmissionStartingFunc = a.TenantAdmissionStarting
	s.TenantStartAllowed = a.startAllowed
	s.TenantExempt = a.exempt
	s.TenantAdmissionClose = a.Close
	s.TenantStartsClosed = a.startsClosed.Load
	b.TenantStartAllowed = func(rt registry.Route) bool { return !a.startsClosed.Load() && (a.exempt(rt) || a.startAllowed()) }
}

// closeStartsForIngressDrain is the fixed box's ingress drain, from its
// step 1 until the process exits (W6 spec §3): no tenant unit starts on
// this box, platform and unit routes included. Every one of those units
// is bound to the edge and ordered before the drain unit, so a start job
// would wait behind the drain unit's stop job, and in replace mode could
// cancel the edge's pending stop. A request that needs a wake here gets
// today's 503 with Retry-After; admission stays open, so running
// instances are served.
func (a *fixedAdmission) closeStartsForIngressDrain() {
	if a == nil {
		return
	}
	a.startsClosed.Store(true)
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

// reconciledObserved reports whether startup admission has observed its
// Reconciled fact (S3 polling part 4, rule 10): until it has, every
// reconcile pass judges every record. No group admission: true.
func (a *fixedAdmission) reconciledObserved() bool { return a == nil || a.state.Facts().Reconciled }
func (a *fixedAdmission) applyRole(role boxroles.Role, known bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if known && ((a.group && role != boxroles.Serve) || (role != boxroles.Serve && role != boxroles.Drain && role != boxroles.Platform)) {
		a.known = false
		a.allowed.Store(false)
		return errors.New("admission_invalid_role")
	}
	if known {
		a.role = role
	}
	a.known = known
	a.allowed.Store(!a.closed && a.refusal == "" && known && (!a.group || role == boxroles.Serve))
	return nil
}
func (a *fixedAdmission) startAllowed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.closed && !a.startsClosed.Load() && a.refusal == "" && a.known && a.role == boxroles.Serve && a.TenantAdmitted() && !(a.group && (startFenced() || drainStartsClosed()))
}

// drainStartsClosed is the agent's own start gate while it holds drain
// state (hadrainstate.go): closed from an acknowledged withdrawal until
// drain --cancel, so lifting the fence never opens a drain in progress. A
// seam for tests.
var drainStartsClosed = func() bool { return boxDrain.startClosed() }

// startFenced reads the retained start fence (hadrainfence.go, region HA
// §25.15 R3.1) at every start decision: a group member refuses every
// tenant start while a fence is present, from any agent incarnation. A
// seam for tests.
var startFenced = func() bool { return groupStartFence.fenced() }

func (a *fixedAdmission) EdgesRole() (boxroles.Role, bool, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.TenantAdmitted() {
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
	if a.closed || a.refusal != "" {
		a.mu.Unlock()
		return
	}
	if a.life != nil {
		select {
		case <-a.life.Started():
			a.state.Observe(groupadmission.Facts{TerminationStarted: true})
		default:
		}
	}
	if a.state.Admitted() {
		retry := a.hairpin != nil && !a.hairpinReady.Load()
		a.mu.Unlock()
		if retry {
			a.enableGroupHairpin()
		}
		return
	}
	if !a.state.Ready() || !a.known || (a.group && (a.launch == nil || a.completer == nil || a.role != boxroles.Serve)) {
		a.logWaitingLocked(time.Now())
		a.mu.Unlock()
		return
	}
	if a.hairpin == nil {
		a.health.SetHosting(true)
	}
	launch, complete := a.launch, a.completer
	a.mu.Unlock()
	// No orchestration lock spans the provider call. Close can win immediately.
	if err := a.state.Admit(ctx, launch, complete, a.initialHealthy); err == nil {
		if a.hairpin != nil {
			a.enableGroupHairpin()
			return
		}
		a.hairpinMu.Lock()
		a.mu.Lock()
		if !a.closed {
			a.hairpinReady.Store(true)
			a.openOnce.Do(func() { close(a.opened); log.Print("tenant admission is open. accepting tenant work") })
		}
		a.mu.Unlock()
		a.hairpinMu.Unlock()
	} else {
		a.mu.Lock()
		if a.group && !errors.Is(err, groupadmission.ErrNotReady) {
			code := groupLaunchFailureCode(err)
			if code != a.launchFailure {
				a.waitingAt = time.Time{}
			}
			a.launchFailure = code
		}
		a.logWaitingLocked(time.Now())
		a.mu.Unlock()
	}
}
func (a *fixedAdmission) initialHealthy() bool {
	now := a.admissionNow()
	if !a.allowed.Load() || !a.groupReadersReady(now) {
		return false
	}
	for _, failure := range a.health.Failing(now) {
		// Hosting stays false until root enables hairpin. It is the result
		// of this check, not a prerequisite for the first enable or a retry.
		if failure != lbhealth.CondHosting || a.hairpin == nil {
			return false
		}
	}
	return true
}
func (a *fixedAdmission) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	a.allowed.Store(false)
	a.state.Close()
	a.health.SetHosting(false)
	a.mu.Unlock()
	a.workMu.Lock()
	if a.workCancel != nil {
		a.workCancel()
	}
	a.workMu.Unlock()
	if a.hairpinCancel != nil {
		a.hairpinCancel()
	}
	a.hairpinMu.Lock()
	if a.hairpin != nil {
		if err := a.hairpin(false); err != nil {
			log.Printf("group hairpin closure failed: %v", err)
		}
	}
	a.hairpinMu.Unlock()
	a.workWG.Wait()
	log.Print("tenant admission is closed for shutdown")
}

// Work is registered before mutation; shutdown closes admission, cancels and
// joins registered import/ack operations before consumer shutdown proceeds.
func (a *fixedAdmission) beginDepartureWork(parent context.Context) (context.Context, func(), bool) {
	if a == nil || !a.group {
		return parent, func() {}, true
	}
	a.workMu.Lock()
	defer a.workMu.Unlock()
	if !a.startAllowed() {
		return parent, func() {}, false
	}
	if a.workCtx == nil {
		a.workCtx, a.workCancel = context.WithCancel(context.Background())
	}
	ctx, cancel := context.WithCancel(a.workCtx)
	stop := context.AfterFunc(parent, cancel)
	if parent.Err() != nil {
		cancel()
		stop()
		return ctx, func() {}, false
	}
	a.workWG.Add(1)
	return ctx, func() { stop(); cancel(); a.workWG.Done() }, true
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

func (a *fixedAdmission) TenantAdmitted() bool {
	return a.state.Admitted() && (a.hairpin == nil || a.hairpinReady.Load())
}

// GroupMember reports whether this box joined through a group reference
// (CARLOS_BOX_REFERENCE=group). The edge reads it: a group member's hub
// never lets a fleet-arm row skip tenant admission (hub HA spec §3.3).
func (a *fixedAdmission) GroupMember() bool                            { return a != nil && a.group }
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
	return !a.closed && !a.TenantAdmitted()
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
	if a.group && a.launchFailure != "" {
		missing = append(missing, a.launchFailure)
	}
	if a.group && !a.groupReadersReady(now) {
		missing = append(missing, "GroupReadersReady")
	}
	for _, failure := range a.health.Failing(now) {
		if failure == lbhealth.CondHosting && a.hairpin != nil {
			continue
		}
		missing = append(missing, string(failure))
	}
	if a.hairpin != nil && !a.hairpinReady.Load() {
		missing = append(missing, groupHairpinWaitText)
	}
	log.Printf("tenant admission is still closed. waiting for: %s", strings.Join(missing, ", "))
}

var errGroupReadersNotReady = errors.New("group_readers_not_ready")

// groupReadersReady gates publication and initial/maintenance admission only.
// Later dependency failures must not clear the admitted health latch.
func (a *fixedAdmission) groupReadersReady(now time.Time) bool {
	if a == nil || !a.group {
		return true
	}
	read, self := a.readers, a.readerSelf
	if read == nil {
		read = cachedGroupReaders
	}
	snapshot := read()
	if a.knownReaders != nil {
		snapshot.KnownReaders = append([]string(nil), a.knownReaders...)
	}
	if self == "" {
		self = snapshot.Self
	}
	return edgesfile.GroupReadersReady(snapshot, self, now)
}

type groupReaderSource struct {
	snapshot func() edgesfile.ReaderSnapshot
}

var armedGroupReaders atomic.Pointer[groupReaderSource]

func cachedGroupReaders() edgesfile.ReaderSnapshot {
	if s := armedGroupReaders.Load(); s != nil {
		return s.snapshot()
	}
	return edgesfile.ReaderSnapshot{}
}

func (a *fixedAdmission) departureAllowed() bool {
	return a == nil || !a.group || a.startAllowed()
}
