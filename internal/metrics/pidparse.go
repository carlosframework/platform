// /proc/<pid> parsers — the per-process counterpart of the cgroup parsers in
// parse.go, for instances that have no unit cgroup to read: an exec-backed
// instance is a direct child of `carlos agent` inside the agent's own cgroup
// (issue #118), so its readings come from /proc/<pid>/{stat,status,io}
// instead. Same package contract as everything else here: parse text the
// caller read, fail toward nil, never touch the OS.
package metrics

import (
	"strconv"
	"strings"
)

// userHZ is the tick unit of /proc/<pid>/stat's utime/stime fields. The
// kernel fixes the userspace-visible USER_HZ at 100 on every architecture
// CARLOS runs on (it is independent of the kernel's internal CONFIG_HZ), so
// a constant is the honest value — there is no portable syscall to ask for
// it without cgo.
const userHZ = 100

// ParsePidStatCPUUsec parses /proc/<pid>/stat and returns utime+stime as CPU
// microseconds — the same unit as cpu.stat's usage_usec, so the reading
// feeds UnitCPUFrac's delta machinery unchanged. The comm field (2) is the
// process name in parentheses and may itself contain spaces and parens, so
// fields are located from the LAST ')' — counting from the front would
// misparse any binary with a space in its name. After that anchor the line
// reads: state ppid pgrp session tty tpgid flags minflt cminflt majflt
// cmajflt utime stime — utime and stime at offsets 11 and 12. Too few
// fields or a non-numeric tick count -> nil.
func ParsePidStatCPUUsec(text string) *int64 {
	i := strings.LastIndexByte(text, ')')
	if i < 0 {
		return nil
	}
	fields := strings.Fields(text[i+1:])
	if len(fields) < 13 {
		return nil
	}
	utime, err1 := strconv.ParseInt(fields[11], 10, 64)
	stime, err2 := strconv.ParseInt(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return nil
	}
	usec := (utime + stime) * (1e6 / userHZ)
	return &usec
}

// ParsePidStatusMem parses /proc/<pid>/status and returns VmRSS (resident
// set) and VmHWM (its peak) in bytes. RSS rather than anything
// cache-inclusive on purpose: a per-process reading cannot attribute page
// cache the way memory.current does, and for "what your app uses" resident
// memory is the honest number it CAN give. Each field fails toward nil
// independently — the kernel prints these in kB always, so any other unit
// suffix means the line is being misread and nils that field rather than
// guessing a scale.
func ParsePidStatusMem(text string) (rss, hwm *int64) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		bytes := v * 1024
		switch fields[0] {
		case "VmRSS:":
			rss = &bytes
		case "VmHWM:":
			hwm = &bytes
		}
	}
	return rss, hwm
}

// ParsePidIO parses /proc/<pid>/io and returns read_bytes / write_bytes —
// actual block-device I/O, cumulative since process start, the same
// semantics as the cgroup io.stat counters. rchar/wchar are deliberately
// ignored: they count every read/write syscall including cache hits, a
// different (and much larger) number. Each field fails toward nil
// independently.
func ParsePidIO(text string) (rbytes, wbytes *int64) {
	for _, line := range strings.Split(text, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "read_bytes":
			rbytes = &v
		case "write_bytes":
			wbytes = &v
		}
	}
	return rbytes, wbytes
}
