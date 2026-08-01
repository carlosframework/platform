// carlos is the CARLOS platform binary: edge, host agent, and operator CLI
// in one artifact, selected by subcommand.
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "version":
		fmt.Printf("carlos %s\n", version.Build)
	case "edge":
		edge.Run(args)
	case "agent", "add", "remove", "instances",
		"ship", "promote", "channels", "canary",
		"bootstrap", "ops", "vet":
		log.Fatalf("not implemented: %s", cmd)
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: carlos <command>

commands:
  version                    print the build id
  edge                       run the mesh front door (router)
  agent                      run edge + activator + release adoption on this host
  add | remove | instances   manage routes
  ship | promote | channels  publish and promote releases
  canary                     ship this worktree to an ephemeral canary channel
  bootstrap                  prepare a host (units, dirs, user)
  ops                        litestream | restore-verify
  vet                        check an app release against the platform contract`)
}
