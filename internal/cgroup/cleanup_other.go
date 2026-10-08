//go:build !linux

package cgroup

import "context"

type Cleanup struct{}

func (m *Manager) OpenCleanup(string) (*Cleanup, error) {
	if m == nil || m.root == "" {
		return nil, ErrNoDelegation
	}
	return nil, ErrStrictUnsupported
}

func (m *Manager) OpenCleanupChild(string, string) (*Cleanup, error) {
	if m == nil || m.root == "" {
		return nil, ErrNoDelegation
	}
	return nil, ErrStrictUnsupported
}

func (*Cleanup) Populated() (bool, error)           { return false, ErrStrictUnsupported }
func (*Cleanup) Members() ([]int, error)            { return nil, ErrStrictUnsupported }
func (*Cleanup) KillAndEmpty(context.Context) error { return ErrStrictUnsupported }
func (*Cleanup) Close() error                       { return ErrStrictUnsupported }
