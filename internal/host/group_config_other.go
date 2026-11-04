//go:build !linux

package host

import "github.com/carlosframework/platform/internal/hostenv"

func initializeGroupLaunch(hostenv.GroupConfig) error { return errGroupLaunch }
