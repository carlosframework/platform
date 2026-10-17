//go:build !linux

package host

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/hostbox"
)

func generationPayloadFiles(ctx context.Context, _ string, payloads []hostbox.GenerationPayload) error {
	for _, p := range payloads {
		for _, e := range p.Inventory.Entries {
			if e.Kind != "route" && e.Kind != "timer" {
				return os.ErrPermission
			}
		}
	}
	return ctx.Err()
}
