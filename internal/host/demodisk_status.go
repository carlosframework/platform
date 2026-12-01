// A demo box's disk numbers (demo disk bound plan, slice 1): box status
// reports the room on /data and /run in bytes and inodes and the demo
// builds root keeps, and the disk alert reads the highest use of any of
// them, so a demo that fills the inodes or /run is warned about before the
// box goes down.
package host

import (
	"encoding/json"
	"os"

	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/status"
)

// demoRunDir is the tmpfs demo run dirs live on today (/run/carlos/instances).
const demoRunDir = "/run"

// demoDiskProbe is the status tick's and the alert loop's reading on a demo
// box (CARLOS_DEMO_BOX set, valid or not: a misconfigured demo box is still
// one), nil on any other. room is a filesystem's statfs; builds is root's
// retention record. A part that does not read is absent.
func demoDiskProbe(getenv func(string) string, room func(string) (*status.FilesystemRoom, error), builds func() (*status.DemoBuilds, error)) func() *status.DemoDisk {
	if getenv("CARLOS_DEMO_BOX") == "" {
		return nil
	}
	return func() *status.DemoDisk {
		d := &status.DemoDisk{}
		if r, err := room(dataDir()); err == nil {
			d.Data = r
		}
		if r, err := room(demoRunDir); err == nil {
			d.Run = r
		}
		if b, err := builds(); err == nil {
			d.Builds = b
		}
		return d
	}
}

// productionDemoDiskProbe is demoDiskProbe on this box.
func productionDemoDiskProbe() func() *status.DemoDisk {
	return demoDiskProbe(os.Getenv, filesystemRoom, func() (*status.DemoBuilds, error) {
		return readDemoBuilds(func() (rootstate.Store, error) { return rootstate.Open(demoRetentionDir, false, true) })
	})
}

// readDemoBuilds reads root's retention record (demoretention.go) as the
// agent may: a root-owned public directory, by descriptor.
func readDemoBuilds(open func() (rootstate.Store, error)) (*status.DemoBuilds, error) {
	s, err := open()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	raw, err := s.Read(demoRetentionRecord)
	if err != nil {
		return nil, err
	}
	var rec demoRetentionStatus
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.Schema != 1 {
		return nil, os.ErrInvalid
	}
	return &status.DemoBuilds{Outputs: rec.Outputs, OutputBytes: rec.OutputBytes, At: rec.At, Backlog: rec.Backlog, BacklogSince: rec.BacklogSince, Held: rec.Held}, nil
}

// diskReading is one filesystem's use and what was measured, which the
// disk alert names.
type diskReading struct {
	frac  float64
	where string
}

// What a demo box's disk alert measured (alertSentence names it).
const (
	diskWhereData       = "/data"
	diskWhereDataInodes = "/data inodes"
	diskWhereRun        = "/run"
	diskWhereRunInodes  = "/run inodes"
)

// demoDiskFill is the highest use of anything d read: /data's blocks and
// inodes, and /run's bytes and inodes. nil when d read nothing.
func demoDiskFill(d *status.DemoDisk) *diskReading {
	if d == nil {
		return nil
	}
	var fill *diskReading
	higher := func(free, total int64, where string) {
		if total <= 0 || free < 0 || free > total {
			return
		}
		f := 1 - float64(free)/float64(total)
		if fill == nil || f > fill.frac {
			fill = &diskReading{frac: f, where: where}
		}
	}
	if r := d.Data; r != nil {
		higher(r.FreeBytes, r.Bytes, diskWhereData)
		higher(r.FreeInodes, r.Inodes, diskWhereDataInodes)
	}
	if r := d.Run; r != nil {
		higher(r.FreeBytes, r.Bytes, diskWhereRun)
		higher(r.FreeInodes, r.Inodes, diskWhereRunInodes)
	}
	return fill
}

// readDemoDisk is the status tick's reading: nil on a box that is not a
// demo box.
func readDemoDisk() *status.DemoDisk {
	if p := productionDemoDiskProbe(); p != nil {
		return p()
	}
	return nil
}
