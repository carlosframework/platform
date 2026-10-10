//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
)

var claimContainmentAgentRoot = func(context.Context) (string, error) { return "", ErrClaimStopUnavailable }
var claimContainmentInspect = func(string) (hostbox.LaunchGroup, error) { return hostbox.LaunchGroup{}, ErrClaimStopUnavailable }
