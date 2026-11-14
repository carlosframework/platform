package host

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/release"
)

const groupMaintenanceHelp = `Usage: carlos system group-maintenance {status|permit|revoke|prepare|apply|rollback|drain|fence-clear}
Root only, on a group member. Use through the attended Session Manager operator.
  prepare --sha256 <digest>
          Verify the configured signed pointer, cache its artifact and write a request.
          Check local restart configuration. No staging, repoint or restart.
          Makes cloud GETs only when attended and operator-invoked, never on a timer.
          The total prepare timeout is five minutes.
          previous_result reports the last outcome for this exact promotion.
          An applied, rolled-back or rollback-failed result leaves request_written false.
  apply   Run the normal permit-gated apply using the checked local host.env.
          On a group member use carlos system group-maintenance apply, never bare
          carlos system apply.
  rollback Restore this member's previous artifact using an explicit rollback permit.
          Use the same transaction and old/new digests after revoking the apply permit.
          Local only. A consumed rollback permit cannot be replayed.
  permit  Read at most 4096 bytes of permit JSON from stdin and install it.
  revoke  Remove the permit. Keep all consumed-action records.
  drain --peers=<box,...> <transaction>
          Drain this member for a planned handover: withdraw it and wait for every
          listed box, and any other box with an edges file, to acknowledge, install
          the start fence for the transaction, then move every awake host away and
          drain the connections. --peers lists every other box the operator's
          floor counted (empty when it counted none). Print the agent's JSON
          report. Exit 0 only when the report's result is ok.
  drain --cancel <transaction>
          End the drain of the transaction and remove its start fence.
  fence-clear <transaction>
          Remove the start fence of the transaction. Another transaction's fence
          is refused.
  status  Print one v1 JSON object, at most 8192 bytes. Make one local health GET.
Status includes edge.started_at in UTC at second precision, derived from kernel boot time and clock ticks.
It is a lower bound, up to two seconds early; compare with a generation at least two seconds later and check the edge identity has not changed.
Clock errors are in edge.started_at_error; edge.error describes the process.
accepted means the guard's validators accept this permit now; it is not readiness: check the action and its consumed flag too.
Status is local evidence, not proof of fresh admission or role publication.
Present and accepted is still not authorization for the operator.
The cloud facts are the operator's.
The operator must also check the published edges object for this process.
Exit codes: 0 success or help, 1 refused or failed, 2 invalid arguments.
Errors go to stderr, prefixed with "group-maintenance:". A held apply lock
refuses the command. Unknown status fields are null or state "unknown".
`

// RunGroupMaintenance returns an exit code so command errors never log.Fatal
// inside tests. Prepare and apply open a store; status remains local.
func RunGroupMaintenance(args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		if _, err := io.WriteString(out, groupMaintenanceHelp); err != nil {
			return 1
		}
		return 0
	}
	verb, value, err := maintenanceArguments(args)
	if err != nil {
		fmt.Fprint(stderr, groupMaintenanceHelp)
		return 2
	}
	var peers []string
	if verb == "drain" && len(args) == 3 {
		peers, _ = parseDrainPeersFlag(args[1])
	}
	digest, txn := value, ""
	if drainVerb(verb) {
		digest, txn = "", value
	}
	cmd := groupMaintenanceCommand{
		a:    &systemApplier{etcDir: "/etc", optDir: release.OptDir(), dataDir: dataDir(), ops: productionSysOps()},
		euid: os.Geteuid, root: "/", edge: maintenanceEdgeProcess,
		client: maintenanceHealthClient(nil), sha256: digest, txn: txn, peers: peers,
		startedAt: func(start string) (string, error) { return maintenanceProcessStartedAt("/proc", start) },
		configure: configureMaintenanceApplier,
	}
	if err := cmd.run(context.Background(), verb, in, out); err != nil {
		fmt.Fprintf(stderr, "group-maintenance: %v\n", err)
		return 1
	}
	return 0
}

type groupMaintenanceCommand struct {
	a    *systemApplier
	euid func() int
	// root anchors protected directory traversal. Production always uses /.
	root      string
	edge      func(context.Context) (int, string, error)
	client    *http.Client
	rename    func(int, string, int, string) error
	sha256    string
	startedAt func(string) (string, error)
	configure func(*systemApplier, map[string]string) error
	// txn is the drain verbs' transaction.
	txn string
	// peers is drain's --peers list, nil when the caller passed none (the
	// agent then refuses the drain).
	peers []string
	// fence and drainCall are the start fence and the agent call; zero
	// means production's (groupStartFence, execDrainCall: a child as the
	// agent's user, hadrain_call.go).
	fence     *fenceLocation
	drainCall drainCaller
}

// drainVerb is whether verb is one of the drain verbs, whose argument is a
// transaction.
func drainVerb(verb string) bool {
	return verb == "drain" || verb == "drain-cancel" || verb == "fence-clear"
}

func (cmd *groupMaintenanceCommand) fenceAt() fenceLocation {
	if cmd.fence != nil {
		return *cmd.fence
	}
	return groupStartFence
}

func (cmd *groupMaintenanceCommand) agent() drainCaller {
	if cmd.drainCall != nil {
		return cmd.drainCall
	}
	return execDrainCall
}

func (cmd *groupMaintenanceCommand) run(ctx context.Context, verb string, in io.Reader, out io.Writer) error {
	if cmd.euid() != 0 {
		return errors.New("root required")
	}
	c, err := cmd.a.maintenanceConfig()
	if err != nil {
		return err
	}
	if c == nil {
		return errors.New("group marker required")
	}
	if verb != "permit" && verb != "revoke" && verb != "status" && verb != "prepare" && verb != "apply" && verb != "rollback" && !drainVerb(verb) {
		return errors.New("unknown operation")
	}
	// Use the same lock and refusal behavior as system apply. Refuse before
	// reading stdin or probing the edge when an apply is already in progress.
	if verb != "status" {
		if err = os.MkdirAll(cmd.a.rootDir(), 0755); err != nil {
			return err
		}
	}
	// Group boxes always have an apply lock. Status on an incomplete tree
	// reports what exists without creating the root directory or lock file.
	lock, err := openMaintenanceLock(cmd.a.lockPath(), verb != "status")
	if err != nil && !(verb == "status" && errors.Is(err, os.ErrNotExist)) {
		return err
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	if lock != nil {
		if err = flockExclusiveNonblock(lock); err != nil {
			return errors.New("apply lock busy")
		}
	}
	// Check again under the mutation lock, and discard process-local permits.
	cmd.a.resetGroupMaintenance()
	c, err = cmd.a.maintenanceConfig()
	if err != nil {
		return err
	}
	if c == nil {
		return errors.New("group marker required")
	}
	if verb == "prepare" {
		return cmd.prepare(ctx, c, out)
	}
	if verb == "apply" {
		return cmd.apply(ctx, c)
	}
	if verb == "rollback" {
		return cmd.rollback(ctx, c)
	}
	switch verb {
	case "drain":
		return cmd.runDrain(ctx, out)
	case "drain-cancel":
		return cmd.runDrainCancel(ctx)
	case "fence-clear":
		// Root's fence file only (hadrain_call.go): an agent still holding
		// drain state keeps its own start gate closed until its cancel.
		return cmd.fenceAt().remove(cmd.txn)
	}
	var body []byte
	var permit groupMaintenancePermit
	if verb == "permit" {
		body, err = io.ReadAll(io.LimitReader(in, 4097))
		if err != nil {
			return err
		}
		permit, err = cmd.a.validateMaintenancePermit(body, c)
		if err != nil {
			return err
		}
	}
	g := cmd.a.maintenance()
	dir, err := openMaintenanceDirectory(cmd.root, g.dir, g.owner, verb == "permit")
	if err != nil && !(errors.Is(err, os.ErrNotExist) && verb != "permit") {
		return err
	}
	if dir != nil {
		defer dir.Close()
	}
	switch verb {
	case "permit":
		if err = cmd.a.validateMaintenanceArtifact(permit); err != nil {
			return err
		}
		if err = cmd.a.maintenanceUnconsumed(permit); err != nil {
			return err
		}
		return replaceMaintenancePermit(dir, body, g.owner, cmd.rename)
	case "revoke":
		if dir == nil {
			return nil
		}
		return revokeMaintenancePermit(dir)
	default:
		permitStatus := cmd.permitStatus(c, dir != nil)
		if lock != nil {
			if err = lock.Close(); err != nil {
				return err
			}
			lock = nil
		}
		return cmd.status(ctx, c, permitStatus, out)
	}
}

type groupMaintenanceStatus struct {
	V            int                      `json:"v"`
	Instance     string                   `json:"iid"`
	BootID       string                   `json:"boot_id"`
	Account      string                   `json:"account"`
	Region       string                   `json:"region"`
	Group        string                   `json:"group"`
	ConfigDigest string                   `json:"config_digest"`
	BoxRef       string                   `json:"box_ref"`
	Edge         maintenanceProcessStatus `json:"edge"`
	BinarySHA256 *string                  `json:"binary_sha256"`
	BinaryError  *string                  `json:"binary_error"`
	Permit       maintenancePermitStatus  `json:"permit"`
	Health       maintenanceHealthStatus  `json:"health"`
	// Fence and Drain are the planned-handover state (region HA §25.4,
	// §25.15 R3.1): the start fence on disk, and the agent's drain and
	// incarnation, for the roll tool's pre-action check (H5).
	Fence maintenanceFenceStatus `json:"fence"`
	Drain maintenanceDrainStatus `json:"drain"`
}
type maintenanceFenceStatus struct {
	State       string  `json:"state"`
	Transaction *string `json:"transaction"`
	Error       *string `json:"error"`
}
type maintenanceDrainStatus struct {
	State       string  `json:"state"`
	Incarnation *string `json:"incarnation"`
	Transaction *string `json:"transaction"`
	Step        *string `json:"step"`
	Result      *string `json:"result"`
	Error       *string `json:"error"`
	// Waiting is what the agent's move step waits on to settle, or gave
	// up waiting on, by host (#1062); null when it is not waiting.
	Waiting *drainWaiting `json:"waiting"`
}
type maintenanceProcessStatus struct {
	State          string  `json:"state"`
	PID            *int    `json:"pid"`
	StartTime      *string `json:"start_time"`
	StartedAt      *string `json:"started_at"`
	StartedAtError *string `json:"started_at_error"`
	Identity       *string `json:"identity"`
	Error          *string `json:"error"`
}
type maintenancePermitStatus struct {
	State            string  `json:"state"`
	Transaction      *string `json:"transaction"`
	Action           *string `json:"action"`
	Expires          *int64  `json:"expires"`
	Consumed         *bool   `json:"consumed"`
	Accepted         *bool   `json:"accepted"`
	RollbackConsumed *bool   `json:"rollback_consumed"`
	Error            *string `json:"error"`
}
type maintenanceHealthStatus struct {
	State string  `json:"state"`
	Code  *int    `json:"code"`
	Error *string `json:"error"`
}

func maintenanceError(err error) *string {
	if err == nil {
		return nil
	}
	s := err.Error()
	if len(s) > 256 {
		s = s[:256]
	}
	return &s
}
func maintenanceHealthClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: time.Second}).DialContext, DisableKeepAlives: true}
	}
	return &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Read the permit and consumption records while the command holds the apply
// lock, before process and health probes can delay an operator mutation.
func (cmd *groupMaintenanceCommand) permitStatus(c *hostenv.GroupConfig, hasDir bool) maintenancePermitStatus {
	s := maintenancePermitStatus{State: "absent"}
	if hasDir {
		g := cmd.a.maintenance()
		b, err := g.read(filepath.Join(g.dir, "permit.json"), g.owner, 0600)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			s.State = "unknown"
			s.Error = maintenanceError(err)
		default:
			validated, validationErr := cmd.a.validateMaintenancePermit(b, c)
			if validationErr == nil {
				validationErr = cmd.a.validateMaintenanceArtifact(validated)
			}
			accepted := validationErr == nil
			s.Accepted = &accepted
			var p groupMaintenancePermit
			if err = decodeMaintenancePermit(b, &p); err != nil || !groupTransactionID.MatchString(p.Transaction) || (p.Action != "apply" && p.Action != "rollback" && p.Action != "repair" && p.Action != "install") {
				s.State = "unknown"
				s.Error = maintenanceError(errGroupMaintenance)
			} else {
				s.State = "present"
				s.Transaction = &p.Transaction
				s.Action = &p.Action
				s.Expires = &p.Expires
				consumed := func(action string) *bool {
					_, err := os.Lstat(filepath.Join(g.dir, "used-"+p.Transaction+"-"+action))
					if err == nil || errors.Is(err, os.ErrNotExist) {
						used := err == nil
						return &used
					}
					s.Error = maintenanceError(err)
					return nil
				}
				s.Consumed = consumed(p.Action)
				if p.AllowRollback {
					s.RollbackConsumed = consumed("rollback")
				}
			}
		}
	}
	return s
}

func (cmd *groupMaintenanceCommand) status(ctx context.Context, c *hostenv.GroupConfig, permit maintenancePermitStatus, out io.Writer) error {
	s := groupMaintenanceStatus{V: 1, Instance: c.InstanceID, BootID: c.BootID, Account: c.Account, Region: c.AWSRegion, Group: c.Group, ConfigDigest: c.ConfigDigest, BoxRef: groupReferenceOf(c.Account, c.InstanceID), Permit: permit, Health: maintenanceHealthStatus{State: "unknown"}, Edge: maintenanceProcessStatus{State: "unknown"}}
	s.Fence, s.Drain = cmd.handoverStatus(ctx)
	digest, err := maintenanceBinaryDigest(systemBinaryPath(cmd.a.optDir))
	if err == nil {
		s.BinarySHA256 = &digest
	} else {
		s.BinaryError = maintenanceError(err)
	}
	pid, start, processErr := cmd.edge(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+lbhealth.Path, nil)
	if err != nil {
		return err
	}
	resp, err := cmd.client.Do(req)
	if err != nil {
		s.Health.Error = maintenanceError(err)
	} else {
		resp.Body.Close()
		s.Health.Code = &resp.StatusCode
		s.Health.State = "unhealthy"
		if resp.StatusCode == http.StatusOK {
			s.Health.State = "healthy"
		}
	}
	// A health response from a process that changed during the probe cannot
	// establish readiness for the start identity returned to the operator.
	afterPID, afterStart, afterErr := cmd.edge(ctx)
	if processErr == nil && afterErr == nil && pid > 0 && start != "" && pid == afterPID && start == afterStart {
		identity := fmt.Sprintf("%s:%d:%s", c.BootID, pid, start)
		s.Edge = maintenanceProcessStatus{State: "known", PID: &pid, StartTime: &start, Identity: &identity}
		if cmd.startedAt != nil {
			at, err := cmd.startedAt(start)
			if err != nil {
				s.Edge.StartedAtError = maintenanceError(err)
			} else {
				s.Edge.StartedAt = &at
			}
		} else {
			s.Edge.StartedAtError = maintenanceError(errors.New("process clock unavailable"))
		}
	} else {
		if processErr == nil {
			processErr = afterErr
		}
		if processErr == nil {
			processErr = errors.New("edge process changed")
		}
		s.Edge.Error = maintenanceError(processErr)
		s.Health.State = "unknown"
		s.Health.Error = maintenanceError(errors.New("edge process unknown"))
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(b)+1 > 8192 {
		return errors.New("status exceeds 8192 bytes")
	}
	_, err = out.Write(append(b, '\n'))
	return err
}

func maintenanceArguments(args []string) (string, string, error) {
	if len(args) == 0 {
		return "", "", errGroupMaintenance
	}
	if args[0] == "prepare" {
		fs := flag.NewFlagSet("prepare", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		digest := fs.String("sha256", "", "artifact digest")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || !groupDigest(*digest) {
			return "", "", errGroupMaintenance
		}
		return "prepare", *digest, nil
	}
	if len(args) == 1 && (args[0] == "permit" || args[0] == "revoke" || args[0] == "status" || args[0] == "apply" || args[0] == "rollback") {
		return args[0], "", nil
	}
	// A transaction argument never starts with "-", so a flag is never
	// read as one.
	txn := func(s string) bool { return groupTransactionID.MatchString(s) && s[0] != '-' }
	switch {
	case len(args) == 2 && args[0] == "drain" && txn(args[1]):
		// No --peers: an older verb. Accepted here so the agent's refusal
		// is reported; the drain refuses before any move.
		return "drain", args[1], nil
	case len(args) == 3 && args[0] == "drain" && strings.HasPrefix(args[1], drainPeersFlag) && txn(args[2]):
		if _, ok := parseDrainPeersFlag(args[1]); !ok {
			return "", "", errGroupMaintenance
		}
		return "drain", args[2], nil
	case len(args) == 3 && args[0] == "drain" && args[1] == "--cancel" && txn(args[2]):
		return "drain-cancel", args[2], nil
	case len(args) == 2 && args[0] == "fence-clear" && txn(args[1]):
		return "fence-clear", args[1], nil
	}
	return "", "", errGroupMaintenance
}
