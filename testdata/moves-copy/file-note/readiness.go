package fixture

// Not compiled: testdata is ignored by the go tool.

import "fmt"

type noFreshRate struct{ which string }

func (e *noFreshRate) Error() string {
	return fmt.Sprintf("no fresh rate measurement for %s", e.which)
}

var errFsync = &noFreshRate{which: "the disk's per-file sync"}
