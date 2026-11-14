package host

// The drain verbs (region HA spec §25.4, §25.6 steps 2 to 5, §25.15 R3.1):
// group-maintenance drain, drain --cancel and fence-clear. They run as
// root under the apply lock, as every mutating verb does, so no apply runs
// beside a drain.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

var (
	errDrainFailed     = errors.New("drain failed")
	errDrainSocketDown = errors.New("the edge runs but its drain socket does not answer; the fence is removed, and the agent keeps its own start gate closed while it holds drain state")
	errDrainEdgeAbsent = errors.New("the drain socket does not answer and the edge process cannot be confirmed stopped; the fence is removed, and the agent keeps its own start gate closed while it holds drain state")
)

// The edge probe's two MainPID errors. Both read as status's existing
// "edge MainPID unavailable"; only errEdgeStopped is a confirmed stop.
var (
	// errEdgeStopped: systemctl answered MainPID 0, so no edge process
	// runs. It is the only probe answer that proves no agent is there.
	errEdgeStopped = errors.New("edge MainPID unavailable")
	// errEdgeMainPID: systemctl's answer was not a PID.
	errEdgeMainPID = errors.New("edge MainPID unavailable")
)

// maintenanceMainPID reads systemctl's MainPID answer: a running PID, a
// confirmed stop (errEdgeStopped), or a malformed answer (errEdgeMainPID).
func maintenanceMainPID(b []byte) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	switch {
	case err != nil || pid < 0:
		return 0, errEdgeMainPID
	case pid == 0:
		return 0, errEdgeStopped
	}
	return pid, nil
}

// edgeConfirmedStopped is the edge probe read three ways: confirmed
// stopped (true, nil); running (false, errDrainSocketDown); or unknown, a
// probe that failed, timed out or could not read the process's identity
// (false, errDrainEdgeAbsent).
func edgeConfirmedStopped(pid int, err error) (bool, error) {
	switch {
	case err == nil && pid > 0:
		return false, errDrainSocketDown
	case errors.Is(err, errEdgeStopped):
		return true, nil
	}
	return false, errDrainEdgeAbsent
}

// runDrain is drain <txn>: the withdraw step, the start fence, then the
// move step. It prints the agent's last report, and succeeds only when the
// report's result is ok. A fence of another transaction refuses before
// anything is asked.
//
// A rerun joins (branch review r1, Fable B1.2): when the agent reports
// this transaction's move step running or done, and this transaction's
// fence is present, the verb asks for the move again, which joins the
// running step or answers its report, rather than a withdraw the agent
// would refuse while the move runs. So a tool whose session dropped asks
// again and reads the same drain's outcome.
func (cmd *groupMaintenanceCommand) runDrain(ctx context.Context, out io.Writer) error {
	fence := cmd.fenceAt()
	f := fence.read()
	if f.Present && (f.Err != nil || f.Transaction != cmd.txn) {
		return errFenceOther
	}
	ctx, cancel := context.WithTimeout(ctx, haDrainCallBound)
	defer cancel()
	agent := cmd.agent()
	var rep *drainReport
	var err error
	if f.Present && cmd.moveUnderway(ctx, agent) {
		if rep, err = cmd.drainStep(ctx, agent, "move"); err != nil {
			return err
		}
	} else {
		if rep, err = cmd.drainStep(ctx, agent, "withdraw"); err != nil {
			return err
		}
		if rep.Result == "ok" {
			// The withdrawal is acknowledged: close the start gate (§25.4
			// step 2), retained across agent restarts. Installing a fence
			// only restricts, so root may act on the agent's ok here.
			if err = fence.install(cmd.txn, time.Now()); err != nil {
				return err
			}
			if rep, err = cmd.drainStep(ctx, agent, "move"); err != nil {
				return err
			}
		}
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	if _, err = out.Write(append(b, '\n')); err != nil {
		return err
	}
	if rep.Result != "ok" {
		return errDrainFailed
	}
	return nil
}

// moveUnderway is whether the agent says its drain of this transaction is
// at the move step, running or done: a rerun then joins it.
func (cmd *groupMaintenanceCommand) moveUnderway(ctx context.Context, agent drainCaller) bool {
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := agent(sctx, "status", "", nil)
	if err != nil || r.err() != nil || r.Status == nil {
		return false
	}
	s := r.Status
	return s.Transaction == cmd.txn && s.Step == "move" && (s.Result == "running" || s.Result == "ok")
}

// drainStep asks the agent for one step and returns its report.
func (cmd *groupMaintenanceCommand) drainStep(ctx context.Context, agent drainCaller, step string) (*drainReport, error) {
	r, err := agent(ctx, step, cmd.txn, cmd.peers)
	if err != nil {
		return nil, err
	}
	if err := r.err(); err != nil {
		return nil, err
	}
	if r.Report == nil {
		return nil, errors.New("the agent answered no report")
	}
	return r.Report, nil
}

// runDrainCancel is drain --cancel <txn>: the agent is asked to end its
// drain of txn, then the fence of txn goes. A fence of another transaction
// refuses, and nothing is asked or removed.
//
// The fence's removal reads only root's fence file (hadrain_call.go), never
// the agent's answer: an agent that keeps drain state (its cancel refused,
// or its socket not answering) keeps its own start gate closed until it
// cancels or restarts, and a restarted agent holds none. The verb still
// fails when the agent did not confirm, unless systemd says no edge
// process runs, so the operator knows the agent may still be draining.
func (cmd *groupMaintenanceCommand) runDrainCancel(ctx context.Context) error {
	fence := cmd.fenceAt()
	if f := fence.read(); f.Present && (f.Err != nil || f.Transaction != cmd.txn) {
		return errFenceOther
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r, callErr := cmd.agent()(ctx, "cancel", cmd.txn, nil)
	if callErr == nil {
		callErr = r.err()
	}
	if err := fence.remove(cmd.txn); err != nil {
		return err
	}
	if callErr == nil {
		return nil
	}
	pid, _, perr := cmd.edge(ctx)
	stopped, stopErr := edgeConfirmedStopped(pid, perr)
	switch {
	case stopped:
		return nil
	case errors.Is(callErr, errDrainAgentDown):
		return stopErr
	}
	return callErr
}

// handoverStatus is status's fence and drain fields: the fence read from
// disk, and one bounded ask of the agent's drain socket.
func (cmd *groupMaintenanceCommand) handoverStatus(ctx context.Context) (maintenanceFenceStatus, maintenanceDrainStatus) {
	fs := maintenanceFenceStatus{State: "absent"}
	switch f := cmd.fenceAt().read(); {
	case f.Present && f.Err != nil:
		fs.State, fs.Error = "unknown", maintenanceError(f.Err)
	case f.Present:
		txn := f.Transaction
		fs.State, fs.Transaction = "present", &txn
	}
	ds := maintenanceDrainStatus{State: "unknown"}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := cmd.agent()(sctx, "status", "", nil)
	if err == nil {
		err = r.err()
	}
	if err == nil && r.Status == nil {
		err = errors.New("the agent answered no status")
	}
	if err != nil {
		ds.Error = maintenanceError(err)
		return fs, ds
	}
	s := *r.Status
	ds.State = "known"
	ds.Incarnation, ds.Result = &s.Incarnation, &s.Result
	if s.Transaction != "" {
		ds.Transaction = &s.Transaction
	}
	if s.Step != "" {
		ds.Step = &s.Step
	}
	ds.Waiting = s.Waiting
	return fs, ds
}
