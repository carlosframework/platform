package host

import (
	"context"
	"fmt"
	"slices"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stageNew picks the rows root's stage pass installs before its box-wide
// work (#1582): new instances whose process the activator owns. An
// adoptable instance with no Backing and no Unit (so never a capability
// route) that has no installed Version yet. A unit-backed route keeps the
// full pass's order, config sync before release adoption, so its first
// start sees its env file; an exec route's config is the agent's
// (configBeforeWake). The rows are the registry's, which the full pass
// reads anyway; nothing the agent names elsewhere chooses them.
func stageNew(rt registry.Route) bool {
	return release.Adoptable(rt) && rt.Backing == "" && rt.Unit == "" && !release.CapabilityRoute(rt) && rt.Version == ""
}

// stageNewFirst runs a release pass narrowed to stageNew's rows when the
// registry has any, so a new instance of a build the box already has is
// stamped installed seconds after its record instead of after config sync,
// the restart floor and the capability converge. The pass is PassFilter with
// stageNew as its extra predicate, which PassFilter applies to each route as
// root resolves it, under every gate the full pass applies.
//
// The pass builds its own setup at its start and closes it at its end;
// nothing of it reaches the full pass, which builds its own. A setup that
// fails, or whose root history could not be set up (historyErr, which the
// full pass logs and goes on from, as it always has), runs no early pass.
// Every failure is a line: the full pass follows whatever happens here.
func stageNewFirst(ctx context.Context, list func() ([]registry.Route, error), build func() (*rootPassSetup, error),
	pass func(ctx context.Context, extra func(registry.Route) bool, opts []release.PassOption) error, logf func(string, ...any)) {
	rows, err := list()
	if err != nil {
		logf("adopt: new instances first: list routes: %v", err)
		return
	}
	if !slices.ContainsFunc(rows, stageNew) {
		return
	}
	setup, err := build()
	if err == nil && setup.historyErr != nil {
		err = fmt.Errorf("root history: %w", setup.historyErr)
	}
	if err != nil {
		setup.close()
		logf("adopt: new instances first: not run: %v", err)
		return
	}
	defer setup.close()
	if err := pass(ctx, stageNew, setup.opts); err != nil {
		logf("adopt: new instances first: %v", err)
	}
}
