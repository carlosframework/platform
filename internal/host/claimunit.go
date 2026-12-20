package host

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/imagewire"
)

const claimControlUnit = "carlos-instance-control.service"

var claimBootstrapHostEnv = "/etc/carlos/host.env"
var readClaimUnitFile = os.ReadFile

const claimControlEnvironment = "EnvironmentFile=-/etc/carlos/host.env\n"
const claimControlMarker = "# Carlos claim/demo control rendering\n"
const claimControlUnset = "UnsetEnvironment=CARLOS_HOST_CLAIM\n"

// claimControlMemoryMax is the shipped control unit's memory line (#1291).
// The demo build worker and claim mode replace it; TestClaimUnitAnchors*
// fails if the unit's line and this constant ever drift apart.
const claimControlMemoryMax = "MemoryMax=256M\n"

// claimControlMemoryLines are the memory lines the renderer replaces: this
// build's and v0.40.1's 64M. system apply renders the candidate's staged
// template with the installed binary's renderer, so a rollback hands this
// renderer the 64M template. On upgrade an older updater looks only for
// 64M and leaves 256M as is (claims lose GOMEMLIMIT, a build worker its
// 1 GiB): transient, as the new binary's adopt pass (ensureSystemUnits)
// re-renders, sees the difference and rewrites and restarts control (#1291).
var claimControlMemoryLines = []string{claimControlMemoryMax, "MemoryMax=64M\n"}

func replaceClaimControlMemory(content []byte, with string) []byte {
	for _, line := range claimControlMemoryLines {
		if bytes.Contains(content, []byte(line)) {
			return bytes.Replace(content, []byte(line), []byte(with), 1)
		}
	}
	return content
}

// Older rendered units have state directories but no explicit marker.
func claimControlRendered(content []byte) bool {
	lines := append([]byte("\n"), content...)
	for _, line := range []string{claimControlMarker, "StateDirectory=carlos-claims\n", "StateDirectory=carlos-demo-snapshots\n"} {
		if bytes.Contains(lines, []byte("\n"+line)) {
			return true
		}
	}
	return false
}

type claimUnitSettings struct {
	// imageSlots is the box's image helper slot count (imagewire.SlotsFrom),
	// rendered into the helper socket's MaxConnections.
	imageSlots int
	sandbox    execsandbox.Effective
	demo       demo.Config
	enabled    bool
	rootRetry  bool
	data, opt  string
}

func readClaimUnitSettings(path string) (settings claimUnitSettings, readErr error) {
	values := map[string]string{"CARLOS_EXEC_SANDBOX": "", "CARLOS_HOST_CLAIM": "", "CARLOS_DATA_DIR": "", "CARLOS_OPT_DIR": "", "CARLOS_DEMO_BOX": "", "CARLOS_DEMO_ACCOUNT": "", "CARLOS_DEMO_FLEET": "", "CARLOS_DEMO_DOMAIN": "", "CARLOS_DEMO_BUILD_WORKER": "", "CARLOS_DEMO_BUILD_CONCURRENCY": "", "CARLOS_DEMO_TOOLCHAIN_DIR": ""}
	raw, err := readClaimUnitFile(path)
	// The image helper's slot count is read as systemd reads the agent's
	// EnvironmentFile, so the socket admits exactly as many jobs as the
	// agent does. It is none of the strictly parsed keys below and comes
	// through their refusals: a line they cannot take elsewhere in the file
	// must not leave the socket at another count than the agent's. An odd
	// value falls back to the default, as SlotsFrom does for the agent; no
	// file to read leaves it 0 (claimUnitContent).
	imageSlots := 0
	if err == nil {
		imageSlots = imagewire.SlotsFrom(sandboxEnvironmentValues(raw), imageSlotsCPU())
	}
	defer func() {
		settings.imageSlots = imageSlots
		if readErr != nil && demoBoxSettingPresent(raw) {
			readErr = fmt.Errorf("%w: %v", demo.ErrConfig, readErr)
		}
	}()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return claimUnitSettings{}, err
	}
	if err == nil {
		// The installed EnvironmentFile is authoritative, including absent keys.
		// Never execute it as shell code. Refuse unsupported syntax for these
		// three settings rather than render permissions for a different value.
		for key := range values {
			values[key] = ""
		}
		scan := bufio.NewScanner(bytes.NewReader(raw))
		for scan.Scan() {
			line := strings.TrimSpace(scan.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			key, v, ok := strings.Cut(line, "=")
			key = strings.TrimSpace(key)
			v = strings.TrimSpace(v)
			if !ok {
				continue
			}
			if strings.HasSuffix(v, `\`) || (len(v) > 0 && (v[0] == '"' || v[0] == '\'') && (len(v) < 2 || v[len(v)-1] != v[0])) {
				return claimUnitSettings{}, errors.New("unsupported multiline host unit setting")
			}
			if _, known := values[key]; !known {
				continue
			}
			v = strings.TrimSpace(v)
			if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
				v = v[1 : len(v)-1]
			}
			if strings.ContainsAny(v, "\\\"'\x00\r\n") {
				return claimUnitSettings{}, fmt.Errorf("unsupported host unit setting %s", key)
			}
			values[key] = v
		}
		if err := scan.Err(); err != nil {
			return claimUnitSettings{}, err
		}
	}
	cfg := claimUnitSettings{enabled: hostwrite.Enabled(func(k string) string { return values[k] }), data: values["CARLOS_DATA_DIR"], opt: values["CARLOS_OPT_DIR"]}
	cfg.demo, err = demo.BoxConfig(func(k string) string { return values[k] })
	if err != nil {
		return claimUnitSettings{}, err
	}
	if values["CARLOS_DEMO_BUILD_WORKER"] != "" {
		worker, e := demo.LoadConfig(func(k string) string { return values[k] })
		if e != nil || !cfg.demo.BoxMode() || cfg.enabled {
			return claimUnitSettings{}, demo.ErrConfig
		}
		cfg.demo.BuildWorker, cfg.demo.BuildConcurrency, cfg.demo.ToolchainDir = worker.BuildWorker, worker.BuildConcurrency, worker.ToolchainDir
		if cfg.demo.BuildWorker {
			_, cfg.sandbox, err = execsandbox.ResolveFromEnv(func(k string) string { return values[k] })
			if err != nil {
				return claimUnitSettings{}, err
			}
		}
	}
	if cfg.data == "" {
		cfg.data = "/data"
	}
	if cfg.opt == "" {
		cfg.opt = "/opt/carlos"
	}
	if cfg.enabled {
		for _, p := range []string{cfg.data, cfg.opt} {
			if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" || strings.ContainsAny(p, "\x00\r\n") {
				return claimUnitSettings{}, errors.New("invalid claim unit root")
			}
		}
	}
	if cfg.enabled {
		cfg.rootRetry, err = prepareRootRetryUnitDirectory()
		if err != nil {
			return claimUnitSettings{}, err
		}
	}
	return cfg, nil
}

// imageSlotsCPU is the box's vCPU count for the image helper's slots, as
// the agent counts it; a seam for tests.
var imageSlotsCPU = runtime.NumCPU

// imageSocketDefault is the helper socket's shipped MaxConnections line.
// TestImageSocketMaxConnectionsIsTheSlotCount fails if the unit's line and
// this constant drift apart.
const imageSocketDefault = "MaxConnections=1\n"

// imageSocketLine is the socket's MaxConnections line, whatever it says.
var imageSocketLine = regexp.MustCompile(`(?m)^MaxConnections=.*$`)

func claimUnitContent(name string, content []byte, cfg claimUnitSettings) []byte {
	if name == imageSocketUnit {
		// The line is replaced whatever it says, so a socket staged from
		// another root's host.env is rendered for this box. With no host.env
		// read there is no count to trust, and the socket gets the shipped
		// 1: fewer jobs than the edge may expect, never more.
		slots := cfg.imageSlots
		if slots < 1 {
			slots = 1
		}
		return imageSocketLine.ReplaceAll(content, []byte(fmt.Sprintf("MaxConnections=%d", slots)))
	}
	if name == "carlos-demo-builds.slice" && cfg.demo.BuildWorker {
		family := execsandbox.FamilySystemd
		if cfg.sandbox == execsandbox.EffectiveGVisor {
			family = execsandbox.FamilyGVisor
		}
		p := demobuild.SlicePropertiesFor(cfg.demo.BuildConcurrency, family)
		return []byte(fmt.Sprintf("[Unit]\nDescription=carlos offline demo build budget\n\n[Slice]\nMemoryMax=%d\nMemorySwapMax=0\nTasksMax=%d\nCPUQuota=%d%%\nCPUWeight=10\n", p["MemoryMax"], p["TasksMax"], p["CPUQuota"]))
	}
	if name != claimControlUnit {
		return content
	}
	if cfg.enabled || cfg.demo.BoxMode() {
		content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\n"+claimControlMarker), 1)
	}
	if cfg.enabled {
		content = bytes.ReplaceAll(content, []byte(claimControlUnset), nil)
	}
	if cfg.demo.BoxMode() {
		// Retain snapshot recovery on demo boxes even with admission off.
		content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\nStateDirectory=carlos-demo-snapshots\nStateDirectoryMode=0700\n"), 1)
	}
	if !cfg.enabled {
		if cfg.demo.BoxMode() {
			// systemd creates this root-owned directory before mounting writable
			// paths, including on boxes that have never written release state.
			content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\nStateDirectory=carlos-release/private\nStateDirectoryMode=0700\n"), 1)
			content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\nReadWritePaths=/data /run/carlos/instances /opt/carlos/live /opt/carlos/versions /var/lib/carlos-release/private\n"), 1)
			if cfg.demo.BuildWorker {
				content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\nStateDirectory=carlos-demo-builds\nStateDirectoryMode=0700\nReadWritePaths=/var/lib/carlos-demo-builds\n"), 1)
				content = replaceClaimControlMemory(content, "MemoryMax=1073741824\nEnvironment=GOMEMLIMIT=768MiB\n")
			}
			return content
		}
		return content
	}
	quote := func(p string) string {
		if !strings.ContainsAny(p, " \t%\\\"") {
			return p
		}
		return strconv.Quote(strings.ReplaceAll(p, "%", "%%"))
	}
	roots := []string{"/run/carlos-control", "/run/carlos", "/var/lib/carlos-claims", rootReleasePrivate, "/run/systemd/system", cfg.data, cfg.opt, "/etc/systemd/system", "/sys/fs/cgroup"}
	if cfg.rootRetry {
		roots = append(roots, rootRetryProjection)
	}
	for i, p := range roots {
		roots[i] = quote(p)
	}
	content = bytes.Replace(content, []byte("[Service]\n"), []byte("[Service]\nStateDirectory=carlos-claims\nStateDirectoryMode=0700\n"), 1)
	content = bytes.Replace(content, []byte("ReadWritePaths=/run/carlos-control /run/systemd/system\n"), []byte("ReadWritePaths="+strings.Join(roots, " ")+"\n"), 1)
	// The base unit's families carry AF_NETLINK for the edge fence (#990);
	// claim mode keeps it (the fence is off in claim mode) and adds IP.
	content = bytes.Replace(content, []byte("RestrictAddressFamilies=AF_UNIX AF_NETLINK\n"), []byte("RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET AF_INET6\n"), 1)
	// Claim mode adds the root journal service, the offline legacy migration
	// (up to 16 MiB of decoded, validated and re-marshalled rows) and the AWS
	// fence pass to this process. GOMEMLIMIT makes the collector work before
	// the 256M cap.
	return replaceClaimControlMemory(content, claimControlMemoryMax+"Environment=GOMEMLIMIT=192MiB\n")
}

func claimControlChanged(before, after []byte) bool {
	return !bytes.Equal(before, after) && (claimControlRendered(before) || claimControlRendered(after))
}

func restartClaimControl(path string, before, after []byte, systemctl func(...string) (string, error)) error {
	if !claimControlChanged(before, after) {
		return nil
	}
	if _, err := systemctl("try-restart", claimControlUnit); err != nil {
		// Restore the old bytes so the next repair still sees a change.
		var restore error
		if before == nil {
			restore = os.Remove(path)
		} else {
			restore = writeFileDurable(path, before, 0644)
		}
		_, reload := systemctl("daemon-reload")
		return errors.Join(err, restore, reload)
	}
	return nil
}

// A parse failure must not silently disable an explicitly configured box.
// Scan assignments separately so a later switch still counts after an error.
func demoBoxSettingPresent(raw []byte) bool {
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "CARLOS_DEMO_BOX" && strings.Trim(strings.TrimSpace(value), "\"'") != "" {
			return true
		}
	}
	return false
}
