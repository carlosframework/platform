package activator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

type producerContainment struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	closed int
}

func (c *producerContainment) KillAndEmpty(context.Context) error {
	err := c.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
func (c *producerContainment) Close() error { c.mu.Lock(); defer c.mu.Unlock(); c.closed++; return nil }
func TestClaimProducerCancellationStopsAndJoinsProcess(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := newClaimProcess(cmd, nil)
	containment := &producerContainment{cmd: cmd}
	p.prepared = containment
	settled := false
	p.settle = func(context.Context) error { settled = true; return nil }
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	p.bindProducer(RoleProducer{Context: ctx, Finish: func(err error) { finished <- err }})
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("producer drain did not join")
	}
	if !p.Exited() || cmd.ProcessState == nil || !settled {
		t.Fatal("ack preceded Wait or settlement")
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	containment.mu.Lock()
	defer containment.mu.Unlock()
	if containment.closed != 1 {
		t.Fatalf("containment closed %d times", containment.closed)
	}
}
