//go:build unix

package host

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/carlosframework/platform/internal/registry"
)

const registryChildCommand = "__registry-child"

func openRegistryChild(path string, uid, gid int) (*registry.Registry, error) {
	if uid <= 0 || gid < 0 {
		return nil, errors.New("registry: invalid service credentials")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(executable, registryChildCommand, path, strconv.Itoa(uid), strconv.Itoa(gid))
	return startRegistryChild(cmd, path, uid, gid)
}

func startRegistryChild(cmd *exec.Cmd, path string, uid, gid int) (*registry.Registry, error) {
	if uid <= 0 || gid < 0 {
		return nil, errors.New("registry: invalid service credentials")
	}
	cmd.Env = []string{}
	if value, ok := os.LookupEnv("CARLOS_HOST_CLAIM"); ok {
		cmd.Env = append(cmd.Env, "CARLOS_HOST_CLAIM="+value)
	}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}}
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	return registry.OpenRemote(path, input, output, cmd.Wait)
}

// RunRegistryChild is the private re-exec entry point, before CLI dispatch.
func RunRegistryChild(args []string) error {
	if len(args) != 3 {
		return errors.New("registry: invalid child arguments")
	}
	uid, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(args[2])
	if err != nil {
		return err
	}
	groups, err := os.Getgroups()
	if err != nil {
		return err
	}
	if uid <= 0 || os.Getuid() != uid || os.Geteuid() != uid || os.Getgid() != gid || os.Getegid() != gid || len(groups) != 0 {
		return fmt.Errorf("registry: child credentials were not dropped")
	}
	return registry.ServeRemote(args[0], os.Stdin, os.Stdout)
}
