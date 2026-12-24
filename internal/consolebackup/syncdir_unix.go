//go:build !windows

package consolebackup

func ignoreDirSync(err error) error { return err }
