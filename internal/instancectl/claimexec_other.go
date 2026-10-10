//go:build !linux

package instancectl

import "net"

func claimExecPeer(net.Conn, int) error { return ErrClaimUnit }
