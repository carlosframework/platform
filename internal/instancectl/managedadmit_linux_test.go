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
	names := regexp.MustCompile(`AdmittedMarker|RootAdmissionDir|AdmissionPath|carlos-managed-root`)
	destroy := regexp.MustCompile(`Remove|Truncate|Unlink|Rename|O_TRUNC|rm -`)
	variants := regexp.MustCompile(`CommitAdmissionAs|RootAdmissionAs|LoadIdentityAs`)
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
