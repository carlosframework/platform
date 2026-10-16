//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/activator"
	"io"
)

type filesSeedServer struct{}

func (*filesSeedServer) close(context.Context) error { return nil }
func startAgentFilesSeed(context.Context, <-chan struct{}, *activator.Service) (*filesSeedServer, error) {
	return nil, errFilesSeedDelegation
}
func filesSeedClient(context.Context, string, io.Writer, int) error { return errFilesSeedDelegation }
