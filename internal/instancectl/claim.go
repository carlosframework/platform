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
func RunWithClaim(args []string, handler http.Handler, hostApp func(string) (string, string, error)) {
	runWithClaim(args, handler, hostApp)
}
