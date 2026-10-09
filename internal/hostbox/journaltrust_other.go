//go:build !linux

package hostbox

import "os"

func checkTrustedJournalDir(string, bool) error           { return ErrUnsupported }
func readTrustedJournal(string) ([]byte, error)           { return nil, ErrUnsupported }
func readTrustedJournalDir(string) ([]os.DirEntry, error) { return nil, ErrUnsupported }
