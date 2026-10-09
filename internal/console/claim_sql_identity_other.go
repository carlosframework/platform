//go:build !linux

package console

import "github.com/carlosframework/platform/internal/hostops"

// Claim-on console SQL recovery requires an implemented physical database
// identity. Flag-off Open never calls this function.
func sqlPhysicalIdentity(string) (string, error) { return "", hostops.ErrContract }
