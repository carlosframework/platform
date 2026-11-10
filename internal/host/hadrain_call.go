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

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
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
	// Error is the call's failure, agent text included.
	Error  string       `json:"error,omitempty"`
	Report *drainReport `json:"report,omitempty"`
	Status *drainStatus `json:"status,omitempty"`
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
// move, cancel or status. peers is withdraw's and move's acknowledgement
// population as the verb passed it, nil when it passed none (the agent
// then refuses the step). A transport failure of the caller itself (the
// child did not run or answered nothing usable) is the error; the agent's
// answer, a refusal included, is the result.
type drainCaller func(ctx context.Context, op, txn string, peers []string) (drainCallResult, error)

// drainCallOp is whether op is a call the child makes.
func drainCallOp(op string) bool {
	return op == "withdraw" || op == "move" || op == "cancel" || op == "status"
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
		default:
			return r, errGroupMaintenance
		}
		if err != nil {
			r.AgentDown = errors.Is(err, errDrainAgentDown)
			r.Error = err.Error()
		}
		return r, nil
	}
}

// drainCallArgs reads the child's arguments: an op and a transaction ("-"
// for status), then for withdraw and move a --peers= list when root was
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
	if op == "status" {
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
	ctx, cancel := context.WithTimeout(ctx, haDrainCallBound)
	defer cancel()
	r, err := socketDrainCall(newDrainClient(path))(ctx, op, txn, peers)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}

// drainCallChildArgs is the child's argument list after the command: the
// transaction is "-" for status; withdraw and move add --peers= when root
// was given a list.
func drainCallChildArgs(op, txn string, peers []string) []string {
	if op == "status" {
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
