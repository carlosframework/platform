//go:build !linux

package host

import (
	"github.com/carlosframework/platform/internal/execsandbox"
	"os"
)

func openSandboxHostEnvironment(string) (*os.File, error) { return nil, execsandbox.ErrUnsupported }
