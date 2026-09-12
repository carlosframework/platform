package activator

import (
	"path/filepath"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// instancePaths is every per-host path the exec backend touches, resolved
// once per call by layout so that no method builds a path from DataDir and
// the host on its own. Flat and foreign rows keep today's flat names; a
// nested row's files live in its instance directory with the same names
// (design §3.1).
type instancePaths struct {
	layout     Layout
	reason     string
	dataDir    string // the directory that holds the four files
	runDir     string // the directory that holds app.sock and the control socket
	dbPath     string
	envFile    string
	sidecarEnv string
	configEnv  string
}

func (b *ExecBackend) pathsFor(rt registry.Route) instancePaths {
	l, reason := Classify(rt, b.layoutInputs())
	p := instancePaths{layout: l, reason: reason, dataDir: b.DataDir, runDir: provision.SocketDir}
	if l == LayoutNested {
		p.dataDir = provision.InstanceDir(b.DataDir, rt.Host)
		p.runDir = provision.InstanceRunDir(rt.Host)
	}
	p.dbPath = rt.DBPath
	if p.dbPath == "" {
		p.dbPath = provision.DefaultDBPath(b.DataDir, rt.Host)
	}
	p.envFile = filepath.Join(p.dataDir, rt.Host+".env")
	p.sidecarEnv = filepath.Join(p.dataDir, rt.Host+"-sidecar.env")
	p.configEnv = filepath.Join(p.dataDir, rt.Host+".config.env")
	return p
}

// layoutInputs is the backend's LayoutInputs with DataDir filled in.
func (b *ExecBackend) layoutInputs() LayoutInputs {
	in := b.Layout
	in.DataDir = b.DataDir
	return in
}
