package plaincopy

import (
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Route is what LocalScope reads of a host's route on the box.
type Route struct {
	Host                   string
	Hibernate, Sidecar, HA bool
}

// LocalScope is whether slice 1 copies a host with this route on this box,
// as far as the box can tell without a request (spec §2): Claims on a box
// with host claims on, Scope for a sidecar or a host that does not sleep,
// HA for a high-availability one, otherwise OK. Eligible asks the rest, of
// the record.
func LocalScope(rt Route, claimsOff bool) Reason {
	switch {
	case !claimsOff:
		return Claims
	case rt.Sidecar, !rt.Hibernate:
		return Scope
	case rt.HA:
		return HA
	}
	return OK
}

// Identity is dbreads.Identity, field for field and in the same order. It
// is a type of its own because importing dbreads here is a cycle: dbreads
// reaches dbverify, which imports this package for Reason. Callers convert
// with dbreads.Identity(id), which stops compiling when the two drift.
type Identity struct {
	Account, App, Host, Region, Incarnation string
}

// Eligible is the final check's answer from one judged observation of a
// host's record (spec §4.2): OK, the identity the record gives and when its
// current copy began, or why there is no copy. The lifetime and every
// record field of spec §2 come from obs alone, so they hold of the same
// record. An absent record beside an absent slot is judged LifetimeValid,
// so Present is asked first.
//
// HA is HA and a pool or fleet placement is Scope: those records are whole
// and slice 1 does not copy them. Any other miss is RecordChanged: the
// record is not the sleeping instance of boxRegion the drill tested.
func Eligible(obs provision.Observation, boxRegion string) (Identity, time.Time, Reason) {
	rec := obs.Rec
	if !obs.Present || rec == nil || obs.Verdict != provision.LifetimeValid || rec.Retired ||
		rec.KindOrDefault() != "instance" || rec.Demo != nil {
		return Identity{}, time.Time{}, RecordChanged
	}
	if rec.HA {
		return Identity{}, time.Time{}, HA
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet || rec.Pool != "" {
		return Identity{}, time.Time{}, Scope
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil || rec.Region != boxRegion {
		return Identity{}, time.Time{}, RecordChanged
	}
	return Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Region: rec.Region, Incarnation: inc},
		provision.CopySince(*rec), OK
}
