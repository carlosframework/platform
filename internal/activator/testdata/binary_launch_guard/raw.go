// The raw process starts.
package activator

import (
	"os"
	"syscall"
)

func zzRaw(exe string) error {
	if _, err := os.StartProcess(exe, nil, &os.ProcAttr{}); err != nil {
		return err
	}
	_, err := syscall.ForkExec(exe, nil, nil)
	return err
}
