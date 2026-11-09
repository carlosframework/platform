//go:build !linux

package host

import "context"

// The drain socket is Linux-only, as group members are.
func serveHADrainSocket(context.Context, string, *drainDriver) {}
