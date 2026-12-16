package provision

import "github.com/carlosframework/platform/internal/registry"

// The sign-in gate's converge half (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §5.2): the row's
// (gate, signin) pair is compared and repaired whole, so an upgraded row
// with the right hash and an empty signin does not stay in password mode.
// A minted row takes both from RouteFor (Upsert's pair rule); an owned or
// adopted row is repaired by the owned branch of Reconcile through
// registry.SetGate, which writes both in one UPDATE.

// signinPairDiffers reports whether the row's gate pair is not the
// record's.
func signinPairDiffers(existing registry.Route, rec Record) bool {
	return existing.Gate != rec.Gate || existing.SignIn != rec.SignInColumn()
}

// gatePairWord renders a gate pair for a log line: "open", "set" (a
// password gate) or "signin", never the hash or the column itself.
func gatePairWord(hash, signin string) string {
	if signin != "" {
		return "signin"
	}
	return gateWord(hash)
}
