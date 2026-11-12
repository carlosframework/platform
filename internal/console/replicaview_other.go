//go:build !linux

package console

import (
	"context"

	"github.com/carlosframework/platform/internal/replicas"
)

// The snapshot socket is served by Linux agents only. Elsewhere there is no
// hub reading, and every copy reads unknown.
func readReplicaHealthSocket(context.Context, string) (map[string]replicas.Snapshot, error) {
	return nil, errNoHubReading
}
