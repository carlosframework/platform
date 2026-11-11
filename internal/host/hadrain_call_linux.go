//go:build linux

package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

// execDrainCall is the production drainCaller: one child, run as the
// agent's user, per call (hadrain_call.go).
func execDrainCall(ctx context.Context, op, txn string, peers []string) (drainCallResult, error) {
	if !drainCallOp(op) || (peers != nil && (!validDrainPeers(peers) || (op != "withdraw" && op != "move"))) {
		return drainCallResult{}, errGroupMaintenance
	}
	cmd, err := drainCallExec(op, txn, peers)
	if err != nil {
		return drainCallResult{}, err
	}
	return runDrainCallChild(ctx, cmd)
}

// drainCallExec is the child's command: the pinned executable (fd 3, as
// the registry child), the private command, op and transaction, an empty
// environment, "/" as its directory, and no stdin.
func drainCallExec(op, txn string, peers []string) (*exec.Cmd, error) {
	if registryExecutableError != nil {
		return nil, registryExecutableError
	}
	cmd := exec.Command("/proc/self/fd/3", append([]string{drainCallCommand}, drainCallChildArgs(op, txn, peers)...)...)
	cmd.ExtraFiles = []*os.File{registryExecutable}
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.Stdin = nil
	return cmd, nil
}

// runDrainCallChild starts cmd with no new privileges, reads its answer
// (bounded) and waits for it. ctx's end kills the child.
func runDrainCallChild(ctx context.Context, cmd *exec.Cmd) (drainCallResult, error) {
	if err := registryChildCloseExec(); err != nil {
		return drainCallResult{}, err
	}
	out := &cappedBuffer{max: drainCallMax}
	errOut := &cappedBuffer{max: 4096}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = 5 * time.Second
	if err := registryChildStart(cmd); err != nil {
		return drainCallResult{}, err
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var err error
	select {
	case err = <-waited:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-waited
		return drainCallResult{}, ctx.Err()
	}
	if out.overflow {
		return drainCallResult{}, errors.New("the drain call's answer is too large")
	}
	if err != nil {
		return drainCallResult{}, fmt.Errorf("the drain call failed: %v: %s", err, bytesTrim(errOut.buf.Bytes()))
	}
	return parseDrainCall(out.buf.Bytes())
}

func bytesTrim(b []byte) string {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return string(b)
}

// RunDrainCall is the child's private entry point, before CLI dispatch:
// it drops to the agent's user first (registryChildHarden), then makes
// one call over the agent's drain socket and prints the answer. It
// refuses to run as root.
func RunDrainCall(args []string, out io.Writer) int {
	if err := registryChildHarden(); err != nil {
		fmt.Fprintf(os.Stderr, "drain call: %v\n", err)
		return 1
	}
	closeRegistryExecutable()
	if os.Geteuid() == 0 {
		fmt.Fprintln(os.Stderr, "drain call: still root")
		return 1
	}
	if err := runDrainCallBody(context.Background(), args, haDrainSocketPath, out); err != nil {
		fmt.Fprintf(os.Stderr, "drain call: %v\n", err)
		return 1
	}
	return 0
}

// execIngressDrain is the verbs' ask for the ingress drain (spec §5.3):
// the drain-call child's ingress op, as the agent's user.
func execIngressDrain(ctx context.Context) (drainCallResult, error) {
	return execDrainCall(ctx, "ingress", "", nil)
}

// RunIngressDrain is __ingress-drain, the drain unit's ExecStop (spec
// §5.2), before CLI dispatch. systemd runs it as the agent's user already,
// so unlike RunDrainCall it drops nothing. It prints one line and exits 0
// in every case.
func RunIngressDrain(args []string, out io.Writer) int {
	ingressDrainEntry(args, os.Geteuid(), haDrainSocketPath, out)
	return 0
}
