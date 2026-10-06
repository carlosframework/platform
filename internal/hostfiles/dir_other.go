//go:build !unix

package hostfiles

import "errors"

// The publisher reads a files directory by descriptor, without following
// links, which needs openat. The agent runs on Linux; elsewhere this
// package builds, restores and reads manifests, and does not publish.
var errNoPublish = errors.New("hostfiles: publishing a directory is not supported on this OS")

type dirHandle struct{}

func openTree(path string) (*dirHandle, error) { return nil, errNoPublish }
func (d *dirHandle) Close() error              { return nil }
func (d *dirHandle) Name() string              { return "" }

func syncTree(d *dirHandle, p *Publisher, skip func(string, bool) bool, visit func(*dirHandle, string, string) error) error {
	return errNoPublish
}

func (d *dirHandle) descend(rel string) (*dirHandle, bool, error) { return nil, false, errNoPublish }

func readStable(d *dirHandle, name string) ([]byte, uint32, fileState, error) {
	return nil, 0, fileUnreadable, errNoPublish
}
