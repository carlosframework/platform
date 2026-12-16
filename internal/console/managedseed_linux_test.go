package console

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/boottest"
)

// TestManagedCloudInitScriptRun runs the rendered user data as the test
// user under a scratch root prefix, against the real seed door over TLS,
// with real curl and python3 and logging shims for everything that changes
// the machine. It needs no privileges and never skips.
func TestManagedCloudInitScriptRun(t *testing.T) {
	for _, kind := range []string{"right bytes", "wrong bytes", "truncated then complete", "refused"} {
		t.Run(kind, func(t *testing.T) {
			good := kind == "right bytes" || kind == "truncated then complete"
			s, _, _, _ := managedWorkerFixture(t)
			now := time.Now().UTC()
			s.cli = newCLILimits()
			var mu sync.Mutex
			var bodies []string
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/fleet/enrol/seed" || r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(b))
				first := len(bodies) == 1
				mu.Unlock()
				r.Body = io.NopCloser(bytes.NewReader(b))
				if kind == "truncated then complete" && first {
					// A 200 whose body is cut short, as a stream deadline does.
					w = &truncatingWriter{ResponseWriter: w, keep: 10}
				}
				s.handleManagedSeed(w, r)
			}))
			defer srv.Close()
			s.cfg.Origin = "https://" + srv.Listener.Addr().String()
			srv.StartTLS()
			b := workerStep(t, s, now)
			if b.Boot.IsZero() {
				t.Fatalf("not launched: %+v", b)
			}
			spec, err := s.managedLaunchRequest(b)
			if err != nil {
				t.Fatal(err)
			}
			key, _, _ := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
			token, _ := deriveManagedEnrolToken(key, b.ClientToken)
			if kind == "refused" {
				workerAdvance(t, s, b, func(b *managedBox) { b.EnrolUsedAt = now })
			}
			if kind == "wrong bytes" {
				_, etag, _ := s.cfg.Releases.Get(context.Background(), b.Boot.SeedKey)
				if _, err = s.cfg.Releases.Put(context.Background(), b.Boot.SeedKey, append([]byte("x"), managedTestSeed...), etag); err != nil {
					t.Fatal(err)
				}
			}
			ca := filepath.Join(t.TempDir(), "ca.pem")
			if err = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
				t.Fatal(err)
			}
			h := boottest.New(t, spec.UserData, fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), ca)
			out, runErr := h.Run(t)
			calls := h.Calls(t)
			for _, c := range append(calls, out) {
				if strings.Contains(c, token) {
					t.Fatalf("token on a command line or output: %q", c)
				}
			}
			bootDir := h.Path(managedboot.BootDir)
			bounded := 0
			for _, c := range calls {
				if strings.HasPrefix(c, "timeout ") {
					bounded++
					if c != "timeout 900 /bin/sh "+h.Script {
						t.Fatalf("bound %q", c)
					}
				}
			}
			if bounded != 1 {
				t.Fatalf("re-exec %d times", bounded)
			}
			// A cut-short body is retried once from an empty file; a 403 is
			// final after one request.
			attempts, sleeps := 1, 0
			if kind == "truncated then complete" {
				attempts, sleeps = 2, 1
			}
			mu.Lock()
			if len(bodies) != attempts {
				t.Fatalf("%d seed requests, want %d", len(bodies), attempts)
			}
			for _, body := range bodies {
				if body != `{"token":"`+token+`"}`+"\n" {
					t.Fatalf("seed request body %q", body)
				}
			}
			mu.Unlock()
			var slept, curls int
			for _, c := range calls {
				if strings.HasPrefix(c, "sleep ") {
					slept++
				}
				if strings.HasPrefix(c, "curl ") {
					curls++
				}
			}
			if slept != sleeps || curls != attempts {
				t.Fatalf("sleeps %d curls %d", slept, curls)
			}
			if kind == "refused" && h.Stderr != "curl: (22) The requested URL returned error: 403\nmanaged boot: seed fetch refused (HTTP 403)\n" {
				t.Fatalf("refusal not named:\n%s", h.Explain(t, out))
			}
			var curl string
			for _, c := range calls {
				if strings.HasPrefix(c, "curl ") {
					curl = c
				}
			}
			if want := "curl --proto =https --tlsv1.2 -fsS --connect-timeout 10 --max-time 300 --max-filesize 100663296 -H Content-Type: application/json --data-binary @" + bootDir + "/seed-request.json -o " + bootDir + "/seed.part -w %{http_code} " + srv.URL + "/api/fleet/enrol/seed"; curl != want {
				t.Fatalf("curl call\n got %q\nwant %q", curl, want)
			}
			if _, err = os.Stat(filepath.Join(bootDir, "seed.part")); good && !os.IsNotExist(err) {
				t.Fatal("seed.part left behind", err)
			}
			if !good {
				if runErr == nil || !strings.Contains(out, managedboot.Breadcrumb(managedboot.CodeBootstrapFailed)+"\n") || strings.Contains(out, managedboot.CodeSeedVerified) {
					t.Fatalf("wrong bytes: %v %q", runErr, out)
				}
				for _, c := range calls {
					if strings.HasPrefix(c, "systemctl start") || strings.Contains(c, "daemon-reload") {
						t.Fatalf("unit started after a refused seed: %q", c)
					}
				}
				for _, p := range []string{filepath.Join(bootDir, "seed"), h.Path("/etc/systemd/system/carlos-managed-boot.service")} {
					if _, err = os.Lstat(p); !os.IsNotExist(err) {
						t.Fatalf("%s exists after a refused seed", p)
					}
				}
				return
			}
			if runErr != nil || out != managedboot.Breadcrumb(managedboot.CodeSeedVerified)+"\n" {
				t.Fatalf("run: %v %q", runErr, out)
			}
			st, err := os.Lstat(filepath.Join(bootDir, "seed"))
			if err != nil || st.Mode() != 0o700 {
				t.Fatalf("seed %v %v", st, err)
			}
			if got, _ := os.ReadFile(filepath.Join(bootDir, "seed")); !bytes.Equal(got, managedTestSeed) {
				t.Fatal("seed bytes")
			}
			if _, err = os.Lstat(filepath.Join(bootDir, "seed-request.json")); !os.IsNotExist(err) {
				t.Fatal("seed request kept", err)
			}
			raw, err := os.ReadFile(filepath.Join(bootDir, "boot-input.json"))
			if err != nil {
				t.Fatal(err)
			}
			in, err := managedboot.DecodeLaunchInput(raw)
			if err != nil || in.Frozen != b.Boot || in.Token != token || in.Fleet != b.Fleet || in.Label != b.Label || in.Op != b.OpID || !in.Expires.Equal(b.EnrolExpires) {
				t.Fatalf("boot input %+v %v", in, err)
			}
			for path, want := range map[string]string{
				"/etc/systemd/system/carlos-managed-boot.service": "[Unit]\nRequires=nftables.service\nAfter=nftables.service cloud-init.service cloud-init-network.service\nBefore=carlos-edge.service\n\n[Service]\nType=oneshot\nRemainAfterExit=yes\n" +
					"ExecStart=/usr/bin/python3 -I /var/lib/carlos-managed-boot/verify.py seed\nExecStart=/var/lib/carlos-managed-boot/seed system managed-boot --input /var/lib/carlos-managed-boot/boot-input.json\n\n[Install]\nWantedBy=multi-user.target\n",
				"/etc/systemd/system/carlos-managed-boot.service.d/10-enrol.conf": "[Unit]\nWants=network-online.target\nAfter=network-online.target\n",
				"/etc/systemd/system/carlos-edge.service.d/60-managed.conf":       "[Unit]\nRequires=carlos-managed-boot.service\nAfter=carlos-managed-boot.service\n",
			} {
				got, err := os.ReadFile(h.Path(path))
				if err != nil || string(got) != want {
					t.Fatalf("%s:\n%s (%v)", path, got, err)
				}
			}
			conf, _ := os.ReadFile(h.Path("/etc/nftables.conf"))
			if !strings.Contains(string(conf), "meta skuid != { 0, "+boottest.ServiceUID+" } ip daddr 169.254.169.254 reject") || !strings.Contains(string(conf), "chain forward") {
				t.Fatalf("nftables.conf:\n%s", conf)
			}
			tail := calls[len(calls)-4:]
			want := []string{
				"systemctl daemon-reload",
				"systemctl enable carlos-managed-boot.service",
				"python3 -I " + bootDir + "/verify.py seed",
				"systemctl start --no-block carlos-managed-boot.service",
			}
			if strings.Join(tail, "\n") != strings.Join(want, "\n") {
				t.Fatalf("final calls\n%s", strings.Join(tail, "\n"))
			}
			// The seed is verified, fsynced, renamed and its directory
			// fsynced before any unit is enabled or started.
			index := func(match func(string) bool) int {
				for i, c := range calls {
					if match(c) {
						return i
					}
				}
				return -1
			}
			verifyPart := index(func(c string) bool { return c == "python3 -I "+bootDir+"/verify.py seed.part" })
			install := index(func(c string) bool {
				return strings.HasPrefix(c, "python3 -I -c ") && strings.HasSuffix(c, " "+bootDir) && strings.Contains(c, "os.fsync(f)") &&
					strings.Contains(c, `os.rename(w + "/seed.part", w + "/seed")`) && strings.Index(c, "os.fsync(f)") < strings.Index(c, "os.rename(") &&
					strings.Index(c, "os.rename(") < strings.Index(c, "os.fsync(d)")
			})
			reload := index(func(c string) bool { return c == "systemctl daemon-reload" })
			if verifyPart < 0 || install <= verifyPart || reload <= install {
				t.Fatalf("seed install order: verify=%d install=%d reload=%d\n%s", verifyPart, install, reload, strings.Join(calls, "\n"))
			}
			sources, err := os.ReadFile(filepath.Join(bootDir, "sources.list"))
			signedBy := "[signed-by=/usr/share/keyrings/debian-archive-keyring.gpg]"
			if err != nil || string(sources) != "deb "+signedBy+" https://deb.debian.org/debian trixie main\ndeb "+signedBy+" https://deb.debian.org/debian trixie-updates main\ndeb "+signedBy+" https://deb.debian.org/debian-security trixie-security main\n" {
				t.Fatalf("sources.list:\n%s (%v)", sources, err)
			}
			for _, verb := range []string{"update", "install nftables curl ca-certificates python3"} {
				if index(func(c string) bool {
					return strings.HasPrefix(c, "apt-get ") && strings.Contains(c, "-o Dir::Etc::SourceList="+bootDir+"/sources.list -o Dir::Etc::SourceParts=/dev/null "+verb)
				}) < 0 {
					t.Fatalf("apt-get %s does not use only the managed sources", verb)
				}
			}
			var verified int
			for _, c := range calls {
				if strings.HasPrefix(c, "python3 -I "+bootDir+"/verify.py") {
					verified++
				}
			}
			if verified != 2 {
				t.Fatalf("verify ran %d times", verified)
			}
			// The seed door left the token usable for enrolment.
			if got := workerBox(t, s); !got.EnrolUsedAt.IsZero() {
				t.Fatal("seed consumed the token")
			}
		})
	}
}

// truncatingWriter sends the headers and the first keep body bytes, then
// aborts the connection.
type truncatingWriter struct {
	http.ResponseWriter
	keep int
}

func (w *truncatingWriter) Write(p []byte) (int, error) {
	if len(p) > w.keep {
		_, _ = w.ResponseWriter.Write(p[:w.keep])
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		panic(http.ErrAbortHandler)
	}
	w.keep -= len(p)
	return w.ResponseWriter.Write(p)
}
