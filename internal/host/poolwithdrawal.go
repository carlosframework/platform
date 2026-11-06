package host

import (
	"context"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var armedPoolWithdrawal atomic.Pointer[activator.Service]
var poolWithdrawalBackoff provision.PoolWithdrawalBackoff

func preparePoolWithdrawal(ctx context.Context, rt registry.Route) error {
	svc := armedPoolWithdrawal.Load()
	if svc == nil {
		return provision.PoolWithdrawalPending("hook")
	}
	return svc.PreparePoolWithdrawal(ctx, rt)
}

func finishPoolWithdrawal() {
	if svc := armedPoolWithdrawal.Load(); svc != nil {
		svc.ReapPoolWithdrawals()
	}
}
