package host

import (
	_ "embed"
	"slices"
	"strings"
	"testing"
)

//go:embed units/carlos-edge-group.conf
var edgeGroupShutdownDropIn string

func TestEdgeShutdownKeepsControlAvailable(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	names = append(names, "carlos-edge-group.conf")
	units := make(map[string]map[string][]string)
	for _, name := range names {
		props := make(map[string][]string)
		section := ""
		body := edgeGroupShutdownDropIn
		if name != "carlos-edge-group.conf" {
			body = readUnit(t, name)
		}
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if strings.HasPrefix(line, "[") {
				section = line
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			key = section + strings.TrimSpace(key)
			if strings.TrimSpace(value) == "" {
				delete(props, key)
			} else {
				props[key] = append(props[key], strings.Fields(value)...)
			}
		}
		units[name] = props
	}
	const edge = "carlos-edge.service"
	for key, values := range units["carlos-edge-group.conf"] {
		units[edge][key] = append(units[edge][key], values...)
	}
	delete(units, "carlos-edge-group.conf")
	for key, wants := range map[string][]string{
		"[Unit]Wants": {"network-online.target"},
		"[Unit]After": {"carlos-instance-control.service", "carlos-instance-control.socket", "dbus.service", "nftables.service"},
	} {
		for _, want := range wants {
			if !slices.Contains(units[edge][key], want) {
				t.Errorf("%s %s lacks %s", edge, key, want)
			}
		}
	}
	if got := units[edge]["[Service]TimeoutStopSec"]; len(got) != 1 || got[0] != "120" {
		t.Errorf("%s TimeoutStopSec = %v, want 120", edge, got)
	}
	const control = "carlos-instance-control.service"
	if got := units[control]["[Service]Restart"]; len(got) != 1 || got[0] != "on-failure" {
		t.Errorf("%s Restart = %v, want on-failure", control, got)
	}
	if got := units[control]["[Service]RestartSec"]; len(got) != 1 || got[0] != "1" {
		t.Errorf("%s RestartSec = %v, want 1", control, got)
	}
	// The probe at control start needs the edge's cgroup, so the agent
	// socket-activates control after the edge starts.
	for _, key := range []string{"[Unit]Wants", "[Unit]Requires"} {
		if slices.Contains(units[edge][key], control) {
			t.Errorf("%s must not add %s=%s: control's start probe needs the edge's cgroup", edge, key, control)
		}
	}
	if !slices.Contains(units[control]["[Unit]After"], "nftables.service") {
		t.Errorf("%s must order startup after nftables.service for hairpin recovery", control)
	}
	for _, key := range []string{"[Unit]Wants", "[Unit]Requires"} {
		if slices.Contains(units[control][key], "nftables.service") {
			t.Errorf("%s must not add %s=nftables.service on non-group boxes", control, key)
		}
	}

	after := make(map[string][]string)
	// nftables is supplied by the host and orders itself before network-pre.
	after["network-pre.target"] = append(after["network-pre.target"], "nftables.service")
	for name, props := range units {
		after[name] = append(after[name], props["[Unit]After"]...)
		for _, before := range props["[Unit]Before"] {
			after[before] = append(after[before], name)
		}
		template := strings.HasPrefix(name, "carlos-instance") && strings.Contains(name, "@")
		if template || name == "carlos-instance-control.service" {
			if slices.Contains(props["[Unit]Before"], edge) {
				t.Errorf("%s must not declare Before=%s", name, edge)
			}
		}
		if template {
			for _, key := range []string{"[Unit]BindsTo", "[Unit]After"} {
				if !slices.Contains(props[key], edge) {
					t.Errorf("%s lost %s=%s", name, key, edge)
				}
			}
		}
	}
	visited, visiting := make(map[string]bool), make(map[string]bool)
	var visit func(string, []string)
	visit = func(name string, path []string) {
		if visiting[name] {
			t.Errorf("embedded unit ordering cycle: %s", strings.Join(append(path, name), " -> "))
			return
		}
		if visited[name] {
			return
		}
		visiting[name] = true
		for _, dependency := range after[name] {
			visit(dependency, append(path, name))
		}
		visiting[name], visited[name] = false, true
	}
	for name := range after {
		visit(name, nil)
	}
}
