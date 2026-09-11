//go:build !linux

package instanceexec

import (
	"errors"
	"time"
)

func accessWritable(string) error                    { return errors.ErrUnsupported }
func sendOneDatagram(string, string) error           { return errors.ErrUnsupported }
func connectWithTimeout(string, time.Duration) error { return errors.ErrUnsupported }
