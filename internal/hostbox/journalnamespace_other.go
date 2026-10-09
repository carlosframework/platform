//go:build !linux

package hostbox

func PrepareRootJournalDirectory(string) error { return ErrUnsupported }
