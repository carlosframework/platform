package instancectl

import (
	"context"
	"net"
	"net/http"
)

type requestConnKey struct{}

func RequestConn(ctx context.Context) net.Conn {
	c, _ := ctx.Value(requestConnKey{}).(net.Conn)
	return c
}
func requestConnContext(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, requestConnKey{}, c)
}

// RunWithClaim serves the claim verbs through handler and, when
// heldRelease is not nil, the moves held-release route through it (the
// host passes it only with both flags on; nil leaves the route absent).
// egress is as for RunWithRegistry; under claims its source writes no
// allow (ruling 9). managedRequired is the hold's required unit set
// (RegistryView.ManagedRequired).
func RunWithClaim(args []string, handler, heldRelease http.Handler, hostApp func(string) (string, string, error), managedRequired func() ([]string, error), egress *EgressAsserter, sandbox SandboxSettings) {
	// The claim root reads account and app only: under claim control no
	// rootfs unit starts (RFS-2-C06), so the service needs no runtime view.
	runWithClaim(args, handler, heldRelease, RegistryView{HostApp: hostApp, ManagedRequired: managedRequired}, egress, sandbox)
}
