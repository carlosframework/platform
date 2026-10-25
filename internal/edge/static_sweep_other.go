//go:build !unix

package edge

import "os"

// sweepStaticCache needs flock to know no other edge serves the cache; with
// none here, nothing is swept (static_sweep_unix.go).
func sweepStaticCache(string) (*os.File, <-chan struct{}) {
	done := make(chan struct{})
	close(done)
	return nil, done
}
