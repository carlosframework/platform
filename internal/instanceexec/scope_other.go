//go:build !linux

package instanceexec

import "errors"

func ScopeAbstractUnix() error                    { return errors.ErrUnsupported }
func scopedExec(string, []string, []string) error { return errors.ErrUnsupported }
func realAbstractCheck() error                    { return errors.ErrUnsupported }
func ipcNamespaceInode() (uint64, error)          { return 0, errors.ErrUnsupported }
func ioWeightEnforced(string) bool                { return false }

const initIPCInode = 0xEFFFFFFF
