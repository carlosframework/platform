//go:build !linux

package mediahandler

import "github.com/carlosframework/platform/internal/media"

// collect needs Linux (O_NONBLOCK opens, Stat_t's links, device and
// inode, as collect_linux.go checks them): the handler runs only in the
// engine's Linux image. Elsewhere it opens nothing and refuses.
func collect(string, []string, map[string]int64) ([]collected, error) {
	return nil, outputRefused{"the output directory", "collecting outputs needs Linux", media.CodeEngineFailed}
}

// scratchFull is never true off Linux, where nothing is converted.
func scratchFull(string) bool { return false }
