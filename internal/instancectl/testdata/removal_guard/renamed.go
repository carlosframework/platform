package instancectl

import (
	sys "syscall"

	u "golang.org/x/sys/unix"
)

func (s *Server) tidy(fd int, p string) {
	_ = u.Unlinkat(fd, p, 0)
	_ = sys.Rmdir(p)
}
