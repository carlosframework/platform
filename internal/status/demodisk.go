package status

import "time"

// DemoDisk is a demo box's disk numbers (demo disk bound plan, slice 1):
// the room left on /data and on /run, in bytes and inodes, and the demo
// builds the box keeps. It rides in the bucket-private Metrics block only
// on demo boxes; nil everywhere else and on boxes from before it.
type DemoDisk struct {
	// Data and Run are /data and the /run tmpfs. nil: not read.
	Data *FilesystemRoom `json:"data,omitempty"`
	Run  *FilesystemRoom `json:"run,omitempty"`
	// Builds is root's record of its last demo build retention run. nil:
	// no record read.
	Builds *DemoBuilds `json:"builds,omitempty"`
}

// FilesystemRoom is one filesystem's statfs numbers: what is free to an
// unprivileged writer, and the totals. A zero is a reading, not unknown.
type FilesystemRoom struct {
	FreeBytes  int64 `json:"free_bytes"`
	Bytes      int64 `json:"bytes"`
	FreeInodes int64 `json:"free_inodes"`
	Inodes     int64 `json:"inodes"`
}

// DemoBacklogStale is how old a demo build retention backlog may get
// before box status gives it a line of its own (plan slice 1).
const DemoBacklogStale = 24 * time.Hour

// DemoBuilds is the staged demo build outputs root's last retention run
// left, and its backlog: for each demo app, the larger of the outputs it
// keeps above its bound and those the run could not delete, with when that
// began (zero when there is none).
type DemoBuilds struct {
	Outputs      int       `json:"outputs"`
	OutputBytes  int64     `json:"output_bytes"`
	At           time.Time `json:"at"`
	Backlog      int       `json:"backlog"`
	BacklogSince time.Time `json:"backlog_since,omitzero"`
	// Held is every demo app whose builds are all kept and whose updates
	// are refused until an operator clears the cause, as "<app>: <why>".
	// Shown even with no backlog.
	Held []string `json:"held,omitempty"`
}
