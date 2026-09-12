// prepare.go is everything a nested role needs before its unit starts
// (isolated-exec design §6.1): the launch file's directories, the merged
// environment, the control listener (run only) and the role's log
// listener. It is the nested counterpart of what startChild/seedChild do
// inline for a flat host.
package activator

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
)

// prepare is everything a nested role needs before its unit starts
// (design §6.1): the two directories, the admin token and merged env (for
// run and seed), the control listener (run only), the role's log listener,
// and stale records cleared. It returns the listeners so the caller can
// hand them to the proc or close them on a failed start.
func (b *ExecBackend) prepare(rt registry.Route, role instancectl.Role) (instancePaths, *edge.ControlListener, *logListener, map[string]string, error) {
	p := b.pathsFor(rt)
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return p, nil, nil, nil, err
	}
	if err := os.MkdirAll(p.runDir, 0o750|os.ModeSetgid); err != nil {
		return p, nil, nil, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(b.logSocket(rt.Host, role)), 0o700); err != nil {
		return p, nil, nil, nil, err
	}
	var env map[string]string
	if role == instancectl.RoleRun || role == instancectl.RoleSeed {
		if err := EnsureAdminToken(p.envFile); err != nil {
			return p, nil, nil, nil, fmt.Errorf("admin token for %s: %w", rt.Host, err)
		}
		var err error
		env, err = b.instanceEnv(rt)
		if err != nil {
			return p, nil, nil, nil, err
		}
	} else {
		var err error
		env, err = readEnvFileBeneath(p.dataDir, filepath.Base(p.sidecarEnv))
		if err != nil {
			return p, nil, nil, nil, err
		}
	}
	// Stale exit records from earlier invocations of this role: a start
	// that reads one would mis-word the very first exit line this
	// invocation eventually gets, attributing a previous run's status to
	// this one.
	if entries, err := os.ReadDir(p.runDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "exit."+string(role)+".") {
				_ = os.Remove(filepath.Join(p.runDir, e.Name()))
			}
		}
	}
	var ctl *edge.ControlListener
	if role == instancectl.RoleRun {
		// No pre-emptive removal of a stale rt.Socket here (deviation from
		// an earlier draft of this method): startChild does not do this
		// for a flat host either — a leftover socket file fails the
		// SUBSEQUENT bind with "address already in use", which
		// memberSafeWakeReason already recognises as the stale-socket wake
		// trap (#129) and reports as a diagnosis rather than a symptom.
		// Removing it here would silently paper over exactly the case #129
		// exists to surface: two invocations of the same host actually
		// live at once. The two spawn paths stay consistent on this by
		// construction rather than by a second copy of the same rule.
		ctl = b.listenControl(rt, p.envFile)
	}
	logs, err := listenLogs(b.logSocket(rt.Host, role), b.logEmitter(rt))
	if err != nil {
		if ctl != nil {
			ctl.Close()
		}
		return p, nil, nil, nil, fmt.Errorf("log listener for %s %s: %w", rt.Host, role, err)
	}
	return p, ctl, logs, env, nil
}

// listenControl binds the control socket exactly as startChild does for an
// exec child (the tokenReader and schedule mount are unchanged, aside from
// reading beneath the instance directory rather than following a plain
// path — design §3.2); a bind failure is logged and the instance runs
// without its control verbs, as today.
func (b *ExecBackend) listenControl(rt registry.Route, envPath string) *edge.ControlListener {
	tokenReader := func() (string, error) {
		env, err := readEnvFileBeneath(filepath.Dir(envPath), filepath.Base(envPath))
		if err != nil {
			return "", err
		}
		return env["CARLOS_ADMIN_TOKEN"], nil
	}
	var mount func(*http.ServeMux)
	if b.Timers != nil {
		mount = func(mux *http.ServeMux) { schedule.Mount(mux, rt.Host, b.Timers, tokenReader, time.Now) }
	}
	ctl, err := edge.ListenControl(rt.Socket+".control", rt.Host, b.Cache, mount)
	if err != nil {
		log.Printf("activator: control listener for %s: %v (continuing without it)", rt.Host, err)
		return nil
	}
	return ctl
}

// logSocket is the role's log socket path, honouring the test override of
// the run directory (RunDirOverride).
func (b *ExecBackend) logSocket(host string, role instancectl.Role) string {
	if b.RunDirOverride != "" {
		return filepath.Join(b.RunDirOverride, "logs", provision.InstanceID(host)+"."+string(role)+".sock")
	}
	return provision.LogSocket(host, string(role))
}

// logEmitter is the same sink teeStd feeds, or nil when Logs is unset.
func (b *ExecBackend) logEmitter(rt registry.Route) func(string) {
	if b.Logs == nil {
		return nil
	}
	return func(line string) { b.Logs.App(release.RouteAccount(rt), rt.App, rt.Host, line) }
}

// writeLaunch writes launch.<role>.json atomically into the instance
// directory (design §6.2). The env is childEnv's deduplicated list; the
// trampoline execs it as is.
func (b *ExecBackend) writeLaunch(p instancePaths, role instancectl.Role, host string, argv, env []string) error {
	raw, err := json.MarshalIndent(instancectl.Launch{Schema: instancectl.LaunchSchema, Host: host, Argv: argv, Env: env}, "", "  ")
	if err != nil {
		return err
	}
	return instancefs.WriteAtomic(p.dataDir, instancectl.LaunchFileName(role), append(raw, '\n'), 0o600)
}

// readEnvFileBeneath is readEnvFile through instancefs: a nested host's env
// files are read without following a symlink (design §3.2). A missing file
// is an empty env, as readEnvFile treats it (the caller's own
// os.IsNotExist check would otherwise have nothing to check against).
func readEnvFileBeneath(dir, name string) (map[string]string, error) {
	b, err := instancefs.ReadBeneathLimit(dir, name, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseEnvBytes(b), nil
}
