//go:build !linux

package host

import "testing"

func configureRev2Launch(t *testing.T, _ *launchFixture) { t.Skip("root launch requires Linux") }
