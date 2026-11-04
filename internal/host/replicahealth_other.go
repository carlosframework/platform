//go:build !linux

package host

import (
	"context"

	"github.com/carlosframework/platform/internal/replicas"
)

const replicaHealthSocket = "/run/carlos/.replicas/health.sock"

func serveReplicaHealth(context.Context, string, func() map[string]replicas.Snapshot) error {
	// Unsupported agents have no local snapshot server and nothing to retry.
	return nil
}
