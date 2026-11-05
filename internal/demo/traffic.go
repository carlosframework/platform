package demo

import (
	"context"
	"errors"
)

const (
	DefaultRequestCap        int64 = 2000
	DefaultBandwidthCapBytes int64 = 200000000
	MaxRequestCap            int64 = 1000000
	MaxBandwidthCapBytes     int64 = 10000000000
)

var ErrTrafficLimit = errors.New("DEMO-LIMIT")
var ErrTrafficUnavailable = errors.New("DEMO-UNAVAILABLE")

type TrafficIdentity struct{ ID, Lifetime, Host string }
type TrafficCaps struct{ Requests, BodyBytes int64 }

func (c TrafficCaps) Valid() bool {
	return c.Requests > 0 && c.Requests <= MaxRequestCap && c.BodyBytes > 0 && c.BodyBytes <= MaxBandwidthCapBytes
}

type TrafficCounter interface {
	Admit(context.Context, TrafficIdentity) error
	DebitBytes(context.Context, TrafficIdentity, int64) (int64, error)
}

// Serving controls travel only on the authenticated, assigned-box stream.
// ValidUntil and ExpiresAt are Unix seconds. Probe is connection-local.
type ServingControl struct {
	Revision   int64         `json:"revision"`
	ValidUntil int64         `json:"validUntil"`
	Probe      uint64        `json:"probe"`
	Enabled    bool          `json:"enabled"`
	Demos      []ServingDemo `json:"demos"`
}
type ServingDemo struct {
	Identity   TrafficIdentity `json:"identity"`
	Caps       TrafficCaps     `json:"caps"`
	ExpiresAt  int64           `json:"expiresAt"`
	Initialize bool            `json:"initialize,omitempty"`
}
