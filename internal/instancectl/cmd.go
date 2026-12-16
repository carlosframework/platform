package instancectl

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

func (s *Server) cmdPoll() time.Duration {
	if s.cmdPollEvery > 0 {
		return s.cmdPollEvery
	}
	return 250 * time.Millisecond
}

func (s *Server) cmdWait() time.Duration {
	if s.cmdWaitBound > 0 {
		return s.cmdWaitBound
	}
	return 30 * time.Second
}

func (s *Server) cmdStartWait() time.Duration {
	if s.cmdStartBound > 0 {
		return s.cmdStartBound
	}
	return 10 * time.Second
}

// handleOneShot is POST /cmd and POST /tty: it starts host's unit of the
// one-shot role (cmd, or tty for an interactive session) and answers at
// once with the new invocation (run spec §5.4); /seed blocks, this never
// does. The agent stops a one-shot unit after every run, so a unit still
// loaded (active, activating, deactivating) belongs to a run this request
// must not end: it is refused, never restarted. A failed one is reset
// first, or start would keep its old result. Each role has its own unit,
// exe sources and lock, so a session and a command run side by side.
func (s *Server) handleOneShot(role Role) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.startOneShot(w, r, role)
	}
}

func (s *Server) startOneShot(w http.ResponseWriter, r *http.Request, role Role) {
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		http.Error(w, execsandbox.ErrRole.Error(), 503)
		return
	}
	if !OneShot(role) {
		http.Error(w, "role "+string(role)+" is not a one-shot role", http.StatusInternalServerError)
		return
	}
	req, err := s.parseTierRequest(r, verbShape{tier: true, exe: true, cmd: true, rootfs: true})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.rootfs() {
		s.startRootfsCmd(w, r, req, role)
		return
	}
	// One start per role and host at a time: a second request waits here,
	// then reads the unit loaded and is refused, instead of racing the
	// first one's invocation check and stopping its command. Another role's
	// start on the same host never waits on it (PF-7).
	lock := s.oneShotLock(role, req.host)
	lock.Lock()
	defer lock.Unlock()
	ctx := r.Context()
	unit := UnitName(role, req.host)
	// The host's owner is read once, under the role's lock, and registered
	// until this start returns: the check, the jit decision and the
	// drop-in's stamp use it (#405), and a different owner's start or
	// egress restart meanwhile is refused, as this one is before it touches
	// anything while another owner's is in flight (P1-1 ruling).
	owner, ownerErr, release, err := s.claimHostOwner(req.host)
	if err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusConflict)
		return
	}
	defer release()
	switch state := s.showValue(ctx, "ActiveState", unit); state {
	case "active", "activating", "deactivating", "reloading", "refreshing":
		http.Error(w, string(role)+": "+unit+" is "+state, http.StatusConflict)
		return
	case "failed":
		if out, err := s.Systemctl(ctx, "reset-failed", unit); err != nil {
			http.Error(w, "reset-failed: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
			return
		}
	}
	// With generations on, the agent names the serving generation's staged
	// build, which root validates before it lays out the mount, as for the
	// legacy sidecar (zero-downtime spec §7.5). Without one, the live link,
	// as the seed.
	if s.refuseStagedExe(w, req, unit, owner, ownerErr) {
		return
	}
	version, jit := s.resolveBinaryJIT(owner, req.host, req.exe)
	if s.refuseJIT(w, req.host, unit, jit) {
		return
	}
	// The command's executable is laid out at its role's own source (merge
	// ruling M4), never at the host's app, which an instance or sidecar
	// start may be rewriting for a different build at this moment, nor at
	// the other one-shot role's.
	if s.refuseStart(w, req.host, unit, func() error { return s.ensureCmdExeAt(role, req.host, req.exe) }) {
		return
	}
	if _, err := s.jitOwnerGate(ctx, req.host, unit, owner, wantOf(jit), false); err != nil {
		http.Error(w, "not starting "+unit+": "+err.Error(), http.StatusBadGateway)
		return
	}
	// A command runs beside an awake instance, whose own start set the
	// slice. With generations on the slice is the generation parent, and a
	// swap may have raised it to two tiers (zero-downtime spec §7.3); its
	// restore is the swap owner's. So a populated slice is left alone, as
	// startGen and the sidecar's start leave it, and only a cold one gets
	// the tier.
	if s.slicePopulated(req.host) {
		s.logf("instance-control: %s: slice populated, leaving its limit to the instance's owner", req.host)
	} else if err := s.setTier(ctx, req.host, req.tier); err != nil {
		http.Error(w, "set-property: "+err.Error(), http.StatusBadGateway)
		return
	}
	// The egress allow is asserted on a populated slice too (#328).
	if err := s.Egress.AssertStart(ctx, req.host); err != nil {
		http.Error(w, "egress: "+err.Error(), http.StatusBadGateway)
		return
	}
	before := s.showValue(ctx, "InvocationID", unit)
	if out, err := s.Systemctl(ctx, "start", "--no-block", unit); err != nil {
		http.Error(w, "start: "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	// --no-block returns once the job is queued; the invocation exists
	// once the job runs.
	deadline := time.Now().Add(s.cmdStartWait())
	for {
		if inv := s.showValue(ctx, "InvocationID", unit); inv != "" && inv != before {
			// The command must run with the MemoryDenyWriteExecute this
			// start decided (#405 decision 8). Otherwise the reload is owed
			// and the unit is stopped and waited on, on a context the
			// client cannot cancel; its drop-in stays for the next start's
			// gate. A failed reading reads as "" and is refused the same.
			if err := checkMDWE(unit, s.showValue(ctx, "MemoryDenyWriteExecute", unit), jit); err != nil {
				s.markJITReloadOwed()
				s.logf("instance-control: %s: %v; stopping it", req.host, err)
				s.abandonUnit(ctx, w, req.host, unit, err.Error(), func(...string) error { return nil })
				return
			}
			s.logf("instance-control: %s: started %s%s memory.max=%d%s", req.host, unit, fromVersion(version), req.tier.MemoryMax, jitNote(jit))
			writeJSON(w, http.StatusOK, StartResponse{Unit: unit, Sandbox: s.effectiveSandbox(), InvocationID: inv})
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			s.stopUnit(dctx, unit)
			cancel()
			http.Error(w, string(role)+": "+unit+" showed no new invocation", http.StatusBadGateway)
			return
		}
		time.Sleep(s.cmdPoll())
	}
}

// oneShotKey keys the one-shot start locks: a role and a host (PF-7).
type oneShotKey struct {
	role Role
	host string
}

// oneShotLock is the lock of role's starts and cleanups on host.
func (s *Server) oneShotLock(role Role, host string) *sync.Mutex {
	lock, _ := s.cmdLocks.LoadOrStore(oneShotKey{role, host}, new(sync.Mutex))
	return lock.(*sync.Mutex)
}

// handleOneShotStatus is GET /cmd/{host} and GET /tty/{host}, the bounded
// long-poll of the role's unit: it answers as soon as the named invocation
// is done or gone, and running at the bound.
func (s *Server) handleOneShotStatus(role Role) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.oneShotStatus(w, r, role)
	}
}

func (s *Server) oneShotStatus(w http.ResponseWriter, r *http.Request, role Role) {
	if !OneShot(role) {
		http.Error(w, "role "+string(role)+" is not a one-shot role", http.StatusInternalServerError)
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.Error(w, fmt.Sprintf("host %q is not a host", host), http.StatusBadRequest)
		return
	}
	want := r.URL.Query().Get("invocation")
	if want == "" {
		http.Error(w, "invocation is required", http.StatusBadRequest)
		return
	}
	// The poll follows the termination verbs' rule (Astra R1 finding 6):
	// runtime=rootfs alone picks the role's rootfs unit, an image field is
	// a 400, and role=worker or worker= without it is refused as everywhere.
	req, err := parseQuery(host, r.URL.Query(), verbShape{rootfsStop: true})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Each poll is its route's role's alone (task 11 fix F2, PF-7): a role
	// field naming any other role is a 400 on either runtime, so no request
	// is read as a poll of a unit it does not name.
	if q := r.URL.Query(); q.Has("role") && q.Get("role") != string(role) {
		http.Error(w, fmt.Sprintf("role %q is not %s: the %s poll is the %s role's", q.Get("role"), role, role, role), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	unit := UnitName(role, host)
	if req.rootfs() {
		unit = RootfsUnitName(role, host)
	}
	deadline := time.Now().Add(s.cmdWait())
	for {
		out, err := s.Systemctl(ctx, "show", "-p", "InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode", unit)
		if err != nil {
			http.Error(w, "show: "+err.Error(), http.StatusBadGateway)
			return
		}
		st := cmdStatusOf(parseShow(out), want)
		if st.State != CmdRunning || !time.Now().Before(deadline) {
			writeJSON(w, http.StatusOK, st)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.cmdPoll()):
		}
	}
}

// cmdStatusOf reads one show for the named invocation.
func cmdStatusOf(m map[string]string, want string) CmdStatus {
	st := CmdStatus{InvocationID: m["InvocationID"], Result: m["Result"], Status: m["ExecMainStatus"], Code: m["ExecMainCode"]}
	active, sub := m["ActiveState"], m["SubState"]
	switch {
	case st.InvocationID != want:
		st.State = CmdGone
	case active == "failed", active == "inactive", active == "active" && sub == "exited":
		st.State = CmdDone
	default:
		st.State = CmdRunning
	}
	return st
}

// cleanCmdExe removes host's executable sources of one one-shot role (cmd
// or tty) after that role's unit has stopped: the binary unit's two links
// (removeCmdExe), or with rootfs the role's rootfs unit's layout
// (<iid>/rootfs/<role>) and its jit drop-in. It holds the role's lock on
// the host, so a start of that role cannot be laying them out meanwhile.
// The binary links stay for a unit that is not inactive or failed (a start
// that has since begun). The rootfs layout goes only through
// removeRootfsUnitFiles's proof (task 11 fixes E2 and E2c), whose refusal,
// a failed state query included, is returned.
func (s *Server) cleanCmdExe(ctx context.Context, role Role, host string, rootfs bool) error {
	if !OneShot(role) {
		return fmt.Errorf("role %s is not a one-shot role", role)
	}
	lock := s.oneShotLock(role, host)
	lock.Lock()
	defer lock.Unlock()
	unit := UnitName(role, host)
	if rootfs {
		unit = RootfsUnitName(role, host)
	}
	if rootfs {
		// The rootfs layout goes only through the proof, which keeps a
		// failed state query or a state other than inactive or failed as
		// an error (task 11 fix E2c), and only under the unit's lock (fix
		// E6). A one-shot start takes that lock after its preflight and
		// holds it through its layout, systemctl start and its own cleanup,
		// all under this same role lock, so here the unit's lock is free
		// unless a sweep has it: stopRootfs answers 502, files kept.
		hold, ok := s.tryHoldRootfsUnit(unit)
		if !ok {
			return errRootfsUnitInFlight(unit)
		}
		defer hold.release()
		return s.removeRootfsUnitFiles(ctx, hold, host, unit, func() { s.removeRootfsFiles(unit) })
	}
	switch s.showValue(ctx, "ActiveState", unit) {
	case "inactive", "failed":
		s.removeCmdExe(role, provision.InstanceID(host))
	}
	return nil
}
