//go:build !unix

package edge

// sweepStaticCache holds no lock and sweeps nothing here: it needs flock to
// know no other edge serves the cache (static_sweep_unix.go); it still measures
// the trees for the disk alert.
func sweepStaticCache(cacheDir string) (*staticTrees, <-chan struct{}) {
	t := newStaticTrees(cacheDir)
	done := make(chan struct{})
	go func() { defer close(done); t.measure() }()
	return t, done
}

func (t *staticTrees) sweepCache() int { return 0 }
