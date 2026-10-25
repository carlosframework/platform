package instancectl

import . "os"

func (s *Server) tidy(p string) {
	_ = Remove(p)
}
