//go:build linux

package cgroup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"golang.org/x/sys/unix"
)

type Cleanup struct{ state *cleanupState }
type cleanupState struct {
	pin   *Prepared
	procs *os.File
}

func cleanupFilesystem(root *os.File) error {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(root.Fd()), &st); err != nil {
		return err
	}
	if uint64(st.Type) != uint64(unix.CGROUP2_SUPER_MAGIC) {
		return ErrStrictUnsupported
	}
	return nil
}

func (m *Manager) OpenCleanup(host string) (*Cleanup, error) {
	return m.openCleanup(host, cleanupFilesystem)
}

func (m *Manager) openCleanup(host string, checkFS func(*os.File) error) (out *Cleanup, err error) {
	if m == nil || m.root == "" {
		return nil, ErrNoDelegation
	}
	if !controlname.ValidHostShape(host) {
		return nil, ErrStrictRefused
	}
	root, err := os.OpenFile(m.root, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	p := &Prepared{strictPreparedState: &strictPreparedState{root: root, host: host}}
	c := &Cleanup{state: &cleanupState{pin: p}}
	defer func() {
		if err != nil {
			if c.state.procs != nil {
				c.state.procs.Close()
			}
			p.closeFiles()
		}
	}()
	if err = checkFS(root); err != nil {
		return nil, err
	}
	p.dir, err = strictOpen(root, ExecName(host), unix.O_RDONLY|unix.O_DIRECTORY)
	if errors.Is(err, unix.ENOENT) {
		return nil, ErrNoCgroup
	}
	if err != nil {
		return nil, err
	}
	p.identity, err = strictID(p.dir)
	if err != nil {
		return nil, err
	}
	p.events, err = strictOpen(p.dir, "cgroup.events", unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	p.kill, err = strictOpen(p.dir, "cgroup.kill", unix.O_WRONLY)
	if err != nil {
		return nil, err
	}
	c.state.procs, err = strictOpen(p.dir, "cgroup.procs", unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	if err = p.identityOK(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Cleanup) Populated() (bool, error) {
	if c == nil || c.state == nil {
		return false, ErrStrictState
	}
	p := c.state.pin
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.populationLocked()
}

func (c *Cleanup) populationLocked() (bool, error) {
	p := c.state.pin
	if err := p.identityOK(); err != nil {
		return false, err
	}
	v, err := strictPopulation(p.events)
	if err != nil {
		return false, err
	}
	if err := p.identityOK(); err != nil {
		return false, err
	}
	return v, nil
}

func (c *Cleanup) Members() ([]int, error) {
	if c == nil || c.state == nil {
		return nil, ErrStrictState
	}
	p := c.state.pin
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.membersLocked()
}

func (c *Cleanup) membersLocked() ([]int, error) {
	p := c.state.pin
	if err := p.identityOK(); err != nil {
		return nil, err
	}
	if _, err := c.state.procs.Seek(0, 0); err != nil {
		return nil, err
	}
	// cgroup.procs may exceed strictRead's 4096-byte bound. Scan every line.
	scan := bufio.NewScanner(c.state.procs)
	var members []int
	for scan.Scan() {
		raw := strings.TrimSpace(scan.Text())
		pid, err := strconv.Atoi(raw)
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("%w: invalid cgroup member", ErrStrictRefused)
		}
		members = append(members, pid)
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if err := p.identityOK(); err != nil {
		return nil, err
	}
	return members, nil
}

func (c *Cleanup) KillAndEmpty(ctx context.Context) error {
	if c == nil || c.state == nil {
		return ErrStrictState
	}
	if ctx == nil {
		return ErrStrictDeadline
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return ErrStrictDeadline
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	p := c.state.pin
	lockTick := time.NewTicker(time.Millisecond)
	defer lockTick.Stop()
	for !p.mu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-lockTick.C:
		}
	}
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.identityOK(); err != nil {
		return err
	}
	if err := strictWrite(p.kill, "1"); err != nil {
		return err
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		populated, err := c.populationLocked()
		if err != nil {
			return err
		}
		members, err := c.membersLocked()
		if err != nil {
			return err
		}
		if !populated && len(members) == 0 {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (c *Cleanup) Close() error {
	if c == nil || c.state == nil {
		return ErrStrictState
	}
	p := c.state.pin
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var errs []error
	for _, f := range []*os.File{c.state.procs, p.events, p.kill, p.dir, p.root} {
		if f != nil {
			errs = append(errs, f.Close())
		}
	}
	return errors.Join(errs...)
}
