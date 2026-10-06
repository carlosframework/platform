package stopevidence

import "errors"

var (
	ErrIncomplete   = errors.New("stopevidence: incomplete descriptor scan")
	ErrUnsupported  = errors.New("stopevidence: unsupported platform")
	ErrInvalidInput = errors.New("stopevidence: invalid input")
)
