//go:build !linux

package host

import "os"
import "github.com/carlosframework/platform/internal/execsandbox"

func replaceRunscSet(string, string) error { return execsandbox.ErrUnsupported }

func openRunscLock(string) (*os.File, error) { return nil, execsandbox.ErrUnsupported }
