//go:build !unix

package edge

// openStaticCache holds no lock and sweeps nothing here: it needs flock to
// know no other edge serves the cache (static_sweep_unix.go). The startup
// sweep still measures the trees for the disk alert.
func openStaticCache(cacheDir string) *staticTrees { return newStaticTrees(cacheDir) }

// sweepStaticCache is openStaticCache with the measure on a goroutine whose
// end closes the returned channel.
func sweepStaticCache(cacheDir string) (*staticTrees, <-chan struct{}) {
	t := openStaticCache(cacheDir)
	done := make(chan struct{})
	go func() { defer close(done); t.measure() }()
	return t, done
}

func (t *staticTrees) setAsideAtStart() []string { return nil }

func (t *staticTrees) sweepCache() int { return 0 }
