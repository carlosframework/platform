package host

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
)

func armHAPlacement(svc *activator.Service, page func(context.Context, string, string, string) error) {
	setHAAwakeApps(svc.AwakeApps)
	svc.OnHAOverCapacity = func(region, host, ref string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := page(ctx, alerting.LevelWarning, fmt.Sprintf("Region %s needs more capacity", region), fmt.Sprintf("Region %s is short on spare capacity. Instance %s is waking on %s. Add capacity to the region.", region, host, ref)); err != nil {
			// As wireRawSecretPages does: a page that fails is logged, or
			// nobody learns the region ran short.
			log.Printf("agent: %s: the region %s capacity page failed: %v", host, region, err)
		}
	}
}
