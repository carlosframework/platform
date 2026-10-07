package activator

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
)

// ErrClaimIsolationUnavailable blocks every current launch shape until the
// root instance-control protocol can validate a durable role reservation.
var ErrClaimIsolationUnavailable = fmt.Errorf("%w: isolated root launcher cannot carry claim reservations", hostbox.ErrUnsupported)

type RoleProducer struct {
	Context context.Context
	Finish  func(error)
}

type RoleLaunch struct {
	RegisterProducer func(context.Context, string) (RoleProducer, error)
	Initialize       func(context.Context) error
	Parent           *cgroup.Prepared
	ParentPath       string
	CgroupRoot       string
	Target           hostguard.FenceTarget
	Work             hostwrite.Work
	Identity         hostwrite.Identity
	Journal          *hostbox.LaunchJournal
	Executable       func(context.Context, *exec.Cmd) (*os.File, error)
}
