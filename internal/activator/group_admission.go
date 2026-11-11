package activator

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/registry"
)

var ErrTenantAdmission = errors.New("This service is starting. Try again later.")

func (a *Service) TenantAdmitted() bool { return a.TenantAdmittedFunc == nil || a.TenantAdmittedFunc() }
func (a *Service) TenantAdmissionExempt(rt registry.Route) bool {
	return a.TenantExempt != nil && a.TenantExempt(rt)
}
func (a *Service) tenantStartRefusal(rt registry.Route) error {
	if a.TenantStartsClosed != nil && a.TenantStartsClosed() {
		return ErrTenantAdmission
	}
	if a.TenantAdmissionExempt(rt) {
		return nil
	}
	if !a.TenantAdmitted() || (a.TenantStartAllowed != nil && !a.TenantStartAllowed()) {
		return ErrTenantAdmission
	}
	return nil
}
func (a *Service) CloseTenantAdmission() {
	if a.TenantAdmissionClose != nil {
		a.TenantAdmissionClose()
	}
}
func (b *ExecBackend) tenantStartRefusal(rt registry.Route) error {
	if b.TenantStartAllowed != nil && !b.TenantStartAllowed(rt) {
		return ErrTenantAdmission
	}
	return nil
}

func (a *Service) startOwnedLocked(e *actEntry, waking bool) error {
	if err := a.ownedLocked(e, waking); err != nil {
		return err
	}
	return a.tenantStartRefusal(e.route)
}

type tenantAdmissionKey struct{}

func withTenantAdmission(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, tenantAdmissionKey{}, check)
}
func askTenantAdmission(ctx context.Context) error {
	if f, ok := ctx.Value(tenantAdmissionKey{}).(func() error); ok {
		return f()
	}
	return nil
}

func (b *ExecBackend) admissionContext(ctx context.Context, rt registry.Route) context.Context {
	if b.TenantStartAllowed == nil {
		return ctx
	}
	return withTenantAdmission(ctx, func() error { return b.tenantStartRefusal(rt) })
}
func (b *ExecBackend) admissionBefore(rt registry.Route, before func() error) func() error {
	if b.TenantStartAllowed == nil {
		return before
	}
	return func() error {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		return b.tenantStartRefusal(rt)
	}
}

func (a *Service) TenantAdmissionStarting() bool {
	if a.TenantAdmissionStartingFunc != nil {
		return a.TenantAdmissionStartingFunc()
	}
	return !a.TenantAdmitted()
}
