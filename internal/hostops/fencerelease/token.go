package fencerelease

import private "github.com/carlosframework/platform/internal/hostops/internal/fencerelease"

// Token exposes the value type without exposing its constructor.
// Go's internal import rule reserves construction to hostops.
type Token = private.Token
