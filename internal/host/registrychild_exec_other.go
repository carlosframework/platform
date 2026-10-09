//go:build unix && !linux

package host

import (
	"errors"
	"os/exec"
)

func registryChildExec(path string, uid, gid int) (*exec.Cmd, error) {
	return nil, errors.New("registry: privileged child requires Linux")
}

func registryChildCloseExec() error {
	return errors.New("registry: privileged child requires Linux")
}

func closeRegistryExecutable() {}
