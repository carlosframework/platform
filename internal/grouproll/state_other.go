//go:build !(linux || darwin)

package grouproll

import "os"

// errUnsupportedSystem: carlos system group runs on Linux and macOS only
// (spec §4); the session transport needs a pseudo-terminal.
var errUnsupportedSystem = Refusal{Key: "windows"}

func privateFile(string, int, int) (*os.File, error) { return nil, errUnsupportedSystem }

func lstatOwner(string) (fileInfo, error) { return fileInfo{}, errUnsupportedSystem }

func syncDirectory(string) error { return errUnsupportedSystem }

func lockExclusive(*os.File) error { return errUnsupportedSystem }
