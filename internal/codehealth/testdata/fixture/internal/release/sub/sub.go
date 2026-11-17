// Package sub is release's own subpackage, and imports it: counted.
package sub

import "fixture.test/internal/release"

func V() int { return release.V() }
