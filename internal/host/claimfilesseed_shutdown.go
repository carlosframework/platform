package host

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/activator"
)

const agentShutdownBudget = 90 * time.Second

func joinAgentShutdown(deadline time.Time, seedCtx context.Context, seedCancel context.CancelFunc, seedServer *filesSeedServer, cancelStartup context.CancelFunc, startupDone, dutiesDone <-chan struct{}) (context.Context, context.CancelFunc, error) {
	base, deadlineCancel := context.WithDeadline(context.Background(), deadline)
	cancel := func() {}
	if seedCtx != nil {
		base, cancel = activator.CleanupContext(base, 60*time.Second)
	}
	cancelStartup()
	if seedCtx != nil {
		seedCancel()
		join, stop := activator.CleanupContext(seedCtx, 30*time.Second)
		bounded, boundCancel := context.WithDeadline(join, deadline)
		err := seedServer.close(bounded)
		boundCancel()
		stop()
		if err != nil {
			return base, func() { cancel(); deadlineCancel() }, err
		}
	}
	join, stop := context.WithTimeout(base, 5*time.Second)
	defer stop()
	joinAgentStartup(join, startupDone)
	joinAgentStartup(join, dutiesDone)
	if seedCtx == nil {
		// Main starts this clock after joining startup duties.
		base, cancel = context.WithTimeout(base, 60*time.Second)
	}
	return base, func() { cancel(); deadlineCancel() }, nil
}
