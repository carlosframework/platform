package instancectl

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/registry"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
)

func TestDemoPolicyFailClosed(t *testing.T) {
	for _, path := range []string{"/seed?host=shop.example.com", "/cmd?host=shop.example.com", "/tty?host=shop.example.com", "/claim/launch", "/start?host=shop.example.com&role=sidecar&memory_max=268435456", "/start?host=shop.example.com&role=worker&worker=job&runtime=rootfs&image=/image&version=v1&digest=abc&memory_max=268435456", "/start?host=shop.example.com&role=run&runtime=rootfs&image=/image&version=v1&digest=abc&memory_max=268435456"} {
		t.Run(path, func(t *testing.T) {
			calls := 0
			s := &Server{DemoBox: true, Systemctl: func(context.Context, ...string) (string, error) { calls++; return "", nil }}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != 403 || !strings.Contains(w.Body.String(), "DEMO-POLICY") || calls != 0 {
				t.Fatalf("unsupported start: status=%d calls=%d", w.Code, calls)
			}
		})
	}
	good := "Slice=" + SliceName("shop.example.com") + "\nPrivateNetwork=yes\nNetworkNamespacePath=\nJoinsNamespaceOf=\nTemporaryFileSystem=/run:ro /var:ro /var/lib:ro /var/cache:ro\nRestrictAddressFamilies=AF_UNIX\nIPAddressDeny=0.0.0.0/0 ::/0\nIPAddressAllow=\nMemoryMax=268435456\nCPUWeight=50\nCPUQuotaPerSecUSec=500ms\nIOWeight=50\n"
	for _, field := range []string{"", "PrivateNetwork=yes", "NetworkNamespacePath=", "JoinsNamespaceOf=", "TemporaryFileSystem=/run:ro /var:ro /var/lib:ro /var/cache:ro", "RestrictAddressFamilies=AF_UNIX", "IPAddressDeny=0.0.0.0/0 ::/0", "IPAddressAllow=", "MemoryMax=268435456", "CPUWeight=50", "CPUQuotaPerSecUSec=500ms", "IOWeight=50", "readError"} {
		t.Run("readback/"+field, func(t *testing.T) {
			s := &Server{DemoBox: true, Systemctl: func(context.Context, ...string) (string, error) {
				if field == "readError" {
					return "", errors.New("read failed")
				}
				if field == "" {
					return good, nil
				}
				return strings.ReplaceAll(good, field+"\n", strings.Split(field, "=")[0]+"=unexpected\n"), nil
			}}
			err := s.assertDemoUnit(t.Context(), "shop.example.com", "carlos-instance@shop.example.com.service")
			if (err == nil) != (field == "") {
				t.Fatalf("readback error=%v", err)
			}
		})
	}
	t.Run("ordinaryNoPolicyUnits", func(t *testing.T) {
		s := &Server{Systemctl: func(context.Context, ...string) (string, error) { t.Fatal("ordinary unit queried"); return "", nil }}
		if err := s.assertDemoUnit(t.Context(), "shop.example.com", "unit"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("sizeAndParent", func(t *testing.T) {
		for _, path := range []string{"/size?host=shop.example.com&size=xlarge", "/parent?host=shop.example.com&memory_max=4294967296"} {
			var writes []string
			s := &Server{DemoBox: true, Systemctl: func(_ context.Context, args ...string) (string, error) {
				if args[0] == "set-property" {
					writes = append(writes, strings.Join(args, " "))
				}
				return good, nil
			}}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code >= 400 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			small, _ := cgroup.SizeByName("small")
			if len(writes) != 1 || strings.Contains(writes[0], "4294967296") || strings.Contains(writes[0], "CPUWeight=200") || small.Limit.MemoryMax != 268435456 {
				t.Fatalf("uncapped writes %v", writes)
			}
		}
	})
}

func TestDemoPolicyStartReadback(t *testing.T) {
	const host = "shop.example.com"
	for _, generation := range []bool{false, true} {
		for _, failure := range []string{"", "network", "memory.max", "cpu.weight", "cpu.max", "io.weight"} {
			t.Run(fmt.Sprintf("generation=%v/%s", generation, failure), func(t *testing.T) {
				root := t.TempDir()
				unit := UnitName(RoleRun, host)
				query := "/start?host=" + host + "&role=run&memory_max=2147483648"
				if generation {
					unit = GenUnitName(host, 7)
					query += "&gen=7"
				}
				small, _ := cgroup.SizeByName("small")
				good := "Slice=" + SliceName(host) + "\nPrivateNetwork=yes\nNetworkNamespacePath=\nJoinsNamespaceOf=\nTemporaryFileSystem=/run:ro /var:ro /var/lib:ro /var/cache:ro\nRestrictAddressFamilies=AF_UNIX\nIPAddressDeny=0.0.0.0/0 ::/0\nIPAddressAllow=\nMemoryMax=268435456\nCPUWeight=50\nCPUQuotaPerSecUSec=500ms\nIOWeight=50\n"
				started, stopped := false, false
				tierWrites := 0
				s := &Server{DemoBox: true, CgroupRoot: root, DropInDir: t.TempDir(), ExeRoot: t.TempDir()}
				for _, dir := range []string{filepath.Join(root, parentSlices, SliceName(host)), filepath.Join(root, parentSlices, SliceName(host), unit)} {
					if err := os.MkdirAll(dir, 0755); err != nil {
						t.Fatal(err)
					}
					for f, v := range map[string]string{"memory.max": "268435456", "cpu.weight": "50", "cpu.max": "50000 100000", "io.weight": "default 50", "cgroup.events": "populated 0"} {
						if f == failure {
							v = "wrong"
						}
						if err := os.WriteFile(filepath.Join(dir, f), []byte(v), 0644); err != nil {
							t.Fatal(err)
						}
					}
				}
				s.Systemctl = func(_ context.Context, args ...string) (string, error) {
					line := strings.Join(args, " ")
					if args[0] == "set-property" {
						tierWrites++
					}
					if args[0] == "start" {
						started = true
						return "", nil
					}
					if args[0] == "stop" {
						stopped = true
						return "", nil
					}
					if strings.HasPrefix(line, "show -p Slice,NeedDaemonReload") {
						return "Slice=" + SliceName(host) + "\nNeedDaemonReload=no\nMemoryMax=268435456\nMemoryHigh=" + strconv.FormatInt(cgroup.HighOf(small.Limit.MemoryMax), 10) + "\nMemorySwapMax=268435456\nMemoryDenyWriteExecute=yes\n", nil
					}
					if strings.Contains(line, "PrivateNetwork") && failure == "network" {
						return strings.ReplaceAll(good, "PrivateNetwork=yes", "PrivateNetwork=no"), nil
					}
					if strings.HasPrefix(line, binaryPostStartShow) {
						return binaryPostStartAnswer("inv"), nil
					}
					if strings.Contains(line, "InvocationID") {
						return "inv", nil
					}
					if args[0] == "set-property" && strings.Contains(line, "MemoryMax=2147483648") {
						t.Fatal("request tier escaped cap")
					}
					return good, nil
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", query, nil))
				if failure == "" {
					if tierWrites > 1 {
						t.Fatalf("redundant tier writes: %d", tierWrites)
					}
					if w.Code != 200 || !started || stopped {
						t.Fatalf("start: status=%d started=%v stopped=%v body=%s", w.Code, started, stopped, w.Body)
					}
				} else if failure == "network" {
					if w.Code < 400 || started {
						t.Fatalf("network failure started: %d %v %s", w.Code, started, w.Body)
					}
				} else {
					if w.Code < 400 || !started || !stopped {
						t.Fatalf("kernel mismatch not stopped: %d %v %v %s", w.Code, started, stopped, w.Body)
					}
				}
			})
		}
	}
}

func TestDemoPolicyNamespaceReadback(t *testing.T) {
	const host = "shop.example.com"
	good := "Slice=" + SliceName(host) + "\nPrivateNetwork=yes\nRestrictAddressFamilies=AF_UNIX\nIPAddressDeny=any\nIPAddressAllow=\nNetworkNamespacePath=\nJoinsNamespaceOf=\nTemporaryFileSystem=/run:ro /var:ro\nMemoryMax=268435456\nCPUWeight=50\nCPUQuotaPerSecUSec=500ms\nIOWeight=50\n"
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"/run:ro /var:ro", "/var:ro,nodev /data:ro /run:ro,nodev", true},
		{"NetworkNamespacePath=\n", "", false},
		{"JoinsNamespaceOf=\n", "", false},
		{"TemporaryFileSystem=/run:ro /var:ro\n", "", false},
		{"/run:ro", "/run-other:ro", false},
		{"/var:ro", "/var/lib:ro", false},
		{"/run:ro", "/run:rw", false},
		{"/run:ro", "/run:ro,rw", false},
		{"/var:ro", "/var", false},
	} {
		t.Run(tc.from+"->"+tc.to, func(t *testing.T) {
			s := &Server{DemoBox: true, Systemctl: func(_ context.Context, args ...string) (string, error) {
				if strings.Contains(strings.Join(args, " "), "PrivateNetwork") {
					return strings.Replace(good, tc.from, tc.to, 1), nil
				}
				return good, nil
			}}
			if err := s.assertDemoUnit(t.Context(), host, UnitName(RoleRun, host)); (err == nil) != tc.ok {
				t.Fatalf("readback: %v", err)
			}
		})
	}
}

func TestDemoOrdinaryRootStartUsesExistingRead(t *testing.T) {
	for _, tc := range startPathCases() {
		if !strings.HasPrefix(tc.path, "/start?") {
			continue
		}
		for _, readFailure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/readFailure=%v", tc.name, readFailure), func(t *testing.T) {
				ctl := tc.ctl()
				extraReads, existingReads := 0, 0
				status, body, _ := runStartPath(t, tc, ctl, func(s *Server) {
					s.HostDemo = func(string) (*registry.Route, error) {
						extraReads++
						if readFailure {
							return nil, errors.New("registry unavailable")
						}
						return &registry.Route{}, nil
					}
					s.Egress = startPathAsserter((&egressLayer{next: ctl.run}).run, func(context.Context, string) (EgressPolicy, error) {
						existingReads++
						if readFailure {
							return EgressPolicy{}, errors.New("registry unavailable")
						}
						return EgressPolicy{}, nil
					})
				})
				if status != 200 || extraReads != 0 || existingReads != 1 {
					t.Fatalf("status=%d extra reads=%d existing reads=%d body=%s", status, extraReads, existingReads, body)
				}
			})
		}
	}
}

func TestDemoOrdinaryRootRefusesMarkedStart(t *testing.T) {
	for _, tc := range startPathCases() {
		if !strings.HasPrefix(tc.path, "/start?") {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			ctl := tc.ctl()
			status, body, _ := runStartPath(t, tc, ctl, func(s *Server) {
				s.HostDemo = func(string) (*registry.Route, error) {
					t.Error("extra demo registry read")
					return nil, nil
				}
				s.Egress = startPathAsserter((&egressLayer{next: ctl.run}).run, staticSource(EgressPolicy{Closed: "DEMO-POLICY"}, nil))
			})
			if status != 502 || !strings.Contains(body, "DEMO-POLICY") || callIndex(strings.Split(ctl.joined(), "\n"), tc.start) >= 0 {
				t.Fatalf("former-demo root: status=%d body=%s calls=%s", status, body, ctl.joined())
			}
		})
	}
}

func TestDemoReadyReportsRootMode(t *testing.T) {
	for _, mode := range []bool{false, true} {
		s := &Server{DemoBox: mode, probed: true, report: ProbeReport{Ready: true}}
		w := httptest.NewRecorder()
		s.handleReady(w, httptest.NewRequest("GET", "/ready", nil))
		if w.Code != 200 || (w.Header().Get("Carlos-Demo-Box") == "1") != mode {
			t.Fatalf("mode=%v status=%d headers=%v", mode, w.Code, w.Header())
		}
	}
}
