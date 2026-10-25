package provision

import (
	"context"
	"errors"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/release"
)

type RetireRef struct {
	Family, Account, App, Host, Name, By string
	// Required by rollbacks: never retire a successor to the failed attempt.
	Incarnation string
	// Expect is what a claims-off retirement admitted with lifetimes on
	// requires of the record before it acts (self-serve moves plan 1, Task
	// 4). The claims-on branch and the legacy delete ignore it.
	Expect RetireExpectation
}

// RetireExpectation is a claims-off caller's statement of which record it
// means to retire. At most one field is set; the zero value is "whatever is
// current" (a detach).
//
//   - Absent: the caller saw no record. A record present now is someone
//     else's and is left untouched; an absent key still has its owned live
//     slot retired.
//   - ETag: the caller read the record under this ETag. Any other body, or
//     none, is a CAS conflict.
//   - Incarnation: the caller made this lifetime. A record of any other
//     lifetime, or none, is left untouched.
type RetireExpectation struct {
	Absent      bool
	ETag        string
	Incarnation uint64
}

// Set reports how many of the expectation's fields are set; more than one
// is a programming error.
func (e RetireExpectation) Set() int {
	n := 0
	if e.Absent {
		n++
	}
	if e.ETag != "" {
		n++
	}
	if e.Incarnation != 0 {
		n++
	}
	return n
}

type ClaimRetirer interface {
	RetireRecord(context.Context, RetireRef) error
}
type RetireOptions struct {
	HostClaim bool
	Claims    ClaimRetirer
}

var ErrClaimRetirer = errors.New("provision: claim retirement unavailable")

func RetireRecord(ctx context.Context, s release.Store, ref RetireRef, opt RetireOptions) error {
	if !opt.HostClaim {
		switch ref.Family {
		case "instance":
			return DeleteRecord(ctx, s, ref.Account, ref.App, ref.Host)
		case "sidecar":
			return DeleteSidecarRecord(ctx, s, ref.Account, ref.App, ref.Name)
		default:
			return ErrClaimRetirer
		}
	}
	if opt.Claims == nil || !controlname.ValidAccount(ref.Account) || !controlname.ValidApp(ref.App) || !controlname.ValidHostShape(ref.Host) {
		return ErrClaimRetirer
	}
	switch ref.Family {
	case "instance":
		if ref.Name != "" {
			return ErrClaimRetirer
		}
	case "sidecar":
		if !controlname.ValidLabel(ref.Name) || ref.Host != SidecarHost(ref.Name, ref.App, ref.Account) {
			return ErrClaimRetirer
		}
	default:
		return ErrClaimRetirer
	}
	return opt.Claims.RetireRecord(ctx, ref)
}
