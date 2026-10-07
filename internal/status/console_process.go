package status

// ConsoleProcess is emitted by the trusted local box reporter after measuring
// the running process and checking all root-owned launch and replacement paths.
type ConsoleProcess struct {
	ConsoleID             string `json:"console_id"`
	Enrollment            string `json:"enrollment"`
	ProcessID             string `json:"process_id"`
	BinarySHA256          string `json:"binary_sha256"`
	GuardFloorSHA256      string `json:"guard_floor_sha256"`
	AllLaunchPathsGuarded bool   `json:"all_launch_paths_guarded"`
}
