//go:build windows

package consolebackup

// Windows cannot sync a directory; the console does not run there.
func ignoreDirSync(error) error { return nil }
