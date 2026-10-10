//go:build linux

package instancectl

import "net"

func claimExecPeer(c net.Conn, pid int) error {
	cred, err := peerCred(c)
	if err != nil {
		return err
	}
	if int(cred.Pid) != pid {
		return ErrClaimUnit
	}
	return nil
}
