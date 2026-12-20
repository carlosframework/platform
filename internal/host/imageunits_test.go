package host

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/managedboot"
)

// imageUnitLines is a unit file's assignments, key to every value, comments and
// section headers left out.
func imageUnitLines(t *testing.T, name string) map[string][]string {
	t.Helper()
	raw, err := unitsFS.ReadFile("units/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return imageUnitAssignments(raw)
}

// imageUnitFile is imageUnitLines of a file on disk.
func imageUnitFile(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return imageUnitAssignments(raw)
}

func imageUnitAssignments(raw []byte) map[string][]string {
	lines := map[string][]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		lines[k] = append(lines[k], v)
	}
	return lines
}

func imageUnitOne(t *testing.T, lines map[string][]string, unit, key, want string) {
	t.Helper()
	if got := lines[key]; len(got) != 1 || got[0] != want {
		t.Errorf("%s: %s=%q, want exactly %q", unit, key, got, want)
	}
}

// Spec §8's limits, verbatim, on the worker: no network, no writable path,
// 512M, one CPU, nice 10, 10 s, and the db-read worker's sandbox with the
// helper's own file alone bound back in.
func TestImageUnitsCarryTheSpecLimits(t *testing.T) {
	t.Parallel()
	w := imageUnitLines(t, imageWorkerTemplate)
	for key, want := range map[string]string{
		"ExecStart":               "/var/lib/carlos-image/carlos-image",
		"BindReadOnlyPaths":       "/var/lib/carlos-image/carlos-image",
		"StandardInput":           "socket",
		"StandardOutput":          "socket",
		"DynamicUser":             "yes",
		"PrivateNetwork":          "yes",
		"RestrictAddressFamilies": "AF_UNIX",
		"ProtectSystem":           "strict",
		"NoNewPrivileges":         "yes",
		"CapabilityBoundingSet":   "",
		"MemoryDenyWriteExecute":  "yes",
		"MemoryMax":               "512M",
		"MemorySwapMax":           "0",
		"CPUQuota":                "100%",
		"TasksMax":                "8",
		"Nice":                    "10",
		"RuntimeMaxSec":           fmt.Sprint(int(imagewire.JobTimeout.Seconds())),
		"KillMode":                "control-group",
		"KillSignal":              "SIGKILL",
		"PrivateIPC":              "yes",
	} {
		imageUnitOne(t, w, imageWorkerTemplate, key, want)
	}
	for _, key := range []string{"ReadWritePaths", "StateDirectory", "RuntimeDirectory", "CacheDirectory", "LogsDirectory", "WorkingDirectory", "EnvironmentFile", "Environment"} {
		if _, ok := w[key]; ok {
			t.Errorf("%s: %s= gives the helper something to read or write", imageWorkerTemplate, key)
		}
	}
	// The db-read worker hides the same trees for the same reason: everything
	// that decodes tenant bytes sees none of the box. The helper hides more:
	// the temporary directories DynamicUser would make writable, and the
	// host's shared memory and message queues that PrivateDevices carries in.
	d := imageUnitLines(t, "carlos-dbread@.service")
	for _, key := range []string{"InaccessiblePaths", "SystemCallFilter", "ProtectProc", "ProcSubset", "ProtectControlGroups", "ProtectKernelTunables", "RestrictNamespaces"} {
		if !slices.Equal(w[key], d[key]) {
			t.Errorf("%s=%q, the db-read worker's is %q", key, w[key], d[key])
		}
	}
	if want := append(slices.Clone(d["TemporaryFileSystem"]), "/tmp:ro /var/tmp:ro /dev/shm:ro /dev/mqueue:ro"); !slices.Equal(w["TemporaryFileSystem"], want) {
		t.Errorf("TemporaryFileSystem=%q, want %q", w["TemporaryFileSystem"], want)
	}

	s := imageUnitLines(t, imageSocketUnit)
	for key, want := range map[string]string{
		"ListenStream": imageHelperSocket,
		"SocketUser":   "carlos",
		"SocketGroup":  "carlos",
		"SocketMode":   "0600",
		// A directory systemd makes, tmpfiles not having made it, is
		// root:root 0750: the agent cannot dial, so the box does not arm.
		"DirectoryMode":  "0750",
		"Accept":         "yes",
		"MaxConnections": strings.TrimSuffix(strings.TrimPrefix(imageSocketDefault, "MaxConnections="), "\n"),
		// systemd's trigger limit would fail the socket for good on a burst
		// of short jobs; MaxConnections and admission bound the work.
		"TriggerLimitIntervalSec": "0",
	} {
		imageUnitOne(t, s, imageSocketUnit, key, want)
	}
	e := imageUnitLines(t, imageEnsureUnit)
	imageUnitOne(t, e, imageEnsureUnit, "ExecStart", "/opt/carlos/carlos system image-ensure")
	imageUnitOne(t, e, imageEnsureUnit, "User", "root")
	// image-ensure makes the helper's directory once it has decided this is
	// no group box, so systemd makes nothing before it, and nothing in the
	// unit decides by the marker alone: a managed box ignores a stray one.
	imageUnitOne(t, e, imageEnsureUnit, "ProtectSystem", "strict")
	imageUnitOne(t, e, imageEnsureUnit, "ReadWritePaths", filepath.Dir(imageHelperDir))
	for key, values := range e {
		if strings.HasSuffix(key, "Directory") && key != "WorkingDirectory" {
			t.Errorf("%s: %s=%q makes state before image-ensure decides", imageEnsureUnit, key, values)
		}
		for _, v := range values {
			if strings.Contains(v, hostenv.GroupConfigPath) {
				t.Errorf("%s: %s=%q decides by the group marker", imageEnsureUnit, key, v)
			}
		}
	}
	// Neither is enabled for a boot: the edge pulls the installer, and only
	// the installer starts the socket.
	for _, name := range []string{imageSocketUnit, imageEnsureUnit} {
		if _, ok := imageUnitLines(t, name)["WantedBy"]; ok {
			t.Errorf("%s has an [Install] section", name)
		}
	}
	if !slices.Contains(imageUnitLines(t, "carlos-edge.service")["Wants"], imageEnsureUnit) {
		t.Errorf("carlos-edge.service does not want %s", imageEnsureUnit)
	}
}

// The adopt pass installs the helper's units, and a managed box classifies
// them: the socket and installer are maintenance, each worker waits for
// admission like the db-read worker.
func TestImageUnitsAreInstalledAndClassified(t *testing.T) {
	t.Parallel()
	for _, u := range []string{imageEnsureUnit, imageSocketUnit, imageWorkerTemplate} {
		if !slices.Contains(systemUnitFiles, u) {
			t.Errorf("%s is not one of the adopt pass's units", u)
		}
		if slices.Contains(ensureSystemArmed, u) {
			t.Errorf("%s is armed by the adopt pass; only image-ensure starts the socket", u)
		}
	}
	gated, err := managedboot.GatedUnits([]string{imageEnsureUnit, imageSocketUnit, imageWorkerTemplate}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gated, []string{imageWorkerTemplate}) {
		t.Fatalf("gated %v, want only %s", gated, imageWorkerTemplate)
	}
}

// The socket admits exactly the jobs the edge admits: its MaxConnections is
// SlotsFrom over the same host.env, read as systemd reads the agent's.
func TestImageSocketMaxConnectionsIsTheSlotCount(t *testing.T) {
	t.Parallel()
	raw, err := unitsFS.ReadFile("units/" + imageSocketUnit)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), imageSocketDefault) {
		t.Fatalf("the shipped socket has no %q line to render", imageSocketDefault)
	}
	fallback := imagewire.SlotsFrom(func(string) string { return "" }, imageSlotsCPU())
	dir := t.TempDir()
	for env, want := range map[string]int{
		"CARLOS_IMAGE_SLOTS=3\n":     3,
		"CARLOS_IMAGE_SLOTS=\"5\"\n": 5,
		"# CARLOS_IMAGE_SLOTS=9\n":   fallback,
		"CARLOS_IMAGE_SLOTS=0\n":     fallback,
		"CARLOS_IMAGE_SLOTS=many\n":  fallback,
		"":                           fallback,
		"CARLOS_ASSET_CACHE=1\nCARLOS_IMAGE_SLOTS=2\n": 2,
	} {
		path := filepath.Join(dir, "host.env")
		if err := os.WriteFile(path, []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := readClaimUnitSettings(path)
		if err != nil {
			t.Fatalf("%q: %v", env, err)
		}
		agent := imagewire.SlotsFrom(sandboxEnvironmentValues([]byte(env)), imageSlotsCPU())
		got := string(claimUnitContent(imageSocketUnit, raw, cfg))
		line := fmt.Sprintf("\nMaxConnections=%d\n", want)
		if !strings.Contains(got, line) || strings.Count(got, "MaxConnections=") != 1 || agent != want {
			t.Errorf("host.env %q: rendered\n%s\nwant %q (the agent counts %d)", env, got, line, agent)
		}
	}
	// No host.env read: the shipped 1, whatever the line said before, so a
	// socket staged elsewhere never keeps another box's count.
	staged := strings.Replace(string(raw), imageSocketDefault, "MaxConnections=4\n", 1)
	for _, content := range []string{string(raw), staged} {
		if got := string(claimUnitContent(imageSocketUnit, []byte(content), claimUnitSettings{})); !strings.Contains(got, "\nMaxConnections=1\n") || strings.Count(got, "MaxConnections=") != 1 {
			t.Errorf("no settings: rendered\n%s", got)
		}
	}
	if got := string(claimUnitContent(imageSocketUnit, []byte(staged), claimUnitSettings{imageSlots: 2})); !strings.Contains(got, "\nMaxConnections=2\n") {
		t.Errorf("a staged 4 on a box of 2: rendered\n%s", got)
	}
	// A line the strict claim settings refuse, elsewhere in host.env, does
	// not change the count: systemd reads the agent's slots all the same.
	path := filepath.Join(dir, "host.env")
	if err := os.WriteFile(path, []byte("CARLOS_IMAGE_SLOTS=1\nCARLOS_HOST_CLAIM=on \\\n  still\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := readClaimUnitSettings(path); err == nil || cfg.imageSlots != 1 {
		t.Errorf("a refused line: %d slots, %v; want 1 and the refusal", cfg.imageSlots, err)
	}
	if cfg, err := readClaimUnitSettings(filepath.Join(dir, "none")); err != nil || cfg.imageSlots != 0 {
		t.Errorf("no host.env: %d slots, %v; want none to trust", cfg.imageSlots, err)
	}
	// Other units are not touched by the render.
	worker, _ := unitsFS.ReadFile("units/" + imageWorkerTemplate)
	if got := claimUnitContent(imageWorkerTemplate, worker, claimUnitSettings{imageSlots: 3}); string(got) != string(worker) {
		t.Errorf("the render changed %s", imageWorkerTemplate)
	}
}

// System apply stages a release's units from a root with no host.env, and
// an older carlos copies what it staged; the socket installed on the box has
// the box's own count all the same, rendered from the box's host.env when
// the units are installed.
func TestApplyRendersTheImageSocketForTheBox(t *testing.T) {
	cpu := imageSlotsCPU
	imageSlotsCPU = func() int { return 8 }
	t.Cleanup(func() { imageSlotsCPU = cpu })
	t.Setenv("CARLOS_HOST_CLAIM", "")
	for env, want := range map[string]string{"CARLOS_IMAGE_SLOTS=1\n": "1", "CARLOS_IMAGE_SLOTS=6\n": "6", "CARLOS_ASSET_CACHE=1\n": "4"} {
		stage := t.TempDir()
		if err := bootstrap(stage, nil); err != nil {
			t.Fatal(err)
		}
		staged := imageUnitFile(t, filepath.Join(stage, "etc/systemd/system", imageSocketUnit))
		if got := staged["MaxConnections"]; !slices.Equal(got, []string{"1"}) {
			t.Fatalf("staged MaxConnections=%q, want the shipped 1, which an older copier installs", got)
		}
		f := newApplyFixture(t, "stable", "v1.0.0")
		if err := os.MkdirAll(filepath.Join(f.a.etcDir, "carlos"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "host.env"), []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
			t.Fatal(err)
		}
		installed := imageUnitFile(t, filepath.Join(f.a.etcDir, "systemd/system", imageSocketUnit))
		if got := installed["MaxConnections"]; !slices.Equal(got, []string{want}) {
			t.Errorf("host.env %q on 8 CPUs: installed MaxConnections=%q, want %s", env, got, want)
		}
	}
}

// Bootstrap that cannot take a claim line in host.env still renders the
// socket with the slot count the agent reads, and the control unit as it
// would with no settings.
func TestBootstrapKeepsTheSlotsPastARefusedLine(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc", "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := "CARLOS_IMAGE_SLOTS=6\nCARLOS_HOST_CLAIM=on \\\n  still\n"
	if err := os.WriteFile(filepath.Join(root, "etc", "carlos", "host.env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap(root, nil); err != nil {
		t.Fatal(err)
	}
	if got := imageUnitFile(t, filepath.Join(root, "etc/systemd/system", imageSocketUnit))["MaxConnections"]; !slices.Equal(got, []string{"6"}) {
		t.Errorf("MaxConnections=%q, want 6", got)
	}
	control, err := os.ReadFile(filepath.Join(root, "etc/systemd/system", claimControlUnit))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	if string(control) != string(legacy) {
		t.Error("the control unit is not the one bootstrap writes with no settings")
	}
}

// Root binds and chowns the socket by its path, so no directory on the way to
// it may be one the agent can write: the socket's directory is root's own,
// beside /run/carlos rather than under it (Astra, branch review R1 P1-2),
// made by tmpfiles as the mailer's is. Every instance template hides it
// (TestPusherPathsHiddenFromEveryTenantTemplate checks it).
func TestImageSocketDirectoryIsRoots(t *testing.T) {
	t.Parallel()
	dir := filepath.Dir(imageHelperSocket)
	if dir != "/run/carlos-image" || filepath.Dir(dir) != "/run" {
		t.Fatalf("the socket is in %s, want a directory of its own directly under /run", dir)
	}
	if want := "d " + dir + " 0750 root " + serviceUser + " -\n"; !strings.Contains(tmpfilesConf, want) {
		t.Errorf("tmpfiles does not make %s root's: want the line %q", dir, want)
	}
	for _, line := range strings.Split(tmpfilesConf, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[1] == dir && f[0] != "d" {
			t.Errorf("tmpfiles also says %q", line)
		}
	}
}
