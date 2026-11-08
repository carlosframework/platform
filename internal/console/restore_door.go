package console

import (
	"context"
	"net/http"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The restore intent (instance restore #658, spec §3). Only the instance
// door (handleAPIInstanceCreate) sets it, on the context it hands the
// lifetime create core for a request with "restore": true whose early
// restoreProof was eligible, and only for that one call. The core then runs
// the deciding restoreProof under its locks and acts on that verdict alone.
// A restore never carries the origin flag (restore_origin.go): its
// allocation records restore_of instead.

type restoreKey struct{}

// withRestore marks ctx as a restore asked as ask. Its Shape is ignored: the
// core asks about the record it is about to write.
func withRestore(ctx context.Context, ask restoreAsk) context.Context {
	ask.Shape = nil
	return context.WithValue(ctx, restoreKey{}, ask)
}

// restoreFrom is the restore ctx carries, if it carries one.
func restoreFrom(ctx context.Context) (restoreAsk, bool) {
	ask, ok := ctx.Value(restoreKey{}).(restoreAsk)
	return ask, ok
}

// markConflicted reports whether ref is the refusal markForCreate answers
// for a mark already there once the history is active (S1). It is the only
// 409 markForCreate answers; markHost's own refusals are 503s.
func markConflicted(ref *doorRefusal, host string) bool {
	return ref != nil && ref.Status == http.StatusConflict && ref.Msg == msgHostUsed(host)
}

// restoreHint is C2 (spec §3, §7): an ordinary create whose mark step
// answered S1 is told how to restore when a restore of the same request
// would pass both stages, and only then. It asks restoreProof about the
// record the create was about to write, under the locks the core holds.
// Only the instance door's plain create can be the same request with
// --restore (a seed or import is never plain, row 10), so any other caller
// keeps S1 without asking. Every other verdict, another owner's above all,
// keeps s1 byte for byte.
func (s *Server) restoreHint(ctx context.Context, rec provision.Record, accountID int64, lifetime string, s1 doorRefusal) doorRefusal {
	if !originEligible(ctx) {
		return s1
	}
	placement := ""
	if _, fleet := registry.FleetPlacement(rec.Region); fleet {
		placement = rec.Region
	}
	shape := rec
	v := s.restoreProof(ctx, restoreAsk{Account: rec.Account, App: rec.App, Lifetime: lifetime, Host: rec.Host,
		Region: rec.Region, RegionSpecified: true, AccountID: accountID,
		Kind: rec.Kind, Role: rec.Role, Placement: placement, Pool: rec.Pool, Addrs: rec.Addrs, Shape: &shape})
	if v.Refusal != nil || !v.Owner || v.Duplicate {
		return s1
	}
	return doorRefusal{Status: s1.Status, Msg: msgRestoreHint(rec.Host)}
}
