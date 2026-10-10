//go:build !linux

package instancectl

import "net"

func claimListenExecSocket(string) (*net.UnixListener, error) { return nil, ErrClaimUnit }
