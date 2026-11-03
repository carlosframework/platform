//go:build linux

package devbox

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Tests can substitute ownership without chown or a second Unix account.
var (
	socketFstat   = unix.Fstat
	socketPeerUID = PeerUID
)

func checkSocket(ctx context.Context, dir, path string, uid uint32) (string, *refusal) {
	path = filepath.Clean(path)
	base := filepath.Base(path)
	if dir == "" || !filepath.IsAbs(path) || filepath.Dir(path) != filepath.Clean(dir) || base == "." || base == ".." {
		return "", refuse(http.StatusBadRequest, CodeSocketPath)
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return "", refuse(http.StatusBadRequest, CodeNotASocket)
		}
		return "", refuse(http.StatusBadRequest, CodeSocketPath)
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if err := socketFstat(fd, &stat); err != nil {
		return "", refuse(http.StatusBadRequest, CodeSocketPath)
	}
	// O_PATH with O_NOFOLLOW can open the symlink itself; fstat refuses it.
	if stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return "", refuse(http.StatusBadRequest, CodeNotASocket)
	}
	if stat.Uid != uid {
		return "", refuse(http.StatusForbidden, CodeSocketNotYours)
	}
	c, err := connectSocket(ctx, path)
	if err != nil {
		return "", refuse(http.StatusBadRequest, CodeSocketUnreachable)
	}
	defer c.Close()
	peer, err := socketPeerUID(c)
	if err != nil || peer != uid {
		return "", refuse(http.StatusForbidden, CodeSocketNotYours)
	}
	return path, nil
}
