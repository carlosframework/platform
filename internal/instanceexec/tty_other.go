//go:build !linux

package instanceexec

import "errors"

// ttyLaunch: the tty role takes its terminal over a unix socket with
// SCM_RIGHTS and starts the tenant under the linux init.
func ttyLaunch(string, []string, []string) error {
	return errors.New("instance-exec: tty sessions need linux")
}
