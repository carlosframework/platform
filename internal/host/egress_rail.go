package host

// The wholly-nested rail's root-controlled evidence (#328, final review F2).
// The registry rows boxWhollyNested reads are the agent's records, and a
// flat tenant runs as the agent's user, so it can rewrite them: remove its
// own row, or give a nested host an allow. Changing a row does not stop a
// process that is running. So before any allow is honoured, root looks at
// what it can trust and a tenant of the agent's user cannot rewrite:
//
//   - systemd's unit table (one batched systemctl show): every running
//     service whose User resolves to the agent's user, other than the
//     platform's own units, makes the box not wholly nested;
//   - the agent's delegated cgroup subtree (cgroupfs, under the ControlGroup
//     systemd gives carlos-edge.service): flat exec children and sidecar
//     members run in carlos-exec@ cgroups there, so any populated cgroup
//     other than the agent's own leaf makes the box not wholly nested;
//   - registry.db, its journal files and its directory: group- or
//     world-writable lets a user other than the agent write the rows.
//
// The registry-row check stays as a further refusal (registrySource.policyFrom).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// agentUnit is the agent's own service: the edge, which runs as the agent's
// user and whose delegated subtree holds the flat processes.
const agentUnit = "carlos-edge.service"

// railShowArgs is the rail's one batched read of systemd's unit table:
// every loaded service's name, state, user and cgroup. The pattern is a
// constant; nothing from the registry reaches systemctl here.
var railShowArgs = []string{"show", "-p", "Id,ActiveState,User,DynamicUser,ControlGroup", "*.service"}

// railService is one service as railShowArgs prints it.
type railService struct {
	id, active, user, dynamic, controlGroup string
}

// railEvidence reads the rail's evidence on this box. cgroupRoot is
// /sys/fs/cgroup in production; dataDir holds registry.db.
type railEvidence struct {
	cgroupRoot string
	dataDir    string
	systemctl  func(context.Context, ...string) (string, error)
	lookupUID  func(name string) (uid string, found bool, err error)
}

// check is true when the evidence shows no process of the agent's user
// outside the agent itself and the nested units, and no other user able to
// write the registry; reason names the first thing that is not so, or what
// could not be read (which counts against the box).
func (r railEvidence) check(ctx context.Context) (ok bool, reason string) {
	out, err := r.systemctl(ctx, railShowArgs...)
	if err != nil {
		return false, fmt.Sprintf("the box's running services could not be read: %s: %v", strings.TrimSpace(out), err)
	}
	services, err := parseRailServices(out)
	if err != nil {
		return false, "the box's running services could not be read: " + err.Error()
	}
	lookup := cachedLookup(r.lookupUID)
	var agentCgroup string
	for _, svc := range services {
		if svc.id == agentUnit {
			agentCgroup = svc.controlGroup
		}
		if !railRunning(svc.active) || platformService(svc.id) {
			continue
		}
		asAgent, err := userIsAgent(svc.user, svc.dynamic, lookup)
		if err != nil {
			return false, fmt.Sprintf("%s is running, and its user could not be read: %v", svc.id, err)
		}
		if asAgent {
			return false, fmt.Sprintf("%s is running as the agent's user", svc.id)
		}
	}
	if agentCgroup != "" {
		if reason, err := agentSubtreeOthers(r.cgroupRoot, agentCgroup); err != nil {
			return false, "the agent's cgroup could not be read: " + err.Error()
		} else if reason != "" {
			return false, reason
		}
	}
	if reason, err := registryWritableByOthers(r.dataDir); err != nil {
		return false, "the registry's permissions could not be read: " + err.Error()
	} else if reason != "" {
		return false, reason
	}
	return true, ""
}

// parseRailServices reads railShowArgs' output: one block per unit, the
// blocks separated by a blank line, each with all five properties. A block
// missing one, or a line that is not a property, is an error.
func parseRailServices(out string) ([]railService, error) {
	var services []railService
	for _, block := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		props := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				return nil, fmt.Errorf("systemctl show printed %q", line)
			}
			props[k] = v
		}
		for _, k := range []string{"Id", "ActiveState", "User", "DynamicUser", "ControlGroup"} {
			if _, ok := props[k]; !ok {
				return nil, fmt.Errorf("systemctl show printed a unit without %s: %q", k, block)
			}
		}
		if props["Id"] == "" {
			return nil, fmt.Errorf("systemctl show printed a unit with no name: %q", block)
		}
		services = append(services, railService{id: props["Id"], active: props["ActiveState"], user: props["User"],
			dynamic: props["DynamicUser"], controlGroup: props["ControlGroup"]})
	}
	return services, nil
}

// railRunning is whether a service in this ActiveState may have processes:
// every state but inactive and failed, an unknown one included.
func railRunning(active string) bool { return active != "inactive" && active != "failed" }

// platformService is whether name is one of the platform's own services,
// installed by root from the units bootstrap embeds (unitsFS): a fixed
// unit, or an instance of a template ("carlos-instance@<id>.service" of
// carlos-instance@.service). Only root installs units, so a tenant cannot
// take one of these names. Those that run as the agent's user are the agent
// itself (carlos-edge.service, whose flat children agentSubtreeOthers
// reads), the nested instance templates and the probe (each sandboxed away
// from /data/registry.db: TemporaryFileSystem=/data:ro), and platform
// programs (litestream, relay, the verify timers).
func platformService(name string) bool {
	fixed, templates := platformServiceNames()
	if slices.Contains(fixed, name) {
		return true
	}
	for _, prefix := range templates {
		if inst, ok := strings.CutPrefix(name, prefix); ok && strings.HasSuffix(inst, ".service") && inst != ".service" {
			return true
		}
	}
	return false
}

// platformServiceNames is unitsFS's services: fixed names, and each
// template's "<name>@" prefix.
var platformServiceNames = sync.OnceValues(func() (fixed, templates []string) {
	names, err := unitNames()
	if err != nil {
		return nil, nil // nothing is exempt: the rail fails closed
	}
	for _, n := range names {
		if !strings.HasSuffix(n, ".service") {
			continue
		}
		if prefix, ok := strings.CutSuffix(n, "@.service"); ok {
			templates = append(templates, prefix+"@")
		} else {
			fixed = append(fixed, n)
		}
	}
	return fixed, templates
})

// cachedLookup answers each name once per rail read.
func cachedLookup(lookup func(string) (string, bool, error)) func(string) (string, bool, error) {
	type answer struct {
		uid   string
		found bool
		err   error
	}
	seen := map[string]answer{}
	return func(name string) (string, bool, error) {
		if a, ok := seen[name]; ok {
			return a.uid, a.found, a.err
		}
		uid, found, err := lookup(name)
		seen[name] = answer{uid, found, err}
		return uid, found, err
	}
}

// registryWritableByOthers reports, as a reason, registry.db, any of its
// journal files that exist, or its directory being group- or
// world-writable: a user other than the agent could then write the rows.
// A fresh bootstrap makes /data 0750 and registry.db 0640.
//
// Each path is read with Lstat and a symbolic link is refused outright
// (census hardening): the journal files may be absent, so the agent could
// create one as a link, and following it would report another file's mode
// bits back to the agent.
func registryWritableByOthers(dataDir string) (string, error) {
	base := filepath.Join(dataDir, "registry.db")
	for _, p := range []string{dataDir, base, base + "-wal", base + "-shm", base + "-journal"} {
		fi, err := os.Lstat(p)
		if err != nil {
			if p != dataDir && p != base && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Sprintf("%s is a symbolic link", p), nil
		}
		if perm := fi.Mode().Perm(); perm&0o022 != 0 {
			return fmt.Sprintf("%s is writable by users other than the agent (mode %04o)", p, perm), nil
		}
	}
	return "", nil
}
