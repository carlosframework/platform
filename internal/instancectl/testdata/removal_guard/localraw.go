package instancectl

func (s *Server) tidy(p string) {
	_, _ = removeTree(p)
}
