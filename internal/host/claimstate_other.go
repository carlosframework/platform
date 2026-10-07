//go:build !linux

package host

import "github.com/carlosframework/platform/internal/hostwrite"

func prepareClaimStateDirectory(string) error { return hostwrite.ErrUnavailable }
func claimStateDatabaseOwner(string) error    { return hostwrite.ErrUnavailable }

func prepareClaimStateDatabase(string) error { return hostwrite.ErrUnavailable }
