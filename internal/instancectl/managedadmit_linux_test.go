//go:build linux

package instancectl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/roottest"
)

// managedServer is a root door wired to a fake managed root, with a
// systemctl that counts every call.
func managedServer(t *testing.T, m *roottest.ManagedRoot) (*Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	s := &Server{
		ManagedAdmit:     m.Commit,
		ManagedAdmission: m.Admission,
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			calls.Add(1)
			return "", nil
		},
		Logf: t.Logf,
	}
	return s, &calls
}

func doRequest(h http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)))
	return w
}

func admissionState(t *testing.T, h http.Handler) ManagedAdmissionState {
	t.Helper()
	w := doRequest(h, http.MethodGet, ManagedAdmissionPath, nil)
	var st ManagedAdmissionState
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatalf("GET %s: %d %s", ManagedAdmissionPath, w.Code, w.Body)
	}
	return st
}

func dirEntries(t *testing.T, m *roottest.ManagedRoot) int {
	t.Helper()
	e, err := os.ReadDir(m.Path(managedboot.RootAdmissionDir))
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

// gatedStarts are every workload start route, with a plausible query.
var gatedStarts = []string{"/start?host=shop.example.com", "/start?host=shop.example.com&gen=1", "/start?host=shop.example.com&role=rootfs",
	"/seed?host=shop.example.com", "/cmd?host=shop.example.com", "/tty?host=shop.example.com", "/parent?host=shop.example.com",
	"/demo-build", "/demo-snapshot"}

func TestManagedRootAdmitVerify(t *testing.T) {
	sign := func(priv ed25519.PrivateKey, rec any, extra map[string]any) []byte {
		p, _ := json.Marshal(rec)
		b64 := base64.StdEncoding.EncodeToString(p)
		w := map[string]any{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}
		for k, v := range extra {
			w[k] = v
		}
		out, _ := json.Marshal(w)
		return out
	}
	t.Run("refused objects write nothing", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		s, _ := managedServer(t, m)
		h := s.Handler()
		_, foreign, _ := ed25519.GenerateKey(nil)
		other := func(f func(r *managedboot.ReadyRecord)) []byte {
			r := m.Ready
			f(&r)
			return sign(m.Key, r, nil)
		}
		valid := m.Wire(t)
		refused := map[string][]byte{
			"unsigned":     []byte(`{"fleet":"shop","label":"box-1"}`),
			"wrong key":    sign(foreign, m.Ready, nil),
			"scoped grant": sign(m.Key, m.Ready, map[string]any{"grant": map[string]string{"pub": "x", "sig": "y"}}),
			"other kind":   other(func(r *managedboot.ReadyRecord) { r.Kind = "channel-pointer" }),
			"other fleet":  other(func(r *managedboot.ReadyRecord) { r.Fleet = "other" }),
			"other label":  other(func(r *managedboot.ReadyRecord) { r.Label = "box-2" }),
			"other op":     other(func(r *managedboot.ReadyRecord) { r.Op = strings.Repeat("e", 32) }),
			"trailing":     append(append([]byte(nil), valid...), []byte(`{"x":1}`)...),
			"oversize":     append(append([]byte(nil), valid...), bytes.Repeat([]byte(" "), 5000)...),
		}
		for name, body := range refused {
			w := doRequest(h, http.MethodPost, ManagedAdmitPath, body)
			if w.Code/100 != 4 {
				t.Errorf("%s: %d", name, w.Code)
			}
			if n := dirEntries(t, m); n != 0 {
				t.Fatalf("%s: wrote %d files", name, n)
			}
		}
		if st := admissionState(t, h); !st.Managed || st.Admitted {
			t.Fatalf("after refusals: %+v", st)
		}
	})
	t.Run("valid, replay, and the start gate", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		s, calls := managedServer(t, m)
		h := s.Handler()
		for _, p := range gatedStarts {
			w := doRequest(h, http.MethodPost, p, nil)
			if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != managedJoiningText {
				t.Errorf("joining POST %s: %d %q", p, w.Code, w.Body)
			}
		}
		if calls.Load() != 0 {
			t.Fatalf("a refused start reached systemctl %d times", calls.Load())
		}
		for _, p := range []string{"POST /stop?host=shop.example.com", "POST /sweep", "GET /ready", "GET /size?host=shop.example.com", "POST /reset?host=shop.example.com"} {
			method, path, _ := strings.Cut(p, " ")
			if w := doRequest(h, method, path, nil); w.Code == http.StatusConflict && strings.Contains(w.Body.String(), managedJoiningText) {
				t.Errorf("maintenance %s refused while joining", p)
			}
		}
		wire := m.Wire(t)
		if w := doRequest(h, http.MethodPost, ManagedAdmitPath, wire); w.Code != 200 {
			t.Fatalf("valid: %d %s", w.Code, w.Body)
		}
		for _, p := range []string{managedboot.AdmissionPath, managedboot.AdmittedMarker} {
			if _, err := os.Lstat(m.Path(p)); err != nil {
				t.Fatal(err)
			}
		}
		if st := admissionState(t, h); !st.Managed || !st.Admitted {
			t.Fatalf("after admit: %+v", st)
		}
		before, _ := os.Stat(m.Path(managedboot.AdmissionPath))
		if w := doRequest(h, http.MethodPost, ManagedAdmitPath, wire); w.Code != 200 {
			t.Fatalf("replay: %d %s", w.Code, w.Body)
		}
		after, _ := os.Stat(m.Path(managedboot.AdmissionPath))
		if !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
			t.Fatal("replay rewrote the record")
		}
		for _, p := range gatedStarts {
			if w := doRequest(h, http.MethodPost, p, nil); strings.Contains(w.Body.String(), managedJoiningText) {
				t.Errorf("admitted POST %s still refused", p)
			}
		}
	})
	t.Run("crash after the record, before the marker", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		s, _ := managedServer(t, m)
		h := s.Handler()
		if err := os.WriteFile(m.Path(managedboot.AdmissionPath), m.Wire(t), 0o600); err != nil {
			t.Fatal(err)
		}
		if st := admissionState(t, h); st.Admitted {
			t.Fatal("record without marker admitted")
		}
		if w := doRequest(h, http.MethodPost, ManagedAdmitPath, m.Wire(t)); w.Code != 200 {
			t.Fatalf("replay: %d %s", w.Code, w.Body)
		}
		if _, err := os.Lstat(m.Path(managedboot.AdmittedMarker)); err != nil {
			t.Fatal("replay did not complete the marker")
		}
	})
	t.Run("identity tampered", func(t *testing.T) {
		for name, tamper := range map[string]func(m *roottest.ManagedRoot){
			"group-writable parent": func(m *roottest.ManagedRoot) { _ = os.Chmod(m.Path("etc/carlos"), 0o775) },
			"world-writable file":   func(m *roottest.ManagedRoot) { _ = os.Chmod(m.Path(managedboot.IdentityPath), 0o666) },
		} {
			m := roottest.NewManagedRoot(t)
			tamper(m)
			s, _ := managedServer(t, m)
			h := s.Handler()
			if w := doRequest(h, http.MethodPost, ManagedAdmitPath, m.Wire(t)); w.Code != http.StatusForbidden {
				t.Errorf("%s: %d", name, w.Code)
			}
			if dirEntries(t, m) != 0 {
				t.Errorf("%s: wrote files", name)
			}
			if w := doRequest(h, http.MethodPost, "/start?host=shop.example.com", nil); w.Code != http.StatusConflict {
				t.Errorf("%s: start not refused: %d", name, w.Code)
			}
		}
	})
	t.Run("byo", func(t *testing.T) {
		root := t.TempDir()
		owner := managedboot.RootOwner{UID: os.Getuid(), GID: os.Getgid()}
		s := &Server{ManagedAdmission: func() (bool, bool, error) { return managedboot.RootAdmissionAs(root, owner) },
			ManagedAdmit: func(w []byte) error { return managedboot.CommitAdmissionAs(root, w, owner) }}
		h := s.Handler()
		if st := admissionState(t, h); st.Managed || !st.Admitted {
			t.Fatalf("byo: %+v", st)
		}
		if w := doRequest(h, http.MethodPost, "/start?host=shop.example.com", nil); strings.Contains(w.Body.String(), managedJoiningText) {
			t.Fatal("byo start refused")
		}
		if w := doRequest(h, http.MethodPost, ManagedAdmitPath, []byte(`{}`)); w.Code != http.StatusForbidden {
			t.Fatalf("byo admit: %d", w.Code)
		}
	})
	t.Run("client", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		s, _ := managedServer(t, m)
		srv := httptest.NewServer(s.Handler())
		defer srv.Close()
		c := &Client{Path: "control.sock", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if managed, admitted, err := c.ManagedAdmission(ctx); err != nil || !managed || admitted {
			t.Fatalf("joining: %v %v %v", managed, admitted, err)
		}
		if err := c.ManagedAdmit(ctx, []byte(`{}`)); err == nil {
			t.Fatal("client reported a refused admit as success")
		}
		if err := c.ManagedAdmit(ctx, m.Wire(t)); err != nil {
			t.Fatal(err)
		}
		if managed, admitted, err := c.ManagedAdmission(ctx); err != nil || !managed || !admitted {
			t.Fatalf("admitted: %v %v %v", managed, admitted, err)
		}
	})
	t.Run("nothing removes or truncates the marker", func(t *testing.T) {
		admissionWitness(t)
	})
}

// admissionWitness greps the module's non-test Go: no line that names the
// marker or the root admission directory removes or truncates anything, and
// only managedboot itself and the roottest fixture call the owner-taking variants.
func admissionWitness(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`AdmittedMarker|RootAdmissionDir|AdmissionPath|carlos-managed-root|HeldMarker|HoldPath`)
	destroy := regexp.MustCompile(`Remove|Truncate|Unlink|Rename|O_TRUNC|rm -`)
	variants := regexp.MustCompile(`CommitAdmissionAs|RootAdmissionAs|LoadIdentityAs|CommitHoldAs|RootHoldAs|CheckHoldAs|RootHeldMarkerAs`)
	seen := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		rel, _ := filepath.Rel(root, p)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if names.MatchString(line) {
				seen++
				if destroy.MatchString(line) {
					t.Errorf("%s:%d removes or truncates admission state: %s", rel, n, strings.TrimSpace(line))
				}
			}
			if variants.MatchString(line) && filepath.Dir(rel) != filepath.Join("internal", "managedboot") && !strings.HasPrefix(rel, filepath.Join("internal", "managedboot", "roottest")+string(filepath.Separator)) {
				t.Errorf("%s:%d calls an owner-taking admission variant outside managedboot: %s", rel, n, strings.TrimSpace(line))
			}
		}
		return sc.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("the witness found no reference to the admission paths: wrong root?")
	}
}

// TestManagedRootAdmitIOError (Fable R1 P3-6): a commit that fails on I/O,
// not on its merits, answers 5xx; a refusal answers 403.
func TestManagedRootAdmitIOError(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"io":      {errors.New("write admission.json: no space left on device"), http.StatusInternalServerError},
		"refused": {fmt.Errorf("%w: signature", managedboot.ErrAdmissionRefused), http.StatusForbidden},
	} {
		s := &Server{ManagedAdmit: func([]byte) error { return tc.err }, ManagedAdmission: func() (bool, bool, error) { return true, false, nil }}
		if w := doRequest(s.Handler(), http.MethodPost, ManagedAdmitPath, []byte(`{}`)); w.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.want)
		}
	}
	m := roottest.NewManagedRoot(t)
	if err := m.Commit([]byte(`{}`)); !errors.Is(err, managedboot.ErrAdmissionRefused) {
		t.Fatalf("an unsigned object is not a refusal: %v", err)
	}
}

// holdHooks are fake ManagedHold / ManagedHeld hooks with what they saw.
type holdHooks struct {
	wires     [][]byte
	commitErr error
	commitID  string
	heldID    string
	held      bool
	heldErr   error
	states    int
	markers   int
}

func (h *holdHooks) hold(w []byte) (string, error) {
	h.wires = append(h.wires, append([]byte(nil), w...))
	return h.commitID, h.commitErr
}

func (h *holdHooks) state() (string, bool, error) { h.states++; return h.heldID, h.held, h.heldErr }

func (h *holdHooks) marker() (bool, error) { h.markers++; return h.held, h.heldErr }

// managedHoldState is GET ManagedAdmissionPath asking for root's hold, as
// ManagedHoldState asks.
func managedHoldState(t *testing.T, h http.Handler) ManagedAdmissionState {
	t.Helper()
	w := doRequest(h, http.MethodGet, ManagedAdmissionPath+"?"+managedHoldQuery+"=1", nil)
	var st ManagedAdmissionState
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatalf("GET %s?hold=1: %d %s", ManagedAdmissionPath, w.Code, w.Body)
	}
	return st
}

// holdDoorID is the hold id the hold door tests' fake commit returns.
var holdDoorID = strings.Repeat("c", 64)

// newHoldDoor is an admitted fake managed root's door with fake hold
// hooks, a counting systemctl and its log lines.
func newHoldDoor(t *testing.T) (*Server, *roottest.ManagedRoot, *holdHooks, *atomic.Int64, *[]string) {
	t.Helper()
	m := roottest.NewManagedRoot(t)
	if err := m.Commit(m.Wire(t)); err != nil {
		t.Fatal(err)
	}
	s, calls := managedServer(t, m)
	hooks := &holdHooks{commitID: holdDoorID}
	s.ManagedHold, s.ManagedHeld, s.ManagedHeldMarker = hooks.hold, hooks.state, hooks.marker
	var logs []string
	s.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	return s, m, hooks, calls, &logs
}

// TestManagedHoldDoor (managed fleets 2c-lite Task 1, rule 21): the root
// hold door, the start gate while held, production's ManagedHold over a
// fake root, and held_active from root's systemd view.
func TestManagedHoldDoor(t *testing.T) {
	holdID, newDoor := holdDoorID, newHoldDoor
	logged := func(logs []string, want string) bool {
		for _, l := range logs {
			if strings.Contains(l, want) {
				return true
			}
		}
		return false
	}
	t.Run("door", func(t *testing.T) {
		s, m, hooks, calls, logs := newDoor(t)
		h := s.Handler()
		wire := m.HoldWire(t, holdID)
		w := doRequest(h, http.MethodPost, ManagedHoldPath, wire)
		var st ManagedAdmissionState
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil || !st.Held || st.HoldID != holdID {
			t.Fatalf("hold: %d %s", w.Code, w.Body)
		}
		if len(hooks.wires) != 1 || !bytes.Equal(hooks.wires[0], wire) {
			t.Fatal("the door did not relay the exact body")
		}
		if !logged(*logs, "instance-control: managed box held by root (hold "+holdID+")") {
			t.Fatalf("no O20 log: %q", *logs)
		}
		hooks.commitErr = fmt.Errorf("%w: signature", managedboot.ErrAdmissionRefused)
		if w := doRequest(h, http.MethodPost, ManagedHoldPath, wire); w.Code != http.StatusForbidden || !logged(*logs, "instance-control: managed hold refused: ") {
			t.Fatalf("refusal: %d %q", w.Code, *logs)
		}
		hooks.commitErr = errors.New("no space left on device")
		if w := doRequest(h, http.MethodPost, ManagedHoldPath, wire); w.Code != http.StatusInternalServerError || !logged(*logs, "instance-control: managed hold could not be committed: ") {
			t.Fatalf("I/O: %d %q", w.Code, *logs)
		}
		n := len(hooks.wires)
		if w := doRequest(h, http.MethodPost, ManagedHoldPath, bytes.Repeat([]byte("x"), managedboot.MaxHoldBytes+1)); w.Code != http.StatusRequestEntityTooLarge || len(hooks.wires) != n {
			t.Fatalf("oversize: %d, hook calls %d", w.Code, len(hooks.wires)-n)
		}
		if calls.Load() != 0 {
			t.Fatalf("the door with fake hooks called systemctl %d times", calls.Load())
		}
		// GET carries held and hold_id from ManagedHeld.
		hooks.heldID, hooks.held = holdID, true
		if st := managedHoldState(t, h); !st.Held || st.HoldID != holdID || st.HeldActive != nil {
			t.Fatalf("GET held, no required set: %+v", st)
		}
		bare := &Server{}
		if w := doRequest(bare.Handler(), http.MethodPost, ManagedHoldPath, wire); w.Code != http.StatusNotFound {
			t.Fatalf("nil hook: %d", w.Code)
		}
	})
	t.Run("start gate", func(t *testing.T) {
		for name, set := range map[string]func(h *holdHooks){
			"held": func(h *holdHooks) { h.heldID, h.held = holdID, true },
			"errs": func(h *holdHooks) { h.held, h.heldErr = true, errors.New("held marker has no hold record") },
		} {
			s, _, hooks, calls, _ := newDoor(t)
			set(hooks)
			h := s.Handler()
			for _, p := range gatedStarts {
				w := doRequest(h, http.MethodPost, p, nil)
				if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != managedHeldText {
					t.Errorf("%s: POST %s: %d %q", name, p, w.Code, w.Body)
				}
			}
			if calls.Load() != 0 {
				t.Fatalf("%s: a refused start reached systemctl %d times", name, calls.Load())
			}
			for _, p := range []string{"POST /stop?host=shop.example.com", "POST /sweep", "GET /ready", "GET /size?host=shop.example.com", "POST /size?host=shop.example.com", "POST /reset?host=shop.example.com", "GET /egress"} {
				method, path, _ := strings.Cut(p, " ")
				if w := doRequest(h, method, path, nil); strings.Contains(w.Body.String(), managedHeldText) {
					t.Errorf("%s: maintenance %s refused while held", name, p)
				}
			}
		}
	})
	t.Run("byo", func(t *testing.T) {
		root := t.TempDir()
		owner := managedboot.RootOwner{UID: os.Getuid(), GID: os.Getgid()}
		var calls atomic.Int64
		s := &Server{ManagedAdmission: func() (bool, bool, error) { return managedboot.RootAdmissionAs(root, owner) },
			ManagedHeld:       func() (string, bool, error) { return managedboot.RootHoldAs(root, owner) },
			ManagedHeldMarker: func() (bool, error) { return managedboot.RootHeldMarkerAs(root, owner) },
			ManagedRequired:   func() ([]string, error) { return []string{"carlos-instance@.service"}, nil },
			Systemctl:         func(context.Context, ...string) (string, error) { calls.Add(1); return "", nil }}
		h := s.Handler()
		if st := managedHoldState(t, h); st.Held || st.HoldID != "" || st.HeldActive != nil {
			t.Fatalf("byo: %+v", st)
		}
		// held is on every answer, asked or not.
		if w := doRequest(h, http.MethodGet, ManagedAdmissionPath, nil); !strings.Contains(w.Body.String(), `"held":false`) {
			t.Fatalf("unasked BYO answer lacks held: %s", w.Body)
		}
		if calls.Load() != 0 {
			t.Fatalf("an unheld GET called systemctl %d times", calls.Load())
		}
		if w := doRequest(h, http.MethodPost, "/start?host=shop.example.com", nil); strings.Contains(w.Body.String(), managedHeldText) {
			t.Fatal("byo start refused as held")
		}
	})
}

// TestManagedHoldDoorProduction (2c-lite Task 1): production's ManagedHold over a fake root: verify, the held short cut, coverage, reload, commit.
func TestManagedHoldDoorProduction(t *testing.T) {
	holdID, newDoor := holdDoorID, newHoldDoor
	t.Run("production hold", func(t *testing.T) {
		required := []string{"carlos-app@.service", "carlos-instance@.service", "shop-api.service"}
		old := "[Unit]\nConditionPathExists=" + managedboot.AdmittedMarker + "\n"
		current := func(m *roottest.ManagedRoot) { m.WriteDropIns(t, managedboot.AdmissionDropIn, required...) }
		resign := func(m *roottest.ManagedRoot, f func(r *managedboot.HoldRecord)) []byte {
			r := managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: m.ID.Fleet, Label: m.ID.Label, Op: m.ID.Op,
				HoldID: holdID, DrainStart: 1, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
			f(&r)
			w, err := managedboot.SignHold(m.Key, r)
			if err != nil {
				t.Fatal(err)
			}
			return w
		}
		_, foreignKey, _ := ed25519.GenerateKey(nil)
		for name, tc := range map[string]struct {
			setup     func(m *roottest.ManagedRoot)
			wire      func(m *roottest.ManagedRoot) []byte
			reloadErr error
			required  func() ([]string, error)
			wantOK    bool
			wantID    string // a box already held answers its first id with no reload
		}{
			"current": {setup: current, wantOK: true},
			// Verify before reload (Astra r1 P2-2, Fable r1 P2-1).
			"bad signature": {setup: current, wire: func(m *roottest.ManagedRoot) []byte {
				w, _ := managedboot.SignHold(foreignKey, managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: m.ID.Fleet, Label: m.ID.Label, Op: m.ID.Op,
					HoldID: holdID, DrainStart: 1, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)})
				return w
			}},
			"wrong op": {setup: current, wire: func(m *roottest.ManagedRoot) []byte {
				return resign(m, func(r *managedboot.HoldRecord) { r.Op = strings.Repeat("e", 32) })
			}},
			"wrong identity": {setup: current, wire: func(m *roottest.ManagedRoot) []byte {
				return resign(m, func(r *managedboot.HoldRecord) { r.Label = "box-9" })
			}},
			"already held": {setup: func(m *roottest.ManagedRoot) {
				current(m)
				first := strings.Repeat("f", 64)
				if _, err := m.CommitHold(m.HoldWire(t, first)); err != nil {
					t.Fatal(err)
				}
			}, wantID: strings.Repeat("f", 64)},
			// Astra r1 P1-1: an instance's drop-in directory linked to the
			// old body is refused before any reload.
			"linked instance directory": {setup: func(m *roottest.ManagedRoot) {
				current(m)
				stale := m.Path("etc/stale-dropins")
				if err := os.MkdirAll(stale, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(stale, managedboot.AdmissionDropInName), []byte(old), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(stale, m.Path("etc/systemd/system/carlos-instance@shop.service.d")); err != nil {
					t.Fatal(err)
				}
			}},
			"missing": {setup: func(m *roottest.ManagedRoot) { m.WriteDropIns(t, managedboot.AdmissionDropIn, required[:2]...) }},
			"stale": {setup: func(m *roottest.ManagedRoot) {
				m.WriteDropIns(t, managedboot.AdmissionDropIn, required...)
				m.WriteDropIns(t, old, "carlos-app@.service")
			}},
			"reload fails": {setup: func(m *roottest.ManagedRoot) { m.WriteDropIns(t, managedboot.AdmissionDropIn, required...) }, reloadErr: errors.New("exit status 1")},
			"no required set": {setup: func(m *roottest.ManagedRoot) { m.WriteDropIns(t, managedboot.AdmissionDropIn, required...) },
				required: func() ([]string, error) { return nil, errors.New("named-unit declaration: unreadable") }},
		} {
			t.Run(name, func(t *testing.T) {
				s, m, _, _, _ := newDoor(t)
				tc.setup(m)
				var events []string
				s.Systemctl = func(_ context.Context, args ...string) (string, error) {
					events = append(events, "systemctl "+strings.Join(args, " "))
					return "", tc.reloadErr
				}
				s.ManagedRequired = func() ([]string, error) { return required, nil }
				if tc.required != nil {
					s.ManagedRequired = tc.required
				}
				hold := s.managedHoldAt(managedHoldOps{root: m.Root, owner: m.Owner, check: m.CheckHold, held: m.Hold,
					commit: func(w []byte) (string, error) {
						events = append(events, "commit")
						return m.CommitHold(w)
					}})
				before := dirEntries(t, m)
				wire := m.HoldWire(t, holdID)
				if tc.wire != nil {
					wire = tc.wire(m)
				}
				id, err := hold(wire)
				if tc.wantOK {
					if err != nil || id != holdID || strings.Join(events, ",") != "systemctl daemon-reload,commit" {
						t.Fatalf("current: %q %v events %v", id, err, events)
					}
					return
				}
				if tc.wantID != "" {
					if err != nil || id != tc.wantID || len(events) != 0 {
						t.Fatalf("already held: %q %v events %v", id, err, events)
					}
					return
				}
				if !errors.Is(err, managedboot.ErrAdmissionRefused) || id != "" {
					t.Fatalf("%s: %q %v, want refused", name, id, err)
				}
				for _, e := range events {
					if e == "commit" {
						t.Fatalf("%s: the commit ran: %v", name, events)
					}
				}
				if tc.reloadErr == nil && len(events) != 0 {
					t.Fatalf("%s: systemctl ran before the refusal: %v", name, events)
				}
				if dirEntries(t, m) != before {
					t.Fatalf("%s: wrote into the admission directory", name)
				}
			})
		}
		s := &Server{}
		if _, err := s.managedHoldAt(managedHoldOps{root: t.TempDir()})(nil); !errors.Is(err, managedboot.ErrAdmissionRefused) {
			t.Fatalf("nil ManagedRequired: %v", err)
		}
	})
}

// TestManagedHoldDoorHeldActive (2c-lite Task 1): held_active from root's systemd view, asked for only.
func TestManagedHoldDoorHeldActive(t *testing.T) {
	holdID, newDoor := holdDoorID, newHoldDoor
	t.Run("held_active", func(t *testing.T) {
		required := []string{"carlos-app@.socket", "carlos-instance@.service", "shop-api.service"}
		units := strings.Join([]string{
			"carlos-instance@a.service loaded active running x",
			"carlos-instance@b.service loaded activating start x",
			"carlos-instance@c.service loaded deactivating stop x",
			"carlos-instance@d.service loaded reloading reload x",
			"carlos-instance@e.service loaded inactive dead x",
			"carlos-instance@f.service loaded failed failed x",
			"carlos-app@g.socket loaded active listening x",
			"carlos-app@h.socket loaded deactivating stop-sigterm x",
			"carlos-edge.service loaded active running x",
			"carlos-instance-control.socket loaded activating start x",
			"shop-api.service loaded active running shop api",
			"",
		}, "\n")
		jobs := "12 carlos-instance@e.service start waiting\n13 carlos-instance@a.service start waiting\n14 carlos-edge.service restart waiting\n"
		var listArgs []string
		var calls int
		var fail error
		s, _, hooks, _, _ := newDoor(t)
		s.ManagedRequired = func() ([]string, error) { return required, nil }
		s.Systemctl = func(_ context.Context, args ...string) (string, error) {
			calls++
			if fail != nil {
				return "", fail
			}
			switch args[0] {
			case "list-units":
				listArgs = args
				return units, nil
			case "list-jobs":
				return jobs, nil
			}
			return "", errors.New("unexpected " + args[0])
		}
		n, err := s.managedHeldActive(context.Background(), required)
		if err != nil || n != 7 {
			t.Fatalf("held_active = %d %v, want 7 (a b c d h shop-api, and e's queued start)", n, err)
		}
		for _, want := range []string{"--all", "--plain", "--no-legend", "--no-pager", "carlos-app@*.socket", "carlos-instance@*.service", "shop-api.service"} {
			if !slices.Contains(listArgs, want) {
				t.Errorf("list-units args %v lack %q", listArgs, want)
			}
		}
		// Through GET, only on a held box with an id.
		calls = 0
		if st := managedHoldState(t, s.Handler()); st.HeldActive != nil || calls != 0 {
			t.Fatalf("unheld GET: %+v, %d systemctl calls", st, calls)
		}
		hooks.heldID, hooks.held = holdID, true
		if st := managedHoldState(t, s.Handler()); st.HeldActive == nil || *st.HeldActive != 7 || calls != 2 {
			t.Fatalf("held GET: %+v, %d calls", st, calls)
		}
		// Unasked (the join's fast-tick admission query, Fable r1 P3-1):
		// no hold read and no systemd read, even on a held box.
		// Held is still on the answer, from the cheap marker read alone.
		calls, hooks.states, hooks.markers = 0, 0, 0
		if st := admissionState(t, s.Handler()); !st.Held || st.HoldID != "" || st.HeldActive != nil || calls != 0 || hooks.states != 0 || hooks.markers != 1 {
			t.Fatalf("unasked GET on a held box: %+v, %d systemctl calls, %d hold reads, %d marker reads", st, calls, hooks.states, hooks.markers)
		}
		hooks.heldID, hooks.held, hooks.heldErr = "", true, errors.New("doubt")
		calls = 0
		if st := managedHoldState(t, s.Handler()); !st.Held || st.HoldID != "" || st.HeldActive != nil || calls != 0 {
			t.Fatalf("held with doubt: %+v, %d calls", st, calls)
		}
		hooks.heldID, hooks.held, hooks.heldErr = holdID, true, nil
		fail = errors.New("exit status 1")
		if st := managedHoldState(t, s.Handler()); st.HoldID != holdID || st.HeldActive != nil {
			t.Fatalf("systemctl failing: %+v", st)
		}
		fail = nil
		units = "carlos-instance@a.service loaded\n"
		if _, err := s.managedHeldActive(context.Background(), required); err == nil {
			t.Fatal("a short list-units line counted as nothing")
		}
		units = ""
		jobs = "garbage\n"
		if _, err := s.managedHeldActive(context.Background(), required); err == nil {
			t.Fatal("a short list-jobs line counted as nothing")
		}
		jobs = ""
		if n, err := s.managedHeldActive(context.Background(), required); err != nil || n != 0 {
			t.Fatalf("nothing running: %d %v", n, err)
		}
		// Astra r1 P2-1: a malformed row of four or more fields is an
		// error too, never a silent 0, and held_active stays absent.
		for name, tc := range map[string]struct{ units, jobs string }{
			"words":           {units: "unexpected output with words\n"},
			"no unit type":    {units: "carlos-instance@a loaded active running x\n"},
			"load not a word": {units: "carlos-instance@a.service LOADED active running x\n"},
			"job id":          {jobs: "x carlos-instance@a.service start waiting\n"},
			"job unit":        {jobs: "12 carlos-instance@a start waiting\n"},
			"job extra field": {jobs: "12 carlos-instance@a.service start waiting now\n"},
			"job words":       {jobs: "unexpected output with words\n"},
		} {
			units, jobs = tc.units, tc.jobs
			if n, err := s.managedHeldActive(context.Background(), required); err == nil {
				t.Errorf("%s: counted %d", name, n)
			}
			if st := managedHoldState(t, s.Handler()); st.HoldID != holdID || st.HeldActive != nil {
				t.Errorf("%s: GET %+v, want held_active absent", name, st)
			}
		}
		// An unknown ACTIVE state still counts.
		units, jobs = "carlos-instance@z.service loaded maintenance whatever x\n", ""
		if n, err := s.managedHeldActive(context.Background(), required); err != nil || n != 1 {
			t.Fatalf("unknown state: %d %v, want counted", n, err)
		}
	})
}

// TestManagedHoldDoorClient (2c-lite Task 1): the client's ManagedHold and ManagedHoldState.
func TestManagedHoldDoorClient(t *testing.T) {
	holdID, newDoor := holdDoorID, newHoldDoor
	t.Run("client", func(t *testing.T) {
		s, m, hooks, _, _ := newDoor(t)
		s.ManagedRequired = func() ([]string, error) { return []string{"carlos-instance@.service"}, nil }
		active := ""
		s.Systemctl = func(_ context.Context, args ...string) (string, error) {
			if args[0] == "list-units" {
				return active, nil
			}
			return "", nil
		}
		srv := httptest.NewServer(s.Handler())
		defer srv.Close()
		c := &Client{Path: "control.sock", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if id, n, err := c.ManagedHoldState(ctx); id != "" || n != 0 || err != nil {
			t.Fatalf("unheld: %q %d %v", id, n, err)
		}
		hooks.commitErr = fmt.Errorf("%w: signature", managedboot.ErrAdmissionRefused)
		if id, err := c.ManagedHold(ctx, m.HoldWire(t, holdID)); err == nil || id != "" {
			t.Fatalf("refused hold reported %q %v", id, err)
		}
		hooks.commitErr = nil
		if id, err := c.ManagedHold(ctx, m.HoldWire(t, holdID)); err != nil || id != holdID {
			t.Fatalf("hold: %q %v", id, err)
		}
		hooks.heldID, hooks.held = holdID, true
		active = "carlos-instance@a.service loaded active running x\n"
		if id, n, err := c.ManagedHoldState(ctx); id != holdID || n != 1 || err != nil {
			t.Fatalf("held: %q %d %v", id, n, err)
		}
		s.ManagedRequired = func() ([]string, error) { return nil, errors.New("unreadable") }
		if id, _, err := c.ManagedHoldState(ctx); err == nil || id != "" {
			t.Fatalf("hold_id without held_active: %q %v, want an error", id, err)
		}
	})
}
