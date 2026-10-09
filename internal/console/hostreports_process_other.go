//go:build !linux

package console

import (
	"fmt"
	"os"
)

func hostReportProcessID(boot string) string           { return fmt.Sprintf("%s:%d", boot, os.Getpid()) }
func hostReportProcessGone(previous, next string) bool { return false }
