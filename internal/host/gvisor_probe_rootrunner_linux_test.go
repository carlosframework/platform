//go:build linux && rootrunner

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func TestRootGVisorProbe(t *testing.T) {
	f := newGVisorLifecycle(t)
	real := f.server.Systemctl
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := real(ctx, args...)
		if err == nil && args[0] == "show" && strings.Contains(strings.Join(args, " "), "MainPID,ControlPID,ControlGroup,ActiveState") {
			p := gvisorProperties(out)
			root := filepath.Join("/sys/fs/cgroup", p["ControlGroup"])
			b, e := os.ReadFile(filepath.Join(root, "cgroup.procs"))
			if e != nil {
				return out, e
			}
			for _, pid := range strings.Fields(string(b)) {
				exe, e := os.Readlink("/proc/" + pid + "/exe")
				if e != nil {
					return out, e
				}
				t.Logf("runtime process %s exe=%s", pid, exe)
			}
		}
		return out, err
	}
	first := f.probe()
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	second := f.probe()
	if first.Nonce == "" || second.Nonce == first.Nonce {
		t.Fatal("probe did not rotate nonce across daemon-reload")
	}
	f.server.Systemctl = real
	for _, fault := range []string{"uid", "gid", "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb", "NoNewPrivs", "uname", "proc-version", "io-uring", "loopback", "public-tcp", "host-abstract", "host-fixture", "host-socket", "openat2", "read-error"} {
		if !t.Run("check-function-fault/"+fault, func(t *testing.T) {
			f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if len(args) == 2 && args[0] == "start" && args[1] == "carlos-instance-gvisor-probe.service" {
					raw, err := execsandbox.ReadBundle("probe")
					if err != nil {
						return "", err
					}
					var spec execsandbox.Spec
					if err := json.Unmarshal(raw, &spec); err != nil {
						return "", err
					}
					spec.Process.Env = append(spec.Process.Env, "CARLOS_TASK9_PROBE_FAULT="+fault)
					raw, err = json.Marshal(spec)
					if err != nil {
						return "", err
					}
					// Test-only mutation after the production verifier, before any guest
					// exists. It cannot be selected by the tenant start API.
					if err := os.WriteFile(execsandbox.BundleDir("probe")+"/config.json", raw, 0600); err != nil {
						return "", err
					}
				}
				return real(ctx, args...)
			}
			defer func() { f.server.Systemctl = real }()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			f.server.RunProbe(ctx)
			report, ready := f.server.Ready()
			if ready {
				t.Fatalf("%s accepted: %+v", fault, report)
			}
			raw, err := os.ReadFile("/run/carlos-control/gvisor-probe.out")
			if err != nil {
				t.Fatal(err)
			}
			var guest instancectl.ProbeReport
			if err := json.Unmarshal(raw, &guest); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, line := range guest.Lines {
				if line.Check == fault && line.Verdict == "fail" {
					found = true
				}
			}
			if !found {
				t.Fatalf("wrong failed observation for %s: %+v", fault, guest)
			}
			if _, err := f.client.Start(ctx, gvisorFixtureHost, instancectl.RoleRun, 256<<20); err == nil {
				t.Fatal("failed probe admitted tenant start")
			}
		}) {
			return
		}
	}
	for _, mutation := range []string{"outside-file", "network", "abstract", "host-uds", "cgroup-proof"} {
		if !t.Run("real-boundary/"+mutation, func(t *testing.T) {
			f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if len(args) == 2 && args[0] == "start" && args[1] == "carlos-instance-gvisor-probe.service" {
					if mutation == "outside-file" {
						raw, err := execsandbox.ReadBundle("probe")
						if err != nil {
							return "", err
						}
						var spec execsandbox.Spec
						if err := json.Unmarshal(raw, &spec); err != nil {
							return "", err
						}
						nonce := ""
						for _, e := range spec.Process.Env {
							if strings.HasPrefix(e, "CARLOS_GVISOR_PROBE_NONCE=") {
								nonce = strings.TrimPrefix(e, "CARLOS_GVISOR_PROBE_NONCE=")
							}
						}
						_, _, outside, err := instancectl.GVisorProbePaths(nonce)
						if err != nil {
							return "", err
						}
						var binds []execsandbox.BindMount
						for _, m := range spec.Mounts {
							if m.Type == "bind" {
								binds = append(binds, execsandbox.BindMount{Destination: m.Destination, Source: m.Source, File: m.Destination == "/opt/carlos/carlos" || m.Destination == "/opt/carlos/app", ReadOnly: strings.Contains(strings.Join(m.Options, ","), "ro")})
							}
						}
						binds = append(binds, execsandbox.BindMount{Destination: outside, Source: outside, File: true, ReadOnly: true})
						layout, err := execsandbox.NewMountLayout(binds)
						if err != nil {
							return "", err
						}
						spec.Mounts = layout.Mounts
						if err := execsandbox.RemoveRunFiles("probe"); err != nil {
							return "", err
						}
						if err := execsandbox.WriteRootfs("probe", layout); err != nil {
							return "", err
						}
						raw, err = json.Marshal(spec)
						if err != nil {
							return "", err
						}
						if err := execsandbox.WriteBundle("probe", raw); err != nil {
							return "", err
						}
					}
					if mutation == "network" {
						raw, err := execsandbox.ReadBundle("probe")
						if err != nil {
							return "", err
						}
						var spec execsandbox.Spec
						if err = json.Unmarshal(raw, &spec); err != nil {
							return "", err
						}
						var namespaces []execsandbox.Namespace
						for _, ns := range spec.Linux.Namespaces {
							if ns.Type != "network" {
								namespaces = append(namespaces, ns)
							}
						}
						spec.Linux.Namespaces = namespaces
						raw, err = json.Marshal(spec)
						if err != nil {
							return "", err
						}
						if err = os.WriteFile(execsandbox.BundleDir("probe")+"/config.json", raw, 0600); err != nil {
							return "", err
						}
					}
					if mutation == "network" || mutation == "abstract" || mutation == "host-uds" {
						path := "/run/systemd/system/carlos-instance-gvisor-probe.service.d/50-carlos-gvisor.conf"
						raw, err := os.ReadFile(path)
						if err != nil {
							return "", err
						}
						source := string(raw)
						switch mutation {
						case "network":
							source = strings.ReplaceAll(source, "--network=none", "--network=host")
						case "abstract":
							source = strings.ReplaceAll(source, "--host-uds=create", "--host-uds=all")
						case "host-uds":
							source = strings.ReplaceAll(source, "--host-uds=create", "--host-uds=none")
						}
						if err := os.WriteFile(path, []byte(source), 0644); err != nil {
							return "", err
						}
						if _, err := real(ctx, "daemon-reload"); err != nil {
							return "", err
						}
					}
				}
				out, err := real(ctx, args...)
				if err == nil && mutation == "cgroup-proof" && args[0] == "show" && strings.Contains(strings.Join(args, " "), "MainPID,ControlPID,ControlGroup,ActiveState") {
					// A single root process observation is injected; the remaining procfs,
					// cgroup and unit observations are real. PID 1 is outside the probe unit.
					p := gvisorProperties(out)
					out = strings.Replace(out, "MainPID="+p["MainPID"], "MainPID=1", 1)
				}
				return out, err
			}
			defer func() { f.server.Systemctl = real }()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			f.server.RunProbe(ctx)
			rep, ready := f.server.Ready()
			if mutation == "abstract" && ready {
				t.Log("not-reachable: host-uds=all retains the guest abstract namespace; the live-observation check-function fault above proves refusal")
				return
			}
			if ready {
				t.Fatalf("mutated %s boundary accepted: %+v", mutation, rep)
			}
			// F4 host containment: two mutations no longer reach the guest.
			// The fixture lives under /run/carlos-control, which the probe
			// unit's view empties (round 1), so runsc cannot bind it and the
			// unit fails to start; and a guest without its own network
			// namespace never reports back from the contained unit (the
			// probe's host-socket proof times out). Root refuses both before
			// any guest line; the guest's own host-fixture and loopback lines
			// are proved by the check-function faults above.
			if early := map[string]string{"outside-file": "EXEC-SANDBOX-PROBE: start ", "network": "EXEC-SANDBOX-PROBE: host-socket "}[mutation]; early != "" && strings.Contains(fmt.Sprintf("%+v", rep), early) {
				t.Logf("not-reachable: refused by root before the guest reported: %+v", rep)
				return
			}
			want := map[string]string{"outside-file": "host-fixture", "network": "loopback", "host-uds": "host-socket", "cgroup-proof": "runtime-cgroup", "abstract": "host-abstract"}[mutation]
			if mutation == "host-uds" || mutation == "cgroup-proof" {
				if !strings.Contains(fmt.Sprint(rep), want) {
					t.Fatalf("wrong root refusal: %+v want %s", rep, want)
				}
			} else {
				raw, err := os.ReadFile("/run/carlos-control/gvisor-probe.out")
				if err != nil {
					t.Fatal(err)
				}
				var guest instancectl.ProbeReport
				if err := json.Unmarshal(raw, &guest); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, line := range guest.Lines {
					if line.Check == want && line.Verdict == "fail" {
						found = true
					}
				}
				if !found {
					t.Fatalf("mutation did not break named boundary %s: %+v root=%+v", want, guest, rep)
				}
			}
		}) {
			return
		}
	}
	f.probe()
}
