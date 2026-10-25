package instancectl

import "github.com/carlosframework/platform/internal/safefile"

func (s *Server) tidy(p string) {
	_ = safefile.Remove(p)
}
