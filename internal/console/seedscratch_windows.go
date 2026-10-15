//go:build windows

package console

import "errors"

// scratchFree: the console does not run on Windows; the pool then has no
// capacity and every seed door answers 507.
func scratchFree(string) (int64, error) { return 0, errors.New("no free-space reading on windows") }
