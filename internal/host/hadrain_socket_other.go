//go:build !linux

package host

import "context"

// The drain socket is Linux-only, as group members and the boxes the
// ingress drain unit runs on are.
func serveHADrainSocket(context.Context, string, drainSocketServer) {}
