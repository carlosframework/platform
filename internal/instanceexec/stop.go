package instanceexec

import "time"

// StopBudget is how long instance-stop waits for the main process after
// its SIGTERM before it SIGKILLs it, and killWait how long it then waits
// to see the exit. Together they end inside the templates'
// TimeoutStopSec=20; should systemd's timer still fire first, the
// templates' TimeoutStopFailureMode=kill makes that a SIGKILL, never a
// second SIGTERM (#528).
const (
	StopBudget = 18 * time.Second
	KillWait   = time.Second
)
