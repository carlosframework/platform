//go:build !linux

package console

import "errors"

// niceValue is not read off linux: requireNiced checks the priority only
// there (getpriority's encoding differs, and windows has none).
func niceValue() (int, error) {
	return 0, errors.New("the priority is read on linux only")
}
