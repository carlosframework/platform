//go:build linux || darwin

package grouproll

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// seed is CLIHarness.seed: a roll transaction with its validated row.
func (h *harness) seed(validated bool) string {
	h.t.Helper()
	tx := "argv-test"
	h.withLock(func() {
		j, err := h.state.Create(Header{Transaction: tx, IID: fakeIID, New: newSHA, AttendedBy: "argv operator"})
		if err != nil {
			h.t.Fatal(err)
		}
		defer j.Close()
		if validated {
			s := h.f.boxes[fakeIID]
			identity := map[string]any{}
			for _, k := range []string{"iid", "boot_id", "account", "region", "group", "config_digest", "box_ref"} {
				identity[k] = s[k]
			}
			if _, err := j.Add("validated", map[string]any{"old": oldSHA, "new": newSHA, "n": 2,
				"members": []any{fakeIID, fakePeer}, "template": copyArgs(fakeTemplate),
				"original_process": h.f.edge(fakeIID)["identity"], "identity": identity}); err != nil {
				h.t.Fatal(err)
			}
		}
	})
	return tx
}

func snapshotFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// test_status and test_status_is_lock_free_and_read_only: status reads
// the saved transaction while another operator holds the lock, prints one
// JSON object and changes no file.
func TestStatusLockFreeAndReadOnly(t *testing.T) {
	h := newHarness(t, 2)
	tx := h.seed(true)
	before := snapshotFiles(t, h.state.Directory())
	var out bytes.Buffer
	h.withLock(func() {
		if err := Status(h.root, h.c, tx, &out); err != nil {
			t.Fatal(err)
		}
	})
	if len(h.f.calls) != 0 {
		t.Fatalf("calls = %v", h.f.ops())
	}
	if after := snapshotFiles(t, h.state.Directory()); !reflect.DeepEqual(before, after) {
		t.Fatal("status changed the state directory")
	}
	line := out.String()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("status printed %q, want one line", line)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatal(err)
	}
	if got["transaction"] != tx || got["iid"] != fakeIID || got["new_sha256"] != newSHA || got["old_sha256"] != oldSHA {
		t.Fatalf("status = %v", got)
	}
	// json.dumps(sort_keys=True): ", " and ": " separators, ASCII only.
	if !strings.HasPrefix(line, `{"done": null, "iid": "`+fakeIID+`", "journal": "`) {
		t.Fatalf("status is not Python's json.dumps layout: %s", line)
	}
}

func TestSavedStatus(t *testing.T) {
	h := newHarness(t, 2)
	tx := h.seed(false)
	j, err := h.state.Load(tx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	got := SavedStatus(j)
	want := map[string]any{
		"transaction": tx, "iid": fakeIID, "old_sha256": nil, "new_sha256": newSHA, "phase": "preflight",
		"done": nil, "last_observed_at": nil, "last_observed_group": nil, "sessions": 0,
		"last_event": j.Rows()[0], "journal": j.Path(),
	}
	if !sameValue(got, want) {
		t.Fatalf("status = %v\nwant %v", got, want)
	}

	// A transaction with phases, a snapshot and sessions.
	h.withLock(func() {
		w, err := h.state.Load(tx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		for _, r := range []struct {
			kind string
			f    map[string]any
		}{
			{"validated", map[string]any{"old": oldSHA, "new": newSHA}},
			{"snapshot", map[string]any{"at_ms": int64(1800000000000), "group": map[string]any{"name": "g"}}},
			{"intent", map[string]any{"op": "session", "session": 1}},
			{"intent", map[string]any{"op": "group", "session": nil}},
			{"intent", map[string]any{"op": "session", "session": 2}},
			{"phase", map[string]any{"phase": "standby"}},
			{"done", map[string]any{"outcome": "returned"}},
		} {
			if _, err := w.Add(r.kind, r.f); err != nil {
				t.Fatal(err)
			}
		}
	})
	j2, err := h.state.Load(tx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer j2.Close()
	got = SavedStatus(j2)
	rows := j2.Rows()
	for k, v := range map[string]any{"old_sha256": oldSHA, "phase": "standby", "sessions": 2,
		"last_observed_at": int64(1800000000000), "last_observed_group": map[string]any{"name": "g"},
		"done": rows[len(rows)-1], "last_event": rows[len(rows)-1]} {
		if !sameValue(got[k], v) {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestStatusRefusals(t *testing.T) {
	h := newHarness(t, 2)
	if err := Status(h.root, h.c, "absent", new(bytes.Buffer)); refusalKey(err) != "record" {
		t.Fatalf("absent = %v", err)
	}
	if err := Status(h.root, h.c, "-bad id", new(bytes.Buffer)); refusalKey(err) != "record" {
		t.Fatalf("bad id = %v", err)
	}
	tx := h.seed(true)
	other := h.c
	other.Bucket = "other-bucket"
	if err := Status(h.root, other, tx, new(bytes.Buffer)); refusalKey(err) == "" {
		t.Fatalf("other config = %v", err)
	}
}
