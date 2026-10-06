//go:build !linux

package hostfiles

import "errors"

// newWatcher has no implementation off Linux; Run polls instead.
func newWatcher(root string, skip func(string, bool) bool) (watcher, error) {
	return nil, errors.New("no file watcher on this OS")
}
