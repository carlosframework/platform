package registry

import "errors"

// ErrRuntimeFixed is SetHibernate's refusal of a row whose Runtime is not
// "": a rootfs row's hibernation is fixed when the row is minted, like its
// runtime (spec §5.0). It is one of remoteErrors, so errors.Is holds across
// the service-user child that root's `carlos route hibernate` writes through.
var ErrRuntimeFixed = errors.New("registry: a rootfs row's hibernation is fixed when it is minted")

// ErrRuntimePlacement is SetPlacement's refusal of a row whose Runtime is
// not "": an instance with a runtime never moves, so its placement is fixed
// when it is minted. One of remoteErrors.
var ErrRuntimePlacement = errors.New("registry: a row with a runtime keeps the placement it was minted with")

// Rootfs reports whether t runs a rootfs image (Runtime RuntimeRootfsV1).
// An unknown runtime is not rootfs: it refuses before any start (Plan 2).
func (t Route) Rootfs() bool { return t.Runtime == RuntimeRootfsV1 }

// ErrRootfsRow is UpsertUnlessRootfs's refusal: the host's row has a
// runtime, so it comes from its record and `carlos add` may not rewrite it.
// One of remoteErrors.
var ErrRootfsRow = errors.New("registry: the host's row runs a rootfs image, which only its record writes")

// ActivatorOwned reports whether the activator starts and stops t's
// process: a hibernating instance, or any instance with a runtime, resident
// or not. An unknown runtime is fixed and inert: the activator owns the row
// (and refuses to start it, Plan 2), so nothing else ever runs it. A sidecar
// is never owned here; its worker path is separate.
func (t Route) ActivatorOwned() bool {
	return t.Kind == "instance" && (t.Hibernate || t.Runtime != "" || t.Stateless)
}

// LaunchedWithoutDatabase reports whether t's process is started with no
// database named in its arguments or its environment.
func (t Route) LaunchedWithoutDatabase() bool { return t.Stateless || t.NoDatabase }

// Resident reports whether t is an always-awake rootfs instance: the
// activator owns it and keeps it running without waiting for a request.
func (t Route) Resident() bool {
	return t.Kind == "instance" && (t.Rootfs() || (t.Runtime == "" && t.Stateless)) && !t.Hibernate
}

// ActivatorLeased reports whether the activator holds t's lease and
// replication: every hibernating row, binary sidecars included (they
// hibernate: provision's sidecarRouteFor), and every instance with a
// runtime, residents and unknown runtimes alike, so box-wide litestream
// never claims a rootfs row's database. Box-wide litestream covers the rest.
func (t Route) ActivatorLeased() bool {
	return t.Hibernate || (t.Kind == "instance" && t.Runtime != "")
}
