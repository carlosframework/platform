// A row's executable started directly on an exec.Cmd.
package activator

import "os/exec"

func zzCmdStart(exe string) error {
	return exec.Command(exe).Start()
}
