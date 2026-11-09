//go:build !linux

package instanceexec

import (
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func gvisorInit(string, []string, []string) error { return execsandbox.ErrUnsupported }

func writeExitRecordOwned(string, instancectl.Role, string, func(string) string, time.Time, int, int) error {
	return execsandbox.ErrUnsupported
}

func writeGVisorExitRecord(exitCommand, func(string) string, time.Time) error {
	return execsandbox.ErrUnsupported
}
