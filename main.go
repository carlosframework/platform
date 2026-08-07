// carlos is the CARLOS platform binary: edge, host agent, and operator CLI
// in one artifact, selected by subcommand. The subcommands themselves live
// in commands.go, which is both the dispatch table and the help text.
package main

import (
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	c := lookup(cmd)
	if c == nil {
		usage(os.Stderr)
		os.Exit(2)
	}
	c.run(args)
}
