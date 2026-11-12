//go:build !linux

package boxself

// The agent and the drill run only on Linux; anywhere else every monitor
// file read and write is refused rather than done without the Linux
// no-follow guarantees.

func readFile(string, int) ([]byte, error) { return nil, ErrUnsupported }

func writeFile(string, []byte) error { return ErrUnsupported }

func removeFile(string) error { return ErrUnsupported }

func reapStaging(string) error { return ErrUnsupported }
