package ops

import "errors"

// freeBytes: allow-start runs on a box.
func freeBytes(string) (uint64, error) { return 0, errors.New("it runs on a box, not on Windows") }
