package host

// The drain verbs' agent RPC, with root's privileges dropped (branch review
// r1, Astra B1.3 and the census). The agent's drain socket and its
// directory are the agent's own (hadrain_socket_linux.go), so root never
// opens, dials or follows that path. A root verb runs this binary again as
// a child, through the registry child's pattern (registrychild_exec_linux.go:
// the pinned /proc/self/exe, no new privileges, an empty environment, "/"
// as its directory); the child drops to the agent's user before it reads
// anything (registryChildHarden: no supplementary groups, uid and gid of
// carlos, not dumpable), dials the socket as that user, and prints one
// drainCallResult. Root reads at most drainCallMax bytes of it from a pipe.
//
// What root does with an answer:
//   - relays it: drain prints the agent's report; status reports the drain
//     fields; drain --cancel reports whether the agent ended its drain;
//   - after the withdraw step, installs the start fence when the report
//     says ok. That only restricts: the fence refuses tenant starts on this
//     box, which the agent's user could do to itself anyway;
//   - drain joins a move step the agent reports running or done for the
//     same transaction, rather than asking for a withdraw it would refuse.
//
// Root's fence removals (drain --cancel, fence-clear) read only root's own
// fence file and never depend on an answer. They are safe without asking
// the agent because a running agent that holds drain state keeps its own
// start gate closed (haDrainState.startClosed) until its own cancel, and an
// agent that restarts holds none.
//
// The same child carries the fixed box's ingress drain for apply and
// rollback (W6 spec §5.3): op ingress, transaction "-", answered with the
// agent's ingress report. The drain unit's ExecStop reaches the same route
// without root, already as the agent's user (__ingress-drain,
// ingressDrainEntry below).
//
// It also carries the edge's trust barrier verbs (edge PPv2 spec §4.7,
// edgetrust.go): ops trust-barrier, trust-resume and trust-status,
// transaction "-", answered with the edge's trustResult. Root prints it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// maxDrainPeers bounds the boxes one drain request names (the verb's
// grouproll.MaxDrainPeers).
const maxDrainPeers = 256

// drainPeerRef is a box reference as an edges key names it.
var drainPeerRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// validDrainPeers is whether peers is a drain request's acknowledgement
// population (region HA §25.4 step 1): present (never nil), at most
// maxDrainPeers references in the edges-key grammar, no duplicates. An
// empty list is valid: the verb's floor counted no other box.
func validDrainPeers(peers []string) bool {
	if peers == nil || len(peers) > maxDrainPeers {
		return false
	}
	seen := make(map[string]bool, len(peers))
	for _, p := range peers {
		if !drainPeerRef.MatchString(p) || seen[p] {
			return false
		}
		seen[p] = true
	}
	return true
}

// drainPeersFlag is the --peers=<a,b,...> argument the verb passes to drain
// and root passes to the child; "--peers=" is the empty list.
const drainPeersFlag = "--peers="

// parseDrainPeersFlag reads a --peers= argument; ok is false for anything
// that is not one, or whose list is not valid.
func parseDrainPeersFlag(arg string) ([]string, bool) {
	list, ok := strings.CutPrefix(arg, drainPeersFlag)
	if !ok {
		return nil, false
	}
	peers := []string{}
	if list != "" {
		peers = strings.Split(list, ",")
	}
	if !validDrainPeers(peers) {
		return nil, false
	}
	return peers, true
}

// drainPeersArg is peers as a --peers= argument.
func drainPeersArg(peers []string) string {
	return drainPeersFlag + strings.Join(peers, ",")
}

// drainCallCommand is the child's private entry point, before CLI dispatch.
const drainCallCommand = "__drain-call"

// drainCallMax bounds the child's answer: the agent's own 4 MiB report
// cap plus the envelope.
const drainCallMax = 4<<20 + 4096

// drainCallResult is the child's one answer.
type drainCallResult struct {
	V int `json:"v"`
	// AgentDown: the socket did not accept the child's dial (no agent, or
	// one whose socket is not serving).
	AgentDown bool `json:"agent_down,omitempty"`
	// NoRoute: the socket answered 404, from an agent older than the route
	// asked for.
	NoRoute bool `json:"no_route,omitempty"`
	// Error is the call's failure, agent text included.
	Error   string         `json:"error,omitempty"`
	Report  *drainReport   `json:"report,omitempty"`
	Status  *drainStatus   `json:"status,omitempty"`
	Ingress *ingressReport `json:"ingress,omitempty"`
	Trust   *trustResult   `json:"trust,omitempty"`
}

// err is the call's failure as an error.
func (r drainCallResult) err() error {
	switch {
	case r.AgentDown:
		return errDrainAgentDown
	case r.Error != "":
		return errors.New(r.Error)
	}
	return nil
}

// drainCaller makes one call of the agent's drain socket: op is withdraw,
// move, cancel, status, ingress or a trust verb (edgeTrustVerb). peers is withdraw's and move's acknowledgement
// population as the verb passed it, nil when it passed none (the agent
// then refuses the step). A transport failure of the caller itself (the
// child did not run or answered nothing usable) is the error; the agent's
// answer, a refusal included, is the result.
type drainCaller func(ctx context.Context, op, txn string, peers []string) (drainCallResult, error)

// drainCallOp is whether op is a call the child makes.
func drainCallOp(op string) bool {
	return op == "withdraw" || op == "move" || op == "cancel" || op == "status" || op == "ingress" || edgeTrustVerb(op)
}

// drainCallTxnless is whether op takes no transaction ("-" on the child's
// command line).
func drainCallTxnless(op string) bool {
	return op == "status" || op == "ingress" || edgeTrustVerb(op)
}

// socketDrainCall is the call itself over c: the child's body, and the
// in-process caller tests use.
func socketDrainCall(c *drainClient) drainCaller {
	return func(ctx context.Context, op, txn string, peers []string) (drainCallResult, error) {
		r := drainCallResult{V: 1}
		var err error
		switch op {
		case "withdraw", "move":
			r.Report, err = c.step(ctx, op, txn, peers)
		case "cancel":
			err = c.cancel(ctx, txn)
		case "status":
			var s drainStatus
			if s, err = c.status(ctx); err == nil {
				r.Status = &s
			}
		case "ingress":
			r.Ingress, err = c.ingressDrain(ctx)
		case "trust-barrier", "trust-resume", "trust-status":
			r.Trust, err = c.trust(ctx, op)
		default:
			return r, errGroupMaintenance
		}
		if err != nil {
			r.AgentDown = errors.Is(err, errDrainAgentDown)
			r.NoRoute = errors.Is(err, errDrainNoRoute)
			r.Error = err.Error()
		}
		return r, nil
	}
}

// drainCallArgs reads the child's arguments: an op and a transaction ("-"
// for status, ingress and the trust ops), then for withdraw and move a --peers= list when root was
// given one (peers nil when not).
func drainCallArgs(args []string) (op, txn string, peers []string, err error) {
	if (len(args) != 2 && len(args) != 3) || !drainCallOp(args[0]) {
		return "", "", nil, errGroupMaintenance
	}
	op, txn = args[0], args[1]
	if len(args) == 3 {
		var ok bool
		if op != "withdraw" && op != "move" {
			return "", "", nil, errGroupMaintenance
		}
		if peers, ok = parseDrainPeersFlag(args[2]); !ok {
			return "", "", nil, errGroupMaintenance
		}
	}
	if drainCallTxnless(op) {
		if txn != "-" {
			return "", "", nil, errGroupMaintenance
		}
		return op, "", nil, nil
	}
	if !groupTransactionID.MatchString(txn) || txn[0] == '-' {
		return "", "", nil, errGroupMaintenance
	}
	return op, txn, peers, nil
}

// runDrainCallBody is the child after its privileges are dropped: one call
// over the socket at path, its answer printed as one JSON line.
func runDrainCallBody(ctx context.Context, args []string, path string, out io.Writer) error {
	op, txn, peers, err := drainCallArgs(args)
	if err != nil {
		return err
	}
	bound := haDrainCallBound
	switch {
	case op == "ingress":
		bound = ingressAskBound
	case edgeTrustVerb(op):
		bound = edgeTrustCallBound
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	r, err := socketDrainCall(newDrainClient(path))(ctx, op, txn, peers)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}

// drainCallChildArgs is the child's argument list after the command: the
// transaction is "-" for status, ingress and the trust ops; withdraw and move add
// --peers= when root was given a list.
func drainCallChildArgs(op, txn string, peers []string) []string {
	if drainCallTxnless(op) {
		txn = "-"
	}
	if peers != nil && (op == "withdraw" || op == "move") {
		return []string{op, txn, drainPeersArg(peers)}
	}
	return []string{op, txn}
}

// parseDrainCall reads the child's answer: exactly one JSON object, at
// most drainCallMax bytes, of the known shape.
func parseDrainCall(b []byte) (drainCallResult, error) {
	var r drainCallResult
	if len(b) > drainCallMax {
		return r, errors.New("the drain call's answer is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.V != 1 {
		return drainCallResult{}, errors.New("the drain call answered nothing usable")
	}
	if _, err := dec.Token(); err != io.EOF {
		return drainCallResult{}, errors.New("the drain call answered nothing usable")
	}
	return r, nil
}

// cappedBuffer keeps at most max bytes and counts the rest as overflow, so
// a child that writes too much is read as too large, never buffered.
type cappedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		c.overflow = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// ingressAskBound bounds one ask for the ingress drain, by the drain unit
// and by the verbs' child: the agent answers within its own 150 s
// (ingressCallBound), and the unit's TimeoutStopSec=170 outlasts this.
var ingressAskBound = ingressCallBound + 5*time.Second

// ingressDrainEntry is __ingress-drain's body (the drain unit's ExecStop,
// spec §5.2, run as the agent's user; dispatched beside __drain-call): ask
// the agent at path for the ingress drain and print ingressCallLines, the
// report or one line saying why there is none. It has no failure: the stop it runs in goes on whatever happens here,
// and the entry exits 0. Root never dials the socket, so as root it asks
// nothing.
func ingressDrainEntry(args []string, euid int, path string, out io.Writer) {
	switch {
	case len(args) != 0:
		fmt.Fprintln(out, "ingress drain: takes no arguments; nothing asked")
		return
	case euid == 0:
		fmt.Fprintln(out, "ingress drain: runs as the agent's user, not as root; nothing asked")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ingressAskBound)
	defer cancel()
	r, err := socketDrainCall(newDrainClient(path))(ctx, "ingress", "", nil)
	if err != nil {
		r = drainCallResult{Error: err.Error()}
	}
	for _, l := range ingressCallLines(r) {
		fmt.Fprintln(out, l)
	}
}

// ingressCallLines is one ask's answer for the journal (spec §4.2 step 4):
// with a report, a summary line and then the whole report (target states
// over time, step times, counts, close error) as one compact JSON line,
// which the dev witness (§10) reads after the agent has stopped; without
// one, a single line saying why.
func ingressCallLines(r drainCallResult) []string {
	lines := []string{ingressCallLine(r)}
	if r.Ingress != nil {
		b, err := json.Marshal(r.Ingress)
		if err != nil {
			b = []byte(fmt.Sprintf("%q", "unprintable: "+err.Error()))
		}
		lines = append(lines, "ingress drain report: "+string(b))
	}
	return lines
}

// ingressCallLine is one ask's answer as one line: the report's result,
// verdict and reasons, or why there is no report.
func ingressCallLine(r drainCallResult) string {
	switch {
	case r.Ingress != nil:
		return ingressReportLine(r.Ingress)
	case r.AgentDown:
		return "ingress drain: the agent's drain socket is not answering; nothing to drain"
	case r.NoRoute:
		return "ingress drain: the agent has no ingress drain (an older release); nothing to drain"
	case r.Error != "":
		return "ingress drain: no report: " + oneLine(r.Error)
	}
	return "ingress drain: no report: the agent answered nothing"
}

// ingressReportLine is a report as one line: result and its reason, then
// the verdict and its reasons.
func ingressReportLine(rep *ingressReport) string {
	var b strings.Builder
	b.WriteString("ingress drain: result " + oneLine(rep.Result))
	if rep.Reason != "" {
		b.WriteString(" (" + oneLine(rep.Reason) + ")")
	}
	if rep.Verdict != "" {
		b.WriteString(", verdict " + oneLine(rep.Verdict))
	}
	if len(rep.Reasons) > 0 {
		b.WriteString(": " + oneLine(strings.Join(rep.Reasons, "; ")))
	}
	return b.String()
}

// oneLine keeps an answer's text on the one line it is printed on.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
