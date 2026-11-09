//go:build !linux

package instanceexec

import (
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func gvisorProbeChecks() instancectl.ProbeReport {
	return instancectl.ProbeReport{Lines: []instancectl.VerdictLine{{Check: "sandbox", Verdict: "fail", Detail: execsandbox.ErrUnsupported.Error()}}}
}
