//go:build !linux

package hairpin

import (
	"context"
	"net"
)

func Load() (*Config, error) {
	if !GroupPresent() {
		return nil, nil
	}
	return nil, ErrUnsupported
}

func Identity(int) (Process, error)                         { return Process{}, ErrUnsupported }
func Authenticate(context.Context, net.Conn, Process) error { return ErrUnsupported }
func Current(context.Context, Process) error                { return ErrUnsupported }
func Acquire(context.Context) (*Lease, error) {
	c, err := Load()
	if err != nil || c == nil {
		return nil, err
	}
	return nil, ErrUnsupported
}
func (l *Lease) Close()                                {}
func (l *Lease) Save(State) error                      { return ErrUnsupported }
func (l *Lease) Verify(context.Context) error          { return ErrUnsupported }
func (l *Lease) Install(context.Context) error         { return ErrUnsupported }
func (l *Lease) Addresses(context.Context, bool) error { return ErrUnsupported }
func WatchExit(Process, func()) (func(), error)        { return nil, ErrUnsupported }

func (l *Lease) Prepare(context.Context) error { return ErrUnsupported }

func (l *Lease) CheckAddresses(context.Context, bool) error { return ErrUnsupported }

func MainProcess(context.Context) (Process, error) { return Process{}, ErrUnsupported }
