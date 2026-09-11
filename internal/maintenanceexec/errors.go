package maintenanceexec

import "errors"

var ErrRefused = errors.New("maintenance execution: refused")
var ErrUncertain = errors.New("maintenance execution: process cleanup uncertain")
