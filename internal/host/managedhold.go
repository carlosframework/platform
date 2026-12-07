package host

import (
	"context"
	"log"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// The heartbeat's hold fields (managed fleets 2c-lite Task 1, Paul's rule
// 21). On a managed box each status tick asks root's door for the hold id
// root committed and root's systemd count of workload units still running
// (held_active), before it reads the routes: so in a snapshot that carries
// a hold id, root's count and every route count were taken after root
// committed that hold. The console terminates a box it is removing only on
// such a heartbeat with its own hold id, held_active 0 and zero route
// counts.

// managedHoldHeartbeat is root's hold id and held_active for this tick:
// ("", nil) on a BYO box (no door call), on a box root has not held, and
// on any error. A variable so a test can stand in for root's door.
var managedHoldHeartbeat = func(ctx context.Context) (holdID string, heldActive *int) {
	_, managed, _ := managedIdentityAt("/")
	if !managed {
		return "", nil
	}
	return managedHoldHeartbeatFrom(ctx, managedHoldDoorFor())
}

// managedHoldDoorFor is root's door on this box; a variable so a test can
// count what the heartbeat asks.
var managedHoldDoorFor = func() managedHoldDoor { return instancectl.NewClient(controlsock.Path) }

// managedHoldHeartbeatFrom asks door on a managed box.
func managedHoldHeartbeatFrom(ctx context.Context, door managedHoldDoor) (string, *int) {
	holdID, heldActive, err := door.ManagedHoldState(ctx)
	if err != nil {
		log.Printf("agent: status tick: managed hold: root door: %v", err)
		return "", nil
	}
	if holdID == "" {
		return "", nil
	}
	return holdID, &heldActive
}

// managedStatusRoutes is statusTick's first read: root's hold
// (managedHoldHeartbeat), then the routes, in that order, and the stamp
// that puts the managed fields (the key status, the hold id and
// held_active) on the tick's box snapshot.
func managedStatusRoutes(ctx context.Context, reg *registry.Registry) ([]registry.Route, func(*status.Box), error) {
	holdID, heldActive := managedHoldHeartbeat(ctx)
	routes, err := reg.List()
	return routes, func(b *status.Box) {
		b.ManagedKey = managedKeyHeartbeat()
		b.ManagedHold, b.ManagedHeldActive = holdID, heldActive
	}, err
}
