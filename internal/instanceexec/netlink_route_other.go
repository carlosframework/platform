//go:build !linux

package instanceexec

import "errors"

// ScopeNetlinkRoute is linux-only (netlink_route_linux.go): off Linux it
// refuses, so a rootfs start fails closed.
func ScopeNetlinkRoute() error { return errors.New("netlink scope: linux only") }
