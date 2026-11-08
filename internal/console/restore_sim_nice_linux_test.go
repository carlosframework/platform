package console

import "syscall"

// niceValue is this process's nice value. Linux's getpriority answers
// 20 minus the nice value (1 to 40), never negative, so it is turned back.
func niceValue() (int, error) {
	raw, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err != nil {
		return 0, err
	}
	return 20 - raw, nil
}
