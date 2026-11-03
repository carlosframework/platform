//go:build !linux

package edge

import "net"

func devboxPeerUID(net.Conn) (uint32, error) {
	return 0, errDevboxSocketOwner
}
