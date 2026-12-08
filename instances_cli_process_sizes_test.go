package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// `carlos instances list`'s PROCESS-SIZES and PROCESS-IN-FORCE columns
// (#1743, plan 2026-12-07 Task 16; spec §6.7): appended after WORKERS, and
// only when a listed record has a process size.

// pzListCells is each row's cells, by host, read through the table's
// padding from the heading's column starts.
func pzListCells(t *testing.T, out string) (head []string, rows map[string]map[string]string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	head = strings.Fields(lines[0])
	starts := make([]int, len(head))
	for i, h := range head {
		starts[i] = strings.Index(lines[0], h)
	}
	rows = map[string]map[string]string{}
	for _, l := range lines[1:] {
		cells := map[string]string{}
		for i, h := range head {
			end := len(l)
			if i+1 < len(starts) && starts[i+1] < end {
				end = starts[i+1]
			}
			if starts[i] < len(l) {
				cells[h] = strings.TrimSpace(l[starts[i]:end])
			}
		}
		rows[cells["HOST"]] = cells
	}
	return head, rows
}

func TestInstancesListProcessSizes(t *testing.T) {
	var recs []apiInstanceRecord
	body := `[
	 {"host":"shop-a.example.com","channel":"edge","health":"running","runtime":"rootfs-v1",
	  "rollout":{"box":"box-a","installed":"r1","workers":[{"name":"sidekiq","state":"running"},{"name":"mail-jobs","state":"running"}]},
	  "process_sizes":{"sidekiq":"12g"},"process_in_force":"sidekiq:12g"},
	 {"host":"shop-b.example.com","channel":"edge","health":"running","runtime":"rootfs-v1",
	  "rollout":{"box":"box-b","installed":"r1","workers":[{"name":"sidekiq","state":"running"},{"name":"mail-jobs","state":"running"}]},
	  "process_sizes":{"sidekiq":"12g","mail-jobs":"8g"},"process_in_force":"mail-jobs:shared sidekiq:8g>12g"},
	 {"host":"shop-c.example.com","channel":"edge","health":"asleep","runtime":"rootfs-v1",
	  "process_sizes":{"sidekiq":"12g"}},
	 {"host":"shop-s.example.com","channel":"edge","health":"running","kind":"static"}]`
	if err := json.Unmarshal([]byte(body), &recs); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	head, rows := pzListCells(t, buf.String())
	if got := strings.Join(head[len(head)-3:], " "); got != "WORKERS PROCESS-SIZES PROCESS-IN-FORCE" {
		t.Fatalf("heading ends %q:\n%s", got, buf.String())
	}
	for _, c := range []struct{ host, workers, sizes, inForce string }{
		{"shop-a.example.com", "2/2", "sidekiq:12g", "sidekiq:12g"},
		{"shop-b.example.com", "2/2", "mail-jobs:8g,sidekiq:12g", "mail-jobs:shared,sidekiq:8g>12g"},
		{"shop-c.example.com", "-", "sidekiq:12g", "-"},
		{"shop-s.example.com", "-", "-", "-"},
	} {
		r := rows[c.host]
		if r == nil {
			t.Fatalf("no row for %s:\n%s", c.host, buf.String())
		}
		if r["WORKERS"] != c.workers || r["PROCESS-SIZES"] != c.sizes || r["PROCESS-IN-FORCE"] != c.inForce {
			t.Errorf("%s: WORKERS %q, PROCESS-SIZES %q, PROCESS-IN-FORCE %q; want %q, %q, %q\n%s",
				c.host, r["WORKERS"], r["PROCESS-SIZES"], r["PROCESS-IN-FORCE"], c.workers, c.sizes, c.inForce, buf.String())
		}
	}

	// No listed record has a process size: today's table, byte for byte.
	plain := []apiInstanceRecord{recs[3], {Host: "bin.example.com", Channel: "edge", Health: "running", ProcessInForce: "sidekiq:shared"}}
	var got, want bytes.Buffer
	printInstancesList(&got, plain)
	printInstancesListBefore(&want, plain)
	if got.String() != want.String() {
		t.Fatalf("an unsized list changed:\n%s\nwant\n%s", got.String(), want.String())
	}
}

// printInstancesListBefore is printInstancesList as it was before process
// sizes: the golden for a list with none.
func printInstancesListBefore(out *bytes.Buffer, recs []apiInstanceRecord) {
	w := newTable(out)
	w.Write([]byte(instancesListHeader + "\t" + "SEED" + "\t" + instancesColRuntime + "\t" + instancesColWorkers + "\n"))
	for _, r := range recs {
		rowHealth := r.Health
		if rowHealth == "" {
			rowHealth = "—"
		}
		reason := reasonCell(r)
		if er := egressReason(r.Egress); er != "" {
			if reason != "" {
				reason += "; "
			}
			reason += er
		}
		cells := []string{r.shown(), instanceRegionCell(r), r.Channel, r.Pool, installedCell(r), servingCell(r), rowHealth,
			upstreamsCell(r.Upstreams), humanBytes(r.DBBytes), egressCell(r.Egress), r.CreatedAt, r.CreatedBy, reason,
			seedCell(r), runtimeCell(r), workersCell(r)}
		w.Write([]byte(strings.Join(cells, "\t") + "\n"))
	}
	w.Flush()
	printCopiesTable(out, recs)
}
