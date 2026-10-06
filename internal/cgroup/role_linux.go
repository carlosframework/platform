//go:build linux

package cgroup

import (
	"errors"
	"os"
	"os/exec"

	"github.com/carlosframework/platform/internal/controlname"
	"golang.org/x/sys/unix"
)

type ContainmentIdentity struct{ Device, Inode uint64 }

func (p *Prepared) Identity() (ContainmentIdentity, error) {
	if p == nil || p.strictPreparedState == nil {
		return ContainmentIdentity{}, ErrStrictState
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.identityOK(); err != nil {
		return ContainmentIdentity{}, err
	}
	return ContainmentIdentity{Device: p.identity.device, Inode: p.identity.inode}, nil
}

// PrepareRoleChild pins a newly empty role group below the host parent. It
// never reuses the parent's populated group and inherits its aggregate limits.
func (p *Prepared) PrepareRoleChild(role string) (out *Prepared, err error) {
	if p == nil || p.strictPreparedState == nil || !controlname.ValidLabel(role) {
		return nil, ErrStrictRefused
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.parent != nil || p.empty || p.draining.Load() {
		return nil, ErrStrictState
	}
	if err = p.identityOK(); err != nil {
		return nil, err
	}
	name := "role-" + role
	if err = unix.Mkdirat(int(p.dir.Fd()), name, 0755); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, ErrStrictRefused
	}
	child := &Prepared{strictPreparedState: &strictPreparedState{parent: p, host: p.host, limits: map[string]*os.File{}, expected: map[string]string{}, entryName: name, start: func(cmd *exec.Cmd) error { return cmd.Start() }}}
	defer func() {
		if err != nil {
			child.closeFiles()
		}
	}()
	fd, e := unix.FcntlInt(p.dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if e != nil {
		return nil, ErrStrictUnsupported
	}
	child.entryParent = os.NewFile(uintptr(fd), name+"-parent")
	child.dir, e = strictOpen(p.dir, name, unix.O_RDONLY|unix.O_DIRECTORY)
	if e != nil {
		return nil, ErrStrictRefused
	}
	child.identity, e = strictID(child.dir)
	if e != nil {
		return nil, ErrStrictRefused
	}
	strictReservations.Lock()
	if strictReservations.held[child.identity] {
		strictReservations.Unlock()
		return nil, ErrStrictState
	}
	strictReservations.held[child.identity] = true
	strictReservations.Unlock()
	defer func() {
		if err != nil {
			strictReservations.Lock()
			delete(strictReservations.held, child.identity)
			strictReservations.Unlock()
		}
	}()
	child.events, e = strictOpen(child.dir, "cgroup.events", unix.O_RDONLY)
	if e != nil {
		return nil, ErrStrictUnsupported
	}
	child.kill, e = strictOpen(child.dir, "cgroup.kill", unix.O_WRONLY)
	if e != nil {
		return nil, ErrStrictUnsupported
	}
	if populated, e := strictPopulation(child.events); e != nil || populated {
		return nil, ErrStrictRefused
	}
	return child, nil
}
