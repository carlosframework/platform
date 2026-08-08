package metrics

import "testing"

func TestParsePidStatCPUUsec(t *testing.T) {
	// pid (comm) state ppid pgrp session tty tpgid flags minflt cminflt
	// majflt cmajflt utime stime ... — utime=250 stime=150 ticks at USER_HZ
	// 100 is 4.0 CPU-seconds = 4_000_000 usec.
	line := "1234 (lpay) S 1 1234 1234 0 -1 4194560 900 0 0 0 250 150 0 0 20 0 8 0 12345 1000000 500 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0"
	v := ParsePidStatCPUUsec(line)
	if v == nil || *v != 4_000_000 {
		t.Fatalf("got %v, want 4000000", v)
	}

	// comm may contain spaces AND parens; everything before the LAST ')' is
	// name, so the field offsets must be taken from there.
	tricky := "1234 (my app) (v2)) R 1 1234 1234 0 -1 4194560 900 0 0 0 100 100 0 0 20 0 8 0 12345 1000000 500 0 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0"
	v = ParsePidStatCPUUsec(tricky)
	if v == nil || *v != 2_000_000 {
		t.Fatalf("paren-comm: got %v, want 2000000", v)
	}

	for _, bad := range []string{
		"",
		"no parens at all",
		"1234 (lpay) S 1 2", // too few fields after comm
		"1234 (lpay) S 1 2 3 4 5 6 7 8 9 10 x 150 0", // non-numeric utime
	} {
		if ParsePidStatCPUUsec(bad) != nil {
			t.Fatalf("garbage %q must be nil", bad)
		}
	}
}

func TestParsePidStatusMem(t *testing.T) {
	text := "Name:\tlpay\nVmPeak:\t  20000 kB\nVmHWM:\t   9000 kB\nVmRSS:\t   8192 kB\nThreads:\t8\n"
	rss, hwm := ParsePidStatusMem(text)
	if rss == nil || *rss != 8192*1024 {
		t.Fatalf("rss: got %v, want %d", rss, 8192*1024)
	}
	if hwm == nil || *hwm != 9000*1024 {
		t.Fatalf("hwm: got %v, want %d", hwm, 9000*1024)
	}

	// Each field fails toward nil independently: a kernel thread has no VmRSS
	// line at all, and a garbled VmHWM must not take VmRSS down with it.
	rss, hwm = ParsePidStatusMem("Name:\tx\nVmRSS:\t 100 kB\nVmHWM:\tgarbage kB\n")
	if rss == nil || *rss != 100*1024 || hwm != nil {
		t.Fatalf("independent fields: got rss=%v hwm=%v", rss, hwm)
	}

	rss, hwm = ParsePidStatusMem("")
	if rss != nil || hwm != nil {
		t.Fatal("empty must be both-nil")
	}

	// A VmRSS value not in kB (the kernel never emits another unit, so an
	// unexpected one means we're misreading) must be nil, not a wrong scale.
	rss, _ = ParsePidStatusMem("VmRSS:\t 100 mB\n")
	if rss != nil {
		t.Fatal("non-kB unit must be nil")
	}
}

func TestParsePidIO(t *testing.T) {
	text := "rchar: 999\nwchar: 888\nsyscr: 10\nsyscw: 20\nread_bytes: 4096\nwrite_bytes: 8192\ncancelled_write_bytes: 0\n"
	r, w := ParsePidIO(text)
	if r == nil || *r != 4096 || w == nil || *w != 8192 {
		t.Fatalf("got r=%v w=%v, want 4096/8192", r, w)
	}

	// Independent nils: rchar/wchar (which count ALL io including cached)
	// must never stand in for the missing block-io counters.
	r, w = ParsePidIO("rchar: 999\nread_bytes: 4096\n")
	if r == nil || *r != 4096 || w != nil {
		t.Fatalf("independent fields: got r=%v w=%v", r, w)
	}

	r, w = ParsePidIO("")
	if r != nil || w != nil {
		t.Fatal("empty must be both-nil")
	}
}
