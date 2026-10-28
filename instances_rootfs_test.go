package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRuntimeAndWorkersCells(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		r                apiInstanceRecord
		runtime, workers string
	}{
		{apiInstanceRecord{}, "binary", "-"},
		{apiInstanceRecord{Kind: "static"}, "-", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v2"}, "-", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no}, "rootfs", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &yes}, "rootfs, hibernates", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "running"}, {Name: "mailer", State: "running"}}}}, "rootfs", "2/2"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "restarting"}}}}, "rootfs", "0/1"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "a", State: "running"}, {Name: "b", State: "restarting", Restarts: 3}}}}, "rootfs", "1/2"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "crash-loop", Restarts: 9}, {Name: "mailer", State: "crash-loop", Restarts: 7}}}}, "rootfs", "0/2, mailer restarting"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "running"}, {Name: "mailer", State: "crash-loop", Restarts: 7}}}}, "rootfs", "1/2, mailer restarting"},
	} {
		if got := runtimeCell(tc.r); got != tc.runtime {
			t.Errorf("runtimeCell(%+v) = %q, want %q", tc.r, got, tc.runtime)
		}
		if got := workersCell(tc.r); got != tc.workers {
			t.Errorf("workersCell(%+v) = %q, want %q", tc.r, got, tc.workers)
		}
	}
}

func TestInstanceRuntimeLine(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		r    apiInstanceRecord
		want string
	}{
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no}, "rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request"},
		{apiInstanceRecord{Runtime: "rootfs-v1"}, "rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &yes}, "rootfs, hibernates when idle"},
		{apiInstanceRecord{}, ""},
		{apiInstanceRecord{Kind: "static"}, ""},
	} {
		if got := instanceRuntimeLine(tc.r); got != tc.want {
			t.Errorf("instanceRuntimeLine(%+v) = %q, want %q", tc.r, got, tc.want)
		}
	}
}

// The two columns are appended after SEED, so every column a script reads
// stays where it was; the cells are read through the table's own padding.
func TestInstancesListShowsRuntimeAndWorkers(t *testing.T) {
	no := false
	recs := []apiInstanceRecord{
		{Host: "shop.example.com", Channel: "edge", Health: "running", Runtime: "rootfs-v1", Hibernate: &no,
			Rollout: &apiRollout{Box: "pi-1", Installed: "r1", Workers: []apiWorker{{Name: "worker", State: "running"}}}},
		{Host: "bin.example.com", Channel: "edge", Health: "running"},
	}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if head := strings.Join(strings.Fields(lines[0]), "\t"); !strings.HasSuffix(head, "\tREASON\tSEED\tRUNTIME\tWORKERS") {
		t.Fatalf("heading = %q, want it to end SEED, RUNTIME, WORKERS", lines[0])
	}
	from, to := strings.Index(lines[0], "RUNTIME"), strings.Index(lines[0], "WORKERS")
	for _, c := range []struct{ host, runtime, workers string }{
		{"shop.example.com", "rootfs", "1/1"},
		{"bin.example.com", "binary", "-"},
	} {
		found := false
		for _, l := range lines[1:] {
			if !strings.HasPrefix(l, c.host+" ") {
				continue
			}
			found = true
			if got := strings.TrimSpace(l[from:to]); got != c.runtime {
				t.Errorf("%s RUNTIME = %q, want %q\n%s", c.host, got, c.runtime, buf.String())
			}
			if got := strings.TrimSpace(l[to:]); got != c.workers {
				t.Errorf("%s WORKERS = %q, want %q\n%s", c.host, got, c.workers, buf.String())
			}
		}
		if !found {
			t.Fatalf("no row for %s:\n%s", c.host, buf.String())
		}
	}
}
