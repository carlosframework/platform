//go:build !(linux || darwin)

package main

// groupSupported: carlos system group refuses every verb here (spec §4).
const groupSupported = false

func groupStdinIsTerminal() bool { return false }
