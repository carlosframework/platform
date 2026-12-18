package activator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// startHAWorker uses the host's run unit without a public socket or health dial.
func (b *ExecBackend) startHAWorker(ctx context.Context, rt registry.Route, extra map[string]string, id release.StagedIdentity, argv []string) (Proc, error) {
	if err := b.haContained(rt); err != nil {
		return nil, refusedUncontained(err)
	}
	name, _, _ := strings.Cut(rt.Host, ".")
	if extra["CARLOS_SIDECAR_HOST"] != rt.Host || extra["CARLOS_SIDECAR_NAME"] != name || extra["CARLOS_SIDECAR_TOKEN"] == "" {
		return nil, errors.New("ha_worker_identity")
	}
	for key := range extra {
		switch key {
		case "CARLOS_AGENT_SOCKET", "CARLOS_SIDECAR_HOST", "CARLOS_SIDECAR_NAME", "CARLOS_SIDECAR_TOKEN":
		default:
			return nil, errors.New("ha_worker_environment")
		}
	}
	if b.workerAPI == nil {
		return nil, errors.New("ha_worker_api_missing")
	}
	if err := runBeforeExec(ctx, id); err != nil {
		return nil, err
	}
	p, ctl, logs, env, err := b.prepare(rt, instancectl.RoleRun)
	if err != nil {
		return nil, err
	}
	if ctl != nil {
		ctl.Close()
		logs.Close()
		return nil, errors.New("ha_worker_socket")
	}
	api, socket, err := b.listenWorkerAPI(rt, p)
	if err != nil {
		logs.Close()
		return nil, err
	}
	fail := func(err error) (Proc, error) { _ = api.Close(); logs.Close(); return nil, err }
	for k, v := range extra {
		env = withVar(env, k, v)
	}
	env = withVar(env, "CARLOS_AGENT_SOCKET", socket)
	if err = b.writeLaunch(p, instancectl.RoleRun, rt.Host, append([]string{b.liveLink(rt.Host)}, argv...), childEnv(storageVars(rt, env))); err != nil {
		return fail(err)
	}
	if err = b.haSpawnGate(rt); err != nil {
		return fail(err)
	}
	if err = runExecGate(ctx); err != nil {
		return fail(err)
	}
	inv, err := b.startRole(ctx, rt, instancectl.RoleRun, 0, stagedExeOf(id), b.GenTier(rt, id.Version))
	if err != nil {
		if errors.Is(err, instancectl.ErrMintFenced) {
			return fail(launchRefused{ErrFenced})
		}
		if !errors.Is(err, errNoStagedExeControl) && !errors.Is(err, instancectl.ErrStagedExe) {
			err = markLegacyStartUncertain(err)
		}
		return fail(err)
	}
	if inv.InvocationID == "" {
		return fail(markLegacyStartUncertain(fmt.Errorf("%s: worker exited before it was observed", rt.Host)))
	}
	up, err := b.newUnitProcFor(rt, instancectl.RoleRun, 0, p, inv, nil, logs, api)
	if err != nil {
		return fail(markLegacyStartUncertain(err))
	}
	return up, nil
}

type workerAPIListener struct {
	server *http.Server
	done   chan struct{}
}

func (l *workerAPIListener) Close() error { err := l.server.Close(); <-l.done; return err }

func (b *ExecBackend) listenWorkerAPI(rt registry.Route, p instancePaths) (*workerAPIListener, string, error) {
	socket := filepath.Join(p.runDir, "agent.sock")
	// The directory is the host's existing nosymfollow run mount. A live listener
	// is never replaced; stale socket removal follows the existing agent door.
	if conn, err := net.DialTimeout("unix", socket, 250*time.Millisecond); err == nil {
		conn.Close()
		return nil, "", errors.New("ha_worker_api_in_use")
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, "", err
	}
	if err = os.Chmod(socket, 0o660); err != nil {
		ln.Close()
		return nil, "", err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Carlos-Sidecar-Host") != rt.Host {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		b.workerAPI.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 1 << 14}
	l := &workerAPIListener{server: srv, done: make(chan struct{})}
	go func() { defer close(l.done); _ = srv.Serve(ln) }()
	return l, socket, nil
}
