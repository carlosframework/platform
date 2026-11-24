//go:build !unix

package main

import "net"

// openFleetSocket: the fleet socket is a Linux box's; elsewhere the
// console serves TCP only.
func openFleetSocket(dir, socket string, logf func(string, ...any)) net.Listener { return nil }
