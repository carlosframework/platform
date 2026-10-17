//go:build !linux

package host

import "io"

func runSystemClaims([]string, io.Writer) error { return errActivation }
