package host

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/status"
)

type execSandboxStatusReader func(context.Context) (execsandbox.State, error)

var armedExecSandboxStatus atomic.Pointer[execSandboxStatusReader]

func armExecSandboxStatus(read execSandboxStatusReader) {
	armedExecSandboxStatus.Store(&read)
}

// execSandboxStatusReport asks the existing root client for its latest report.
// Without a reported configuration, a transport failure or an older root is
// unknown. A reported refusal keeps its pin and blocked reason.
func execSandboxStatusReport() *status.ExecSandbox {
	read := armedExecSandboxStatus.Load()
	if read == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), instancectl.DeadlineReady)
	defer cancel()
	state, err := (*read)(ctx)
	var stale *instancectl.StaleBuildError
	if state.Configured == "" || errors.As(err, &stale) {
		return nil
	}
	report := &status.ExecSandbox{Configured: string(state.Configured), Effective: string(state.Effective), Ready: state.Ready, Blocked: state.Blocked}
	if state.RunscVersion != "" || state.RunscSHA256 != "" {
		report.Runsc = &status.RunscStatus{Version: state.RunscVersion, SHA256: state.RunscSHA256}
	}
	return report
}
