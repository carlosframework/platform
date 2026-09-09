package cgroup

import "errors"

var (
	ErrStrictUnsupported = errors.New("cgroup: strict containment unsupported")
	ErrStrictRefused     = errors.New("cgroup: strict containment refused")
	ErrStrictState       = errors.New("cgroup: strict containment state refused")
	ErrStrictDeadline    = errors.New("cgroup: strict containment requires a live deadline")
)
