//go:build !unix

package hostexec

import "context"

type localDir struct{}

func openLocal(string) (*localDir, error)                     { return nil, ErrUnsupported }
func (*localDir) close()                                      {}
func (*localDir) read(string) (State, error)                  { return State{}, ErrUnsupported }
func (*localDir) write(State) error                           { return ErrUnsupported }
func (*localDir) remove(string) error                         { return ErrUnsupported }
func acquire(context.Context, string, string) (func(), error) { return nil, ErrUnsupported }

func tryAcquire(string, string) (func(), error)     { return nil, ErrUnsupported }
func tryAcquireLive(string, string) (func(), error) { return nil, ErrUnsupported }
