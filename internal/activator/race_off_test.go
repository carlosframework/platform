//go:build !race

package activator

// raceBuild reports whether the race detector is compiled in. It makes code
// many times slower, so a bound on elapsed time proves nothing under it.
const raceBuild = false
