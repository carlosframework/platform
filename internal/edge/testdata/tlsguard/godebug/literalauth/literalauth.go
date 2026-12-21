package main

import (
	"os"
	"os/exec"
)

// tlsGodebugFixtureAuth starts a child process with a TLS certificate auth
// setting in its environment, written as a Go string literal.
func tlsGodebugFixtureAuth(name string) *exec.Cmd {
	cmd := exec.Command(name)
	cmd.Env = append(os.Environ(), "GODEBUG=tlsauth=no256ecc")
	return cmd
}
