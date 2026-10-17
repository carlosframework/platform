//go:build linux && rootrunner

package safefile

import (
	"io"
	"os"
)

func WriteAtFault(dir int, name string, body []byte, mode os.FileMode, step func(string, func() error) error) error {
	return writeAtSteps(dir, name, mode, func(w io.Writer) error { _, err := w.Write(body); return err }, step)
}
