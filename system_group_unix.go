//go:build linux || darwin

package main

// groupSupported: the session transport needs a pseudo-terminal (spec
// §4, §5.3), which these systems have.
const groupSupported = true

// groupStdinIsTerminal is the script's sys.stdin.isatty().
func groupStdinIsTerminal() bool { return isTTY(0) }
