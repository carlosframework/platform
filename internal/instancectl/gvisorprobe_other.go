//go:build !linux

package instancectl

import (
	"context"
	"github.com/carlosframework/platform/internal/execsandbox"
)

func (s *Server) assertGVisorProbeProcesses(context.Context) error { return execsandbox.ErrUnsupported }
