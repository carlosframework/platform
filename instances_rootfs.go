package main

import (
	"fmt"
	"slices"
	"strings"
)

// The RUNTIME and WORKERS columns of `carlos instances list`, and the line
// `carlos instances create` prints for a rootfs instance (rootfs apps spec
// §5.4, §5.6). Every word here is a row of the rootfs copy deck
// (RFS-4-C12 to C19); the list appends the two columns after SEED, so each
// column a script already reads stays where it was.

const (
	instancesColRuntime = "RUNTIME" // RFS-4-C12
	instancesColWorkers = "WORKERS" // RFS-4-C13
)

// runtimeCell is the RUNTIME column. A rootfs instance says rootfs, and
// whether it hibernates; a static or service route has no runtime of its
// own, and a runtime this client does not know is inert, so both show a
// dash rather than claim binary.
func runtimeCell(r apiInstanceRecord) string {
	switch {
	case r.Runtime == "rootfs-v1":
		if r.Hibernate != nil && *r.Hibernate {
			return "rootfs, hibernates" // RFS-4-C16
		}
		return "rootfs" // RFS-4-C15
	case r.Kind == "static" || r.Kind == "service", r.Runtime != "":
		return "-"
	}
	return "binary" // RFS-4-C14
}

// workersCell is the WORKERS column: the workers running out of the ones
// the box reports, and the first crash-looping one by name. A worker the
// box has registered but not started yet reports restarting with no
// restarts, so it counts as not running and is never named: only a worker
// at the backoff's cap (crash-loop) is. A dash when the box reports none.
func workersCell(r apiInstanceRecord) string {
	if r.Rollout == nil || len(r.Rollout.Workers) == 0 {
		return "-"
	}
	ws := slices.Clone(r.Rollout.Workers)
	slices.SortFunc(ws, func(a, b apiWorker) int { return strings.Compare(a.Name, b.Name) })
	running, looping := 0, ""
	for _, w := range ws {
		switch {
		case w.State == "running":
			running++
		case w.State == "crash-loop" && looping == "":
			looping = w.Name
		}
	}
	if looping != "" {
		return fmt.Sprintf("%d/%d, %s restarting", running, len(ws), looping) // RFS-4-C17
	}
	return fmt.Sprintf("%d/%d", running, len(ws))
}

// instanceRuntimeLine is what create says under "created instance" for a
// rootfs instance: whether it is always on or hibernates. "" otherwise.
func instanceRuntimeLine(rec apiInstanceRecord) string {
	if rec.Runtime != "rootfs-v1" {
		return ""
	}
	if rec.Hibernate != nil && *rec.Hibernate {
		return "rootfs, hibernates when idle" // RFS-4-C19
	}
	return "rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request" // RFS-4-C18
}

// processSizesCell is the PROCESS-SIZES column (#1743): the size each
// worker was given, "sidekiq:12g", sorted and comma-joined so the cell is
// one field; a dash for a record without.
func processSizesCell(r apiInstanceRecord) string {
	if len(r.ProcessSizes) == 0 {
		return "-"
	}
	cells := make([]string, 0, len(r.ProcessSizes))
	for worker, size := range r.ProcessSizes {
		cells = append(cells, worker+":"+size)
	}
	slices.Sort(cells)
	return strings.Join(cells, ",")
}

// processInForceCell is the PROCESS-IN-FORCE column (#1743): what the box
// reports for each worker, comma-joined; a dash for a record without a
// size or with no report from its box.
func processInForceCell(r apiInstanceRecord) string {
	if len(r.ProcessSizes) == 0 {
		return "-"
	}
	cells := strings.Fields(r.ProcessInForce)
	if len(cells) == 0 {
		return "-"
	}
	slices.Sort(cells)
	return strings.Join(cells, ",")
}
