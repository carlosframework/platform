package host

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/hairpin"
	"github.com/carlosframework/platform/internal/instancectl"
)

func groupHairpinSnapshot() (*hairpin.Config, error) {
	c, err := hairpin.Load()
	if err != nil || c == nil {
		return nil, err
	}
	if v := os.Getenv("CARLOS_PUBLIC_IP"); v != "" && v != c.PublicIPv4 {
		return nil, fmt.Errorf("%w: public IPv4 override conflicts with snapshot", hairpin.ErrConfig)
	}
	if v := os.Getenv("CARLOS_PRIVATE_IP"); v != "" && v != c.PrimaryIPv4 {
		return nil, fmt.Errorf("%w: primary IPv4 override conflicts with snapshot", hairpin.ErrConfig)
	}
	if v := os.Getenv("CARLOS_PRIVATE_CIDR"); v != "" && v != c.PrivateCIDR {
		return nil, fmt.Errorf("%w: private CIDR override conflicts with snapshot", hairpin.ErrConfig)
	}
	return c, nil
}

func configureGroupHairpin(a *fixedAdmission) error {
	c, err := groupHairpinSnapshot()
	if err != nil || c == nil {
		return err
	}
	p, err := hairpin.Identity(os.Getpid())
	if err != nil {
		return err
	}
	configureGroupHairpinClient(a, instancectl.NewClient(controlsock.Path), p)
	return nil
}

func configureGroupHairpinClient(a *fixedAdmission, client *instancectl.Client, p hairpin.Process) {
	enableCtx, cancelEnable := context.WithCancel(context.Background())
	a.hairpinCancel = cancelEnable
	a.hairpin = func(enable bool) error {
		parent := context.Background()
		if enable {
			parent = enableCtx
		}
		ctx, cancel := context.WithTimeout(parent, 60*time.Second)
		defer cancel()
		return client.GroupHairpin(ctx, enable, p)
	}
}

// Task 4 calls this only after consuming its root maintenance permit, before
// any edge stop or replacement. Staging trees have no live host interfaces.
func (a *systemApplier) clearGroupHairpin() error {
	if g := a.groupMaintenance; g != nil && g.clearHairpin != nil {
		return g.clearHairpin()
	}
	if a.etcDir != "/etc" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return instancectl.ClearGroupHairpin(ctx)
}
