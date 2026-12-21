package main

import (
	"os"
	"os/exec"
)

// tlsGodebugFixtureKex starts a child process with a TLS key exchange
// setting in its environment, written as a Go string literal.
func tlsGodebugFixtureKex(name string) *exec.Cmd {
	cmd := exec.Command(name)
	cmd.Env = append(os.Environ(), "GODEBUG=tlskex=pq")
	return cmd
}
