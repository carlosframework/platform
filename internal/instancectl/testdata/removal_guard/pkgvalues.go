package instancectl

import "os"

// Package-level values that reach a removal: a raw removal as a value, a
// method expression, a map of literals.
var del = os.RemoveAll

var take = (*Server).removeWorkerFiles

var sweeps = map[string]func(*Server, string){
	"a": func(s *Server, unit string) { s.removeRootfsFiles(unit) },
}
