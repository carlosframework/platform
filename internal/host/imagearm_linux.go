//go:build linux

package host

import (
	"context"

	"github.com/carlosframework/platform/internal/systemd"
)

// imageWorkerUnits counts the image helper's workers that may still run,
// readable without privilege.
func imageWorkerUnits(ctx context.Context) (int, error) {
	out, err := systemd.Command(systemd.Systemctl, "list-units", "--all", "--plain", "--no-legend", "--no-pager", "carlos-image@*.service").Output(ctx)
	if err != nil {
		return 0, err
	}
	return countLiveUnits(string(out), "carlos-image@"), nil
}
