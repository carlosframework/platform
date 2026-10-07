//go:build !linux

package hostexec

import "time"

type SystemClock struct{}

func (SystemClock) Now() (time.Time, int64, error)         { return time.Time{}, 0, ErrUnsupported }
func (SystemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func BootID() (string, error)                              { return "", ErrUnsupported }
