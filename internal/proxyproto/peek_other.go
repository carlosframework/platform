//go:build !unix

package proxyproto

import "net"

// queuedBytes cannot tell on this system; callers treat that as bytes
// present, so nothing is counted idle.
func queuedBytes(net.Conn) (queued, known bool) { return false, false }
