package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

func TestDemoPolicyMergedMountPaths(t *testing.T) {
	root := t.TempDir()
	if err := installDemoUnits(root, demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	// Discover the installed drop-ins so adding another covered template also
	// adds it to this check. Generations need their real per-start drop-in.
	paths, err := filepath.Glob(filepath.Join(root, "etc/systemd/system/*.service.d/90-carlos-demo.conf"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("demo drop-ins: %v %v", paths, err)
	}
	for _, path := range paths {
		unit := strings.TrimSuffix(filepath.Base(filepath.Dir(path)), ".d")
		t.Run(unit, func(t *testing.T) {
			raw, err := unitsFS.ReadFile("units/" + unit)
			if err != nil {
				t.Fatal(err)
			}
			drop, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			const host = "shop.example.com"
			key := provision.InstanceID(host)
			generation := ""
			if unit == "carlos-instance-gen@.service" {
				key = instancectl.GenKey(host, 7)
				small, _ := cgroup.SizeByName("small")
				generation = instancectl.GenDropIn(host, 7, small.Limit)
			}
			template := strings.NewReplacer("%I", key, "%i", key).Replace(string(raw))
			for _, problem := range demoHiddenRequiredPaths(template, generation, string(drop)) {
				t.Error(problem)
			}
		})
	}
}

// This checks the simple unquoted path syntax used by the embedded units,
// including list resets across drop-ins. It is not a systemd parser: the
// gated real-unit witness remains the proof of namespace setup.
func demoHiddenRequiredPaths(parts ...string) []string {
	values := map[string][]string{}
	for _, part := range parts {
		service := false
		for _, line := range strings.Split(part, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				service = line == "[Service]"
				continue
			}
			if !service || line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			if value == "" && (key == "BindPaths" || key == "BindReadOnlyPaths") {
				values["BindPaths"], values["BindReadOnlyPaths"] = nil, nil
			}
			if value == "" || key == "WorkingDirectory" || strings.HasPrefix(key, "Standard") {
				values[key] = nil
			}
			values[key] = append(values[key], strings.Fields(value)...)
		}
	}
	within := func(path, parent string) bool { return path == parent || strings.HasPrefix(path, parent+"/") }
	var mounts, binds []string
	for _, value := range values["TemporaryFileSystem"] {
		mounts = append(mounts, strings.SplitN(value, ":", 2)[0])
	}
	for _, key := range []string{"BindPaths", "BindReadOnlyPaths"} {
		for _, value := range values[key] {
			// Optional sources do not prove their destination exists.
			if strings.HasPrefix(value, "-") {
				continue
			}
			fields := strings.Split(value, ":")
			dest := fields[0]
			if len(fields) > 1 {
				dest = fields[1]
			}
			binds = append(binds, dest)
		}
	}
	var problems []string
	for key, paths := range values {
		switch key {
		case "TemporaryFileSystem", "BindPaths", "BindReadOnlyPaths":
			// Mount targets are created; bind sources are opened on the host.
			continue
		case "StandardInput", "StandardOutput", "StandardError", "EnvironmentFile":
			// systemd opens these on the host before entering the namespace.
			continue
		}
		for i, path := range paths {
			if strings.HasPrefix(key, "Exec") && i != 0 {
				continue
			}
			if strings.HasPrefix(path, "-") {
				continue
			}
			// These directory names are relative to systemd's fixed roots.
			// Neither template uses them. Flag future additions beneath tmpfs
			// for an explicit bind/namespace audit, rather than assuming one.
			switch key {
			case "RuntimeDirectory":
				path = "/run/" + path
			case "StateDirectory":
				path = "/var/lib/" + path
			case "CacheDirectory":
				path = "/var/cache/" + path
			case "LogsDirectory":
				path = "/var/log/" + path
			case "ConfigurationDirectory":
				path = "/etc/" + path
			}
			if !strings.HasPrefix(path, "/") {
				continue
			}
			path = filepath.Clean(path)
			hiddenBy := ""
			for _, mount := range mounts {
				if within(path, mount) && len(mount) > len(hiddenBy) {
					hiddenBy = mount
				}
			}
			if hiddenBy == "" || path == hiddenBy {
				continue
			}
			restored := false
			for _, bind := range binds {
				if within(path, bind) && within(bind, hiddenBy) {
					restored = true
				}
			}
			if !restored {
				problems = append(problems, fmt.Sprintf("%s=%s requires a path hidden by TemporaryFileSystem=%s", key, path, hiddenBy))
			}
		}
	}
	return problems
}

func TestDemoPolicyMountPathGuard(t *testing.T) {
	const base = "[Service]\nTemporaryFileSystem=/run:ro /var:ro\nBindPaths=/run/carlos/instances/shop\n"
	for _, directive := range []string{
		"InaccessiblePaths=/run/carlos-control", "ReadWritePaths=/run/missing", "ReadOnlyPaths=/var/missing",
		"WorkingDirectory=/run/missing", "ExecStart=/run/missing", "ExecStopPost=/run/missing",
		"RuntimeDirectory=missing", "LogsDirectory=missing", "StateDirectory=missing", "CacheDirectory=missing",
		"BindPaths=\nReadWritePaths=/run/carlos/instances/shop",
		"BindReadOnlyPaths=\nReadWritePaths=/run/carlos/instances/shop",
		"BindPaths=-/run/optional\nReadWritePaths=/run/optional",
		"TemporaryFileSystem=/run/carlos/instances/shop/hidden:ro\nReadWritePaths=/run/carlos/instances/shop/hidden/missing",
	} {
		if problems := demoHiddenRequiredPaths(base, "[Service]\n"+directive); len(problems) == 0 {
			t.Errorf("missed hidden required path: %s", directive)
		}
	}
	const safe = "[Service]\nInaccessiblePaths=/run/missing\nInaccessiblePaths=\nInaccessiblePaths=-/run/missing /etc/carlos\nReadWritePaths=/run/carlos/instances/shop\nReadOnlyPaths=/runtime/visible\nStandardOutput=file:/run/carlos/logs/shop.sock\nBindReadOnlyPaths=/run/carlos-control/exe/shop:/opt/carlos/app\n"
	if problems := demoHiddenRequiredPaths(base, safe); len(problems) != 0 {
		t.Fatal(problems)
	}
}
