// Package swapflag is the box flag that arms overlap swaps (zero-downtime
// deploys spec §15): its name, the one value that arms it, and the reading
// of it. Package rollout re-exports the name and the reading. It is a leaf, so a package the
// scheduler itself depends on can name the flag without an import cycle:
// managedboot writes it into every managed box's host.env (#1761).
package swapflag

import "strings"

// Env is the box flag's host.env name.
const Env = "CARLOS_SWAP"

// Overlap is the one value that arms the scheduler.
const Overlap = "overlap"

// Enabled reports whether the box flag arms the scheduler. Only the exact
// word Overlap does: a typo must leave the box on today's paths, not on a
// half-understood new one.
func Enabled(getenv func(string) string) bool {
	return strings.TrimSpace(getenv(Env)) == Overlap
}
