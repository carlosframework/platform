//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type maintenanceRoundTrip func(*http.Request) (*http.Response, error)

func (f maintenanceRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func maintenanceVerbFixture(t *testing.T) (*applyFixture, groupMaintenancePermit, *groupMaintenanceCommand) {
	t.Helper()
	f, p := maintenanceFixture(t)
	cmd := &groupMaintenanceCommand{a: f.a, euid: func() int { return 0 }, root: filepath.Dir(f.a.maintenance().dir), edge: func(context.Context) (int, string, error) { return 123, "456", nil }, client: maintenanceHealthClient(maintenanceRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
	}))}
	return f, p, cmd
}
func runMaintenanceVerb(cmd *groupMaintenanceCommand, verb string, body []byte) ([]byte, error) {
	var out bytes.Buffer
	err := cmd.run(context.Background(), verb, bytes.NewReader(body), &out)
	return out.Bytes(), err
}
func TestGroupMaintenanceVerbsPermit(t *testing.T) {
	for _, bad := range []string{"valid", "v", "account", "region", "group", "iid", "boot", "digest", "transaction", "expired", "phase", "action", "old", "new", "oversize", "duplicate", "unknown", "null", "missing", "trailing", "used", "foreign-binary"} {
		t.Run(bad, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			path := filepath.Join(f.a.maintenance().dir, "permit.json")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch bad {
			case "v":
				p.V = 2
			case "account":
				p.Account = "other"
			case "region":
				p.Region = "other"
			case "group":
				p.Group = "other"
			case "iid":
				p.Instance = "other"
			case "boot":
				p.BootID = "other"
			case "digest":
				p.ConfigDigest = strings.Repeat("b", 64)
			case "transaction":
				p.Transaction = "../escape"
			case "expired":
				p.Expires = f.now.Unix()
			case "phase":
				p.Phase = "return"
			case "action":
				p.Action = "stop"
			case "old":
				p.OldSHA256 = "bad"
			case "new":
				p.NewSHA256 = "bad"
			case "used":
				if err := consumeGroupAction(f.a.maintenance().dir, "used-"+p.Transaction+"-"+p.Action, os.Geteuid()); err != nil {
					t.Fatal(err)
				}
			case "foreign-binary":
				p.OldSHA256 = strings.Repeat("b", 64)
			}
			b, _ := json.Marshal(p)
			switch bad {
			case "oversize":
				b = append(b, bytes.Repeat([]byte(" "), 4097)...)
			case "duplicate":
				b = append([]byte(`{"v":1,`), b[1:]...)
			case "unknown":
				b = append([]byte(`{"extra":1,`), b[1:]...)
			case "null":
				b = bytes.Replace(b, []byte(`"allow_rollback":false`), []byte(`"allow_rollback":null`), 1)
			case "missing":
				b = bytes.Replace(b, []byte(`,"allow_rollback":false`), nil, 1)
			case "trailing":
				b = append(b, []byte(` {}`)...)
			}
			_, err = runMaintenanceVerb(cmd, "permit", b)
			if bad == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				if err = f.a.requireGroupMaintenance("check"); err != nil {
					t.Fatal("guard refused installed permit", err)
				}
			} else {
				if err == nil {
					t.Fatal("accepted invalid permit")
				}
				got, e := os.ReadFile(path)
				if e != nil || !bytes.Equal(got, original) {
					t.Fatal("refusal changed permit", e)
				}
			}
		})
	}
}
func TestGroupMaintenanceVerbsRefusals(t *testing.T) {
	for _, verb := range []string{"permit", "revoke", "status"} {
		for _, bad := range []string{"fixed", "nonroot", "marker-mode", "marker-boot", "directory-mode", "directory-owner", "directory-symlink", "ancestor-symlink", "ancestor-mode"} {
			t.Run(verb+"/"+bad, func(t *testing.T) {
				f, p, cmd := maintenanceVerbFixture(t)
				switch bad {
				case "fixed":
					if err := os.Remove(filepath.Join(f.a.etcDir, "carlos/group.json")); err != nil {
						t.Fatal(err)
					}
				case "nonroot":
					cmd.euid = func() int { return 1001 }
				case "marker-mode":
					if err := os.Chmod(filepath.Join(f.a.etcDir, "carlos/group.json"), 0664); err != nil {
						t.Fatal(err)
					}
				case "marker-boot":
					f.a.maintenance().bootID = func() string { return "other" }
				case "directory-mode":
					if err := os.Chmod(f.a.maintenance().dir, 0755); err != nil {
						t.Fatal(err)
					}
				case "directory-owner":
					old := f.a.maintenance().read
					f.a.maintenance().read = func(path string, _ int, mode os.FileMode) ([]byte, error) { return old(path, os.Geteuid(), mode) }
					f.a.maintenance().owner = os.Geteuid() + 1
				case "directory-symlink":
					d := f.a.maintenance().dir
					if err := os.Rename(d, d+"-real"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(d+"-real", d); err != nil {
						t.Fatal(err)
					}
				case "ancestor-symlink":
					link := filepath.Join(cmd.root, "link")
					if err := os.Symlink(cmd.root, link); err != nil {
						t.Fatal(err)
					}
					f.a.maintenance().dir = filepath.Join(link, "maintenance")
				case "ancestor-mode":
					if err := os.Chmod(cmd.root, 0770); err != nil {
						t.Fatal(err)
					}
				}
				b, _ := json.Marshal(p)
				if _, err := runMaintenanceVerb(cmd, verb, b); err == nil {
					t.Fatal("unsafe command accepted")
				}
			})
		}
	}
}
func TestGroupMaintenanceVerbsAtomicReplace(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "existing"}[present], func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			path := filepath.Join(f.a.maintenance().dir, "permit.json")
			old, _ := os.ReadFile(path)
			if !present {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			p.Transaction = "tx-2"
			b, _ := json.Marshal(p)
			cmd.rename = func(int, string, int, string) error { return errors.New("crash before rename") }
			if _, err := runMaintenanceVerb(cmd, "permit", b); err == nil {
				t.Fatal("rename failure ignored")
			}
			got, err := os.ReadFile(path)
			if present && (err != nil || !bytes.Equal(got, old)) {
				t.Fatal("partial replacement", err)
			}
			if !present && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("partial creation", err)
			}
			entries, err := os.ReadDir(f.a.maintenance().dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != "permit.json" {
					t.Fatal("temp file left", e.Name())
				}
			}
		})
	}
}
func TestGroupMaintenanceVerbsCreateAndRevoke(t *testing.T) {
	f, p, cmd := maintenanceVerbFixture(t)
	d := f.a.maintenance().dir
	if err := os.RemoveAll(d); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
		t.Fatal(err)
	}
	if err := checkGroupMaintenanceDirectory(d, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	if err := f.a.requireGroupMaintenance("check"); err != nil {
		t.Fatal(err)
	}
	used := "used-" + p.Transaction + "-" + p.Action
	if err := consumeGroupAction(d, used, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(d, used)); err != nil {
		t.Fatal("lost replay marker", err)
	}
	if _, err := os.Stat(filepath.Join(d, "permit.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("permit not revoked", err)
	}
}
func TestGroupMaintenanceVerbsLock(t *testing.T) {
	for _, verb := range []string{"permit", "revoke", "status"} {
		t.Run(verb, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			if err := os.MkdirAll(f.a.rootDir(), 0755); err != nil {
				t.Fatal(err)
			}
			held, err := os.OpenFile(f.a.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			if err = flockExclusiveNonblock(held); err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(p)
			if _, err = runMaintenanceVerb(cmd, verb, b); err == nil {
				t.Fatal("command ran while apply held lock")
			}
		})
	}
}
func TestGroupMaintenanceVerbsStatus(t *testing.T) {
	for _, mode := range []string{"healthy", "unhealthy", "dial-error", "redirect", "process-change", "unknown-process", "used", "expired", "absent", "unknown-binary"} {
		t.Run(mode, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			calls := 0
			cmd.client = maintenanceHealthClient(maintenanceRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.String() != "http://127.0.0.1/.carlos/lb-health" {
					t.Fatal("nonlocal request", r.Method, r.URL)
				}
				if mode == "dial-error" {
					return nil, errors.New(strings.Repeat("dial failed", 2000))
				}
				code := 200
				if mode == "unhealthy" {
					code = 503
				}
				if mode == "redirect" {
					code = 302
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Location": []string{"https://example.com/"}}, Body: io.NopCloser(strings.NewReader("ignored"))}, nil
			}))
			if mode == "process-change" {
				n := 0
				cmd.edge = func(context.Context) (int, string, error) { n++; return 123, string(rune('0' + n)), nil }
			}
			if mode == "unknown-process" {
				cmd.edge = func(context.Context) (int, string, error) { return 0, "", errors.New("no process") }
			}
			if mode == "used" {
				if err := consumeGroupAction(f.a.maintenance().dir, "used-"+p.Transaction+"-"+p.Action, os.Geteuid()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "expired" {
				f.now = f.now.Add(2 * time.Hour)
			}
			if mode == "absent" {
				if err := os.RemoveAll(f.a.maintenance().dir); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unknown-binary" {
				if err := os.Remove(systemBinaryPath(f.a.optDir)); err != nil {
					t.Fatal(err)
				}
			}
			b, err := runMaintenanceVerb(cmd, "status", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > 8192 {
				t.Fatal("unbounded status", len(b))
			}
			var s groupMaintenanceStatus
			if err = json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			if s.V != 1 || s.Instance != p.Instance || s.BootID != p.BootID || s.BoxRef != groupReferenceOf(p.Account, p.Instance) {
				t.Fatal("wrong identity", string(b))
			}
			if calls != 1 {
				t.Fatal("request count", calls)
			}
			want := "healthy"
			switch mode {
			case "unhealthy", "redirect":
				want = "unhealthy"
			case "dial-error", "process-change", "unknown-process":
				want = "unknown"
			}
			if s.Health.State != want {
				t.Fatal("health", string(b))
			}
			if mode == "used" && (s.Permit.Consumed == nil || !*s.Permit.Consumed) {
				t.Fatal("consumption missing", string(b))
			}
			if mode == "expired" && (s.Permit.Expires == nil || *s.Permit.Expires != p.Expires) {
				t.Fatal("expired permit hidden", string(b))
			}
			if mode == "absent" && s.Permit.State != "absent" {
				t.Fatal("absence", string(b))
			}
			if mode == "unknown-binary" && s.BinarySHA256 != nil {
				t.Fatal("invented digest", string(b))
			}
			if mode == "healthy" && (s.Edge.PID == nil || *s.Edge.PID != 123 || s.Edge.StartTime == nil || *s.Edge.StartTime != "456" || s.BinarySHA256 == nil || *s.BinarySHA256 != p.OldSHA256) {
				t.Fatal("missing local evidence", string(b))
			}
		})
	}
}

func TestGroupMaintenanceVerbsStatusLockScope(t *testing.T) {
	f, _, cmd := maintenanceVerbFixture(t)
	if err := os.MkdirAll(f.a.rootDir(), 0755); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(f.a.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	checkLock := func(wantHeld bool) {
		t.Helper()
		other, err := os.OpenFile(f.a.lockPath(), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		if err = flockExclusiveNonblock(other); (err != nil) != wantHeld {
			t.Fatalf("apply lock held = %v, want %v", err != nil, wantHeld)
		}
	}
	read := f.a.maintenance().read
	markerReads, permitReads, probes := 0, 0, 0
	f.a.maintenance().read = func(path string, owner int, mode os.FileMode) ([]byte, error) {
		switch filepath.Base(path) {
		case "group.json":
			markerReads++
			if markerReads > 1 {
				checkLock(true)
			}
		case "permit.json":
			permitReads++
			checkLock(true)
		}
		return read(path, owner, mode)
	}
	cmd.edge = func(context.Context) (int, string, error) {
		checkLock(false)
		probes++
		return 123, "456", nil
	}
	cmd.client = maintenanceHealthClient(maintenanceRoundTrip(func(r *http.Request) (*http.Response, error) {
		checkLock(false)
		probes++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
	}))
	if _, err := runMaintenanceVerb(cmd, "status", nil); err != nil {
		t.Fatal(err)
	}
	if markerReads < 2 || permitReads != 1 || probes != 3 {
		t.Fatalf("reads/probes = %d/%d/%d", markerReads, permitReads, probes)
	}
}

func TestGroupMaintenanceVerbsStatusNoCreate(t *testing.T) {
	for _, missing := range []string{"root", "lock"} {
		t.Run(missing, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			if err := os.RemoveAll(f.a.rootDir()); err != nil {
				t.Fatal(err)
			}
			path := f.a.rootDir()
			if missing == "lock" {
				if err := os.MkdirAll(path, 0755); err != nil {
					t.Fatal(err)
				}
				path = f.a.lockPath()
			}
			b, err := runMaintenanceVerb(cmd, "status", nil)
			if err != nil {
				t.Fatal(err)
			}
			var s groupMaintenanceStatus
			if err = json.Unmarshal(b, &s); err != nil || s.Instance != p.Instance || s.Permit.State != "present" {
				t.Fatalf("status without lock: %s, %v", b, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("status created %s: %v", missing, err)
			}
		})
	}
}

func TestGroupMaintenanceVerbsStatusPermit(t *testing.T) {
	for _, mode := range []string{"valid", "expired", "wrong-iid", "wrong-phase", "foreign-binary", "new-binary", "unreadable", "malformed", "absent-directory", "revoked", "used", "rollback-unused", "rollback-used", "both-used", "rollback-action"} {
		t.Run(mode, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			wantState, wantAccepted := "present", "true"
			wantUsed, wantRollback := "false", "null"
			switch mode {
			case "expired":
				p.Expires = f.now.Unix()
				wantAccepted = "false"
			case "wrong-iid":
				p.Instance = "other"
				wantAccepted = "false"
			case "wrong-phase":
				p.Phase = "return"
				wantAccepted = "false"
			case "foreign-binary":
				p.OldSHA256 = strings.Repeat("b", 64)
				wantAccepted = "false"
			case "new-binary":
				p.OldSHA256, p.NewSHA256 = p.NewSHA256, p.OldSHA256
			case "rollback-unused", "rollback-used", "both-used", "rollback-action":
				p.AllowRollback = true
				wantRollback = "false"
				if mode == "rollback-action" {
					p.Action = "rollback"
				}
			}
			writeMaintenancePermit(t, f, p)
			path := filepath.Join(f.a.maintenance().dir, "permit.json")
			switch mode {
			case "unreadable":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
				wantState, wantAccepted, wantUsed = "unknown", "null", "null"
			case "malformed":
				if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
				wantState, wantAccepted, wantUsed = "unknown", "false", "null"
			case "absent-directory":
				if err := os.RemoveAll(f.a.maintenance().dir); err != nil {
					t.Fatal(err)
				}
				wantState, wantAccepted, wantUsed = "absent", "null", "null"
			case "revoked":
				if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(f.a.maintenance().dir); err != nil {
					t.Fatal(err)
				}
				wantState, wantAccepted, wantUsed = "absent", "null", "null"
			}
			if mode == "used" || mode == "both-used" || mode == "rollback-action" {
				if err := consumeGroupAction(f.a.maintenance().dir, "used-"+p.Transaction+"-"+p.Action, os.Geteuid()); err != nil {
					t.Fatal(err)
				}
				wantUsed = "true"
			}
			if mode == "rollback-used" || mode == "both-used" {
				if err := consumeGroupAction(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback", os.Geteuid()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "rollback-used" || mode == "both-used" || mode == "rollback-action" {
				wantRollback = "true"
			}
			b, err := runMaintenanceVerb(cmd, "status", nil)
			if err != nil {
				t.Fatal(err)
			}
			var s struct {
				V      int                        `json:"v"`
				Permit map[string]json.RawMessage `json:"permit"`
			}
			if err = json.Unmarshal(b, &s); err != nil || s.V != 1 {
				t.Fatalf("status: %s, %v", b, err)
			}
			for key, want := range map[string]string{"state": `"` + wantState + `"`, "accepted": wantAccepted, "consumed": wantUsed, "rollback_consumed": wantRollback} {
				if got := string(s.Permit[key]); got != want {
					t.Errorf("permit.%s = %s, want %s", key, got, want)
				}
			}
		})
	}
}

func TestGroupMaintenanceVerbsProcStart(t *testing.T) {
	fields := []string{"S"}
	for i := 0; i < 18; i++ {
		fields = append(fields, "0")
	}
	fields = append(fields, "456")
	good := []byte("123 (edge (worker) name) " + strings.Join(fields, " "))
	if got, err := maintenanceProcStart(good, 123); err != nil || got != "456" {
		t.Fatal(got, err)
	}
	for _, bad := range [][]byte{[]byte("123 (short) S"), bytes.Replace(good, []byte("123 ("), []byte("124 ("), 1), bytes.Replace(good, []byte(") S "), []byte(") Z "), 1), append(good, bytes.Repeat([]byte(" "), 4097)...), bytes.Replace(good, []byte("456"), []byte("not-a-time"), 1)} {
		if _, err := maintenanceProcStart(bad, 123); err == nil {
			t.Fatal("accepted invalid process stat")
		}
	}
}
func TestGroupMaintenanceVerbsHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"help"}, {"-h"}, nil, {"stop"}, {"permit", "extra"}} {
		var out, stderr bytes.Buffer
		code := RunGroupMaintenance(args, strings.NewReader(""), &out, &stderr)
		want := 2
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
			want = 0
		}
		if code != want || !strings.Contains(out.String()+stderr.String(), "Exit codes:") {
			t.Fatal(args, code, out.String(), stderr.String())
		}
	}
	if os.Geteuid() != 0 {
		var out, stderr bytes.Buffer
		if code := RunGroupMaintenance([]string{"status"}, strings.NewReader(""), &out, &stderr); code != 1 || out.Len() != 0 || stderr.String() != "group-maintenance: root required\n" {
			t.Fatal(code, out.String(), stderr.String())
		}
	}
	client := maintenanceHealthClient(nil)
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || client.Timeout != time.Second || !tr.DisableKeepAlives {
		t.Fatal("unsafe local client")
	}
}
func TestGroupMaintenanceVerbsPermitLeafLinks(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			f, p, cmd := maintenanceVerbFixture(t)
			path := filepath.Join(f.a.maintenance().dir, "permit.json")
			target := filepath.Join(f.a.maintenance().dir, "unrelated")
			old, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" {
				err = os.Symlink(target, path)
			} else {
				err = os.Link(target, path)
			}
			if err != nil {
				t.Fatal(err)
			}
			p.Transaction = "tx-2"
			b, _ := json.Marshal(p)
			if _, err = runMaintenanceVerb(cmd, "permit", b); err != nil {
				t.Fatal(err)
			}
			if err = f.a.requireGroupMaintenance("check"); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(got, old) {
				t.Fatal("replacement touched unrelated inode", err)
			}
		})
	}
}
