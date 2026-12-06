package host

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// managedReadyBackstop bounds a joining box's ready.json reads when the
// serial does not move: at most one per minute.
const managedReadyBackstop = 60 * time.Second

// managedAdmissionDoor is the root door's admission half
// (*instancectl.Client in production).
type managedAdmissionDoor interface {
	ManagedAdmit(ctx context.Context, wire []byte) error
	ManagedAdmission(ctx context.Context) (managed, admitted bool, err error)
}

// managedHoldDoor is the root door's hold half (managed fleets 2c-lite,
// rule 21; *instancectl.Client in production): the agent relays the
// console's signed hold and reads root's hold id and held_active, and
// never writes hold state itself.
type managedHoldDoor interface {
	ManagedHold(ctx context.Context, wire []byte) (holdID string, err error)
	ManagedHoldState(ctx context.Context) (holdID string, heldActive int, err error)
}

// errManagedJoining refuses agent-side tenant work on a joining managed box.
var errManagedJoining = errors.New("managed box is joining its fleet: root has not admitted it")

// managedJoin is the agent's advisory view of root's admission on a managed
// box (managed fleets 2b-2). It never writes admission state: it relays the
// console's signed ready object to the root door and believes root's
// answer. Its predicate gates agent-side surfaces as a second layer; the
// systemd condition on every workload unit is the guarantee.
type managedJoin struct {
	id      managedboot.Identity
	pub     ed25519.PublicKey
	door    managedAdmissionDoor
	joining atomic.Bool
	logf    func(string, ...any)

	// refused is the one closed path (ruling T3-Q2 restated): an identity
	// that fails its checks, or fixed group admission configured on a
	// managed box. Set before the join is armed; every admission predicate
	// then stays closed whatever root says, and nothing is read or relayed.
	// The agent, edge, heartbeat and probes keep running.
	refused    bool
	refusedWhy string

	// onAdmit runs exactly once, at the flip: one full reconcile and the
	// worker boot pass (wired in runAgent).
	admitMu  sync.Mutex
	onAdmit  func()
	admitted bool // the flip happened (under admitMu)

	mu          sync.Mutex
	read        bool // the arming read happened
	lastRead    time.Time
	lastSerial  int64
	serialSeen  bool
	rootPending bool // root's answer is owed before any remote read
	lastRefusal time.Time
}

// rootAnswer is one GET /managed-admission outcome.
type rootAnswer int

const (
	rootUnknown rootAnswer = iota // the door did not answer
	rootJoining                   // managed, not admitted
	rootAdmitted
	rootNotManaged
)

// armedManagedJoin is the process's managedJoin; nil on a BYO box.
var armedManagedJoin atomic.Pointer[managedJoin]

// newManagedJoin is the agent's managedJoin, or nil on a BYO box (no
// identity file). A managed box whose identity fails its checks gets a
// refused join: closed for good, never a crash.
func newManagedJoin(ctx context.Context, c *instancectl.Client) *managedJoin {
	return newManagedJoinAt(ctx, "/", c, log.Printf)
}

// newManagedJoinAt is newManagedJoin for the box at root. ctx bounds its
// one arming query to root's door (with instancectl.DeadlineControl).
func newManagedJoinAt(ctx context.Context, root string, door managedAdmissionDoor, logf func(string, ...any)) *managedJoin {
	id, managed, err := managedIdentityAt(root)
	if !managed {
		return nil
	}
	j := &managedJoin{door: door, logf: logf}
	j.joining.Store(true)
	if err != nil {
		j.refuse("the managed box identity fails its checks (" + err.Error() + ")")
		return j
	}
	pub, err := base64.StdEncoding.DecodeString(id.ReleasePubkey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		j.refuse("the managed box identity carries no usable release key")
		return j
	}
	j.id, j.pub = id, pub
	ctx, cancel := context.WithTimeout(ctx, instancectl.DeadlineControl)
	defer cancel()
	switch j.askRoot(ctx) {
	case rootAdmitted:
		j.markAdmitted()
	case rootUnknown:
		j.rootPending = true
		fallthrough
	default:
		j.logf("agent: this managed box is joining its fleet. tenant work stays closed until root admits it")
	}
	return j
}

func (j *managedJoin) refuse(why string) {
	j.refused, j.refusedWhy = true, why
	j.logf("agent: ERROR managed box admission refused: %s. tenant work stays closed; status, probes and updates keep running", why)
}

// askRoot is one root-door query; only an admitted answer opens the box.
func (j *managedJoin) askRoot(ctx context.Context) rootAnswer {
	managed, admitted, err := j.door.ManagedAdmission(ctx)
	switch {
	case err != nil:
		j.logf("agent: managed admission: root door: %v", err)
		return rootUnknown
	case !managed:
		j.logf("agent: managed admission: root reports no managed identity; staying closed")
		return rootNotManaged
	case admitted:
		return rootAdmitted
	}
	return rootJoining
}

// Joining is true until root reports the box admitted, and for good on a
// refused join. Nil-safe: a BYO box is never joining.
func (j *managedJoin) Joining() bool { return j != nil && (j.refused || j.joining.Load()) }

// TenantAdmitted is the activator and edge hook: no tenant work while joining.
func (j *managedJoin) TenantAdmitted() bool { return !j.Joining() }

// TenantAdmissionExempt: nothing is exempt on a managed box, platform or
// named-unit routes included, so group exemptions never apply.
func (j *managedJoin) TenantAdmissionExempt(registry.Route) bool { return false }

// TenantAdmissionStarting makes the edge answer "starting" while joining.
func (j *managedJoin) TenantAdmissionStarting() bool { return true }

// readyLeg is the joining box's only ready.json reader, asked every fast
// tick after the serial read. It returns at once when admitted. Invariant
// (Astra R1 P1-1): a ready.json GET happens only in a tick where the root
// door has just answered managed and not admitted. After any relay
// (accepted, refused or its reply lost) and whenever root's answer is
// missing, the next action is a root-door query, never a remote read; root
// unreachable means no remote read that tick. A read is due at arming,
// once per changed serial, and otherwise at most once per
// managedReadyBackstop (a failed serial read leaves only the backstop).
// true means the box flipped to admitted now.
func (j *managedJoin) readyLeg(ctx context.Context, s release.Store, now time.Time, serial int64, serialOK bool) bool {
	if j == nil || !j.Joining() {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.refused {
		if now.Sub(j.lastRefusal) >= managedReadyBackstop {
			j.lastRefusal = now
			j.logf("agent: managed box admission refused: %s", j.refusedWhy)
		}
		return false
	}
	due := !j.read || now.Sub(j.lastRead) >= managedReadyBackstop
	if serialOK {
		if j.serialSeen && serial != j.lastSerial {
			due = true
		}
		j.lastSerial, j.serialSeen = serial, true
	}
	if !due && !j.rootPending {
		return false
	}
	switch j.askRoot(ctx) {
	case rootAdmitted:
		return j.markAdmitted()
	case rootUnknown:
		j.rootPending = true
		return false
	case rootNotManaged:
		j.rootPending = false
		return false
	}
	j.rootPending = false
	if !due {
		return false
	}
	j.read, j.lastRead = true, now
	wire, _, err := s.Get(ctx, managedReadyKeyFor(j.id))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			j.logf("agent: managed admission: ready read: %v", err)
		}
		return false
	}
	if _, err = managedboot.VerifyReady(j.pub, wire, j.id); err != nil {
		j.logf("agent: managed admission: ready object refused: %v", err)
		return false
	}
	// Whatever the relay's reply says, or if it is lost, root decides next.
	j.rootPending = true
	if err = j.door.ManagedAdmit(ctx, wire); err != nil {
		j.logf("agent: managed admission: relay to root: %v", err)
	}
	switch j.askRoot(ctx) {
	case rootAdmitted:
		return j.markAdmitted()
	case rootUnknown:
		return false
	}
	j.rootPending = false
	return false
}

// markAdmitted flips the join once and runs onAdmit once.
func (j *managedJoin) markAdmitted() bool {
	j.joining.Store(false)
	j.admitMu.Lock()
	first := !j.admitted
	j.admitted = true
	f := j.onAdmit
	j.admitMu.Unlock()
	if first {
		j.logf("agent: managed box admitted by root. tenant work opens")
		if f != nil {
			f()
		}
	}
	return first
}

// whenAdmitted runs f exactly once, when the box is admitted: now if it
// already is, else at the flip (Astra R1 P3-1: one boot-pass dispatch).
func (j *managedJoin) whenAdmitted(f func()) {
	j.admitMu.Lock()
	if j.admitted && !j.refused {
		j.admitMu.Unlock()
		f()
		return
	}
	j.onAdmit = f
	j.admitMu.Unlock()
}

// managedReadyKeyFor is the console's managedReadyKey for this box.
func managedReadyKeyFor(id managedboot.Identity) string {
	return "fleets/" + id.Fleet + "/boxes/" + id.Label + "/ready.json"
}

// bind hands the activator, the exec backend and the edge the join as their
// tenant admission. A managed box never builds fixedAdmission.
func (j *managedJoin) bind(s *activator.Service, b *activator.ExecBackend) edge.RunOption {
	if j == nil {
		return nil
	}
	if s != nil {
		s.TenantAdmittedFunc = j.TenantAdmitted
		s.TenantAdmissionStartingFunc = j.TenantAdmissionStarting
		s.TenantStartAllowed = j.TenantAdmitted
		s.TenantExempt = j.TenantAdmissionExempt
	}
	if b != nil {
		b.TenantStartAllowed = func(registry.Route) bool { return j.TenantAdmitted() }
	}
	return edge.WithHAAdmission(j)
}

// managedJoiningNow is the armed join's answer; false on a BYO box.
func managedJoiningNow() bool { return armedManagedJoin.Load().Joining() }

// managedGateStart wraps an agent-side unit start: refused while joining.
func managedGateStart(start func(string) error) func(string) error {
	return func(host string) error {
		if managedJoiningNow() {
			return errManagedJoining
		}
		return start(host)
	}
}

// managedRootGate is root's second-layer refusal on the root pass's start
// and restart callbacks: an error while root has not admitted this managed
// box (or cannot tell), nil on a BYO box and once admitted. The systemd
// condition is the guarantee; this only makes the refusal loud.
func managedRootGate(root string) func() error {
	return managedRootGateWith(func() (bool, bool, error) { return managedboot.RootAdmission(root) })
}

// managedRootGateWith is managedRootGate over an admission answer.
func managedRootGateWith(admission func() (managed, admitted bool, err error)) func() error {
	return func() error {
		managed, admitted, err := admission()
		if err != nil {
			return errors.Join(errManagedJoining, err)
		}
		if managed && !admitted {
			return errManagedJoining
		}
		return nil
	}
}

// managedGateErr wraps a root-pass func(string) error with gate.
func managedGateErr(gate func() error, f func(string) error) func(string) error {
	return func(s string) error {
		if err := gate(); err != nil {
			return err
		}
		return f(s)
	}
}

// managedGateCallback wraps a root-pass selected restart with gate.
func managedGateCallback(gate func() error, cb hostwrite.Callback) hostwrite.Callback {
	return func(ctx context.Context, sel hostwrite.Selection) error {
		if err := gate(); err != nil {
			return err
		}
		return cb(ctx, sel)
	}
}

// managedGatedUnitOps gates config sync's named-unit restarts (SyncUnits'
// UnitOps.Restart) with gate.
func managedGatedUnitOps(gate func() error, ops *appconfig.UnitOps) *appconfig.UnitOps {
	if ops != nil && ops.Restart != nil {
		ops.Restart = managedGateErr(gate, ops.Restart)
	}
	return ops
}

// errManagedGroupAdmission: a managed box takes its admission from root
// alone; CARLOS_GROUP_ADMISSION=1 on one is a configuration error.
var errManagedGroupAdmission = errors.New("this managed box is configured with CARLOS_GROUP_ADMISSION=1, which managed boxes do not support. tenant work stays closed. remove CARLOS_GROUP_ADMISSION from host.env")

// managedJoinProvision adds the join's live predicate to the reconcile
// configuration every provisioning loop keeps (ReconcileConfig.Joining).
func managedJoinProvision(j *managedJoin, inner func(*provision.ReconcileConfig)) func(*provision.ReconcileConfig) {
	if j == nil {
		return inner
	}
	return func(c *provision.ReconcileConfig) {
		if inner != nil {
			inner(c)
		}
		c.Joining = j.Joining
	}
}
