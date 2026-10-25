package rootfsimage

import (
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// DefaultPath is the PATH a process gets when neither its env nor the
// image's config sets one. Boxes resolve and run commands with the same
// value (rootfs apps Plan 2), so the two sides must not drift: a test on
// each side pins it.
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// platformEnvPrefix starts the names the platform keeps for itself.
const platformEnvPrefix = "CARLOS_"

// ApplyImageConfig is procs with the image's config merged in, as a new map
// (procs and the slices and maps in it are not changed). Each process's Env
// is the config's Env, parsed as KEY=VALUE with a later entry winning and an
// entry without "=" or with an empty name ignored, overlaid by the process's
// own Env. An empty WorkingDir takes the config's, made absolute from the
// root as the OCI runtimes do; a ".." in it is left for the kernel, and
// Tree.Resolve, to interpret after the components before it. A config name starting CARLOS_ is
// ImageEnvError: the platform sets those, and an image must not.
func ApplyImageConfig(procs map[string]release.Process, cfg ImageConfig) (map[string]release.Process, error) {
	imgEnv := map[string]string{}
	for _, kv := range cfg.Env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if strings.HasPrefix(name, platformEnvPrefix) {
			return nil, ImageEnvError{Name: name}
		}
		imgEnv[name] = value
	}
	workDir := ""
	if cfg.WorkingDir != "" {
		workDir = absolutePath(cfg.WorkingDir)
	}
	out := make(map[string]release.Process, len(procs))
	for name, p := range procs {
		p.Command = slices.Clone(p.Command)
		env := maps.Clone(imgEnv)
		maps.Copy(env, p.Env)
		if len(env) == 0 {
			env = nil
		}
		p.Env = env
		if p.WorkingDir == "" {
			p.WorkingDir = workDir
		}
		out[name] = p
	}
	return out, nil
}

// ResolveCommands checks that each process's command is in the image, in
// name order, and answers CommandError for the first that is not. The
// command resolves as execve would inside the image: with a slash, against
// the process's WorkingDir (the root when unset); without one, through each
// entry of the process's PATH (DefaultPath when its env sets none), where an
// empty or relative entry is taken from the working dir. Symlinks are
// followed with Tree.Resolve, so they stay inside the image, and the end
// must be a regular file with an exec bit. The host's filesystem is never
// consulted.
func ResolveCommands(t *Tree, procs map[string]release.Process) error {
	for _, name := range sortedNames(procs) {
		p := procs[name]
		if _, _, ok := lookupCommand(t, p, p.Command[0]); !ok {
			return CommandError{Process: name, Command: p.Command[0]}
		}
	}
	return nil
}

// sortedNames is the keys of procs in name order.
func sortedNames(procs map[string]release.Process) []string {
	names := make([]string, 0, len(procs))
	for n := range procs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// lookupCommand finds cmd for process p as ResolveCommands says, answering
// the file's final path in the tree and its entry.
func lookupCommand(t *Tree, p release.Process, cmd string) (string, *Entry, bool) {
	if cmd == "" {
		return "", nil, false
	}
	dir, _ := t.Resolve(workDir(p))
	if strings.Contains(cmd, "/") {
		return executable(t, absolute(dir, cmd))
	}
	pathEnv, set := p.Env["PATH"]
	if !set {
		pathEnv = DefaultPath
	}
	for _, entry := range strings.Split(pathEnv, ":") {
		if entry == "" {
			entry = "."
		}
		if final, e, ok := executable(t, absolute(dir, entry+"/"+cmd)); ok {
			return final, e, true
		}
	}
	return "", nil, false
}

// workDir is where p starts: its WorkingDir, else the root.
func workDir(p release.Process) string {
	if p.WorkingDir == "" {
		return "/"
	}
	return p.WorkingDir
}

// absolute is p as a path from the root, a relative p taken from dir (a
// path Tree.Resolve answered, "." for the root). Nothing is cleaned: a ".."
// in p is interpreted by the walk after the symlinks before it, as execve
// would.
func absolute(dir, p string) string {
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + dir + "/" + p
}

// executable resolves p and answers the entry there when it is a regular
// file with an exec bit.
func executable(t *Tree, p string) (string, *Entry, bool) {
	final, ok := t.Resolve(p)
	if !ok {
		return "", nil, false
	}
	e, ok := t.Lookup(final)
	if !ok || e.Type != TypeFile || e.Mode&0o111 == 0 {
		return "", nil, false
	}
	return final, e, true
}

// The programs that need a JIT (spec §5.11, R11). jitRuntimes are the
// interpreters; jitLaunchers are the commands that start one.
var (
	jitRuntimes  = []string{"node", "nodejs", "bun", "deno"}
	jitLaunchers = []string{"npm", "npx", "yarn", "pnpm", "bunx"}
)

// shebangBytes is how much of a file JITProgram reads to see its first line.
const shebangBytes = 256

// JITProgram answers the first process, in name order, that runs Node, Bun
// or Deno, and the program's name. A process runs one when the base name of
// its Command[0], or of the file it resolves to (symlinks followed), is node,
// nodejs, bun or deno; when Command[0] is named npm, npx, yarn, pnpm or
// bunx; or when the resolved file starts with "#!" and its first line names
// one of the four (#!/usr/bin/env node, #!/usr/local/bin/bun). The name
// answered is the one that matched, Command[0]'s first. It reads at most
// the first 256 bytes of one file per process and runs nothing. Only
// carlos ship --check uses it, to warn about a missing --jit: a local
// runtime does not apply MemoryDenyWriteExecute, so the check passes where a
// box would stop the process. The platform never reads it.
func JITProgram(t *Tree, procs map[string]release.Process) (process, program string, ok bool) {
	for _, name := range sortedNames(procs) {
		if prog := jitOf(t, procs[name]); prog != "" {
			return name, prog, true
		}
	}
	return "", "", false
}

func jitOf(t *Tree, p release.Process) string {
	cmd := p.Command[0]
	if base := path.Base(cmd); slices.Contains(jitRuntimes, base) || slices.Contains(jitLaunchers, base) {
		return base
	}
	final, e, ok := lookupCommand(t, p, cmd)
	if !ok {
		return ""
	}
	if base := path.Base(final); slices.Contains(jitRuntimes, base) {
		return base
	}
	return shebangRuntime(t, e)
}

// shebangRuntime is the runtime a script's "#!" line names, or "".
func shebangRuntime(t *Tree, e *Entry) string {
	rc, err := t.Open(e)
	if err != nil {
		return ""
	}
	defer rc.Close()
	buf := make([]byte, shebangBytes)
	n, err := io.ReadFull(rc, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return ""
	}
	line := string(buf[:n])
	if !strings.HasPrefix(line, "#!") {
		return ""
	}
	cut := false
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	} else {
		cut = n == shebangBytes
	}
	fields := strings.Fields(line[2:])
	if cut && len(fields) > 0 && !strings.HasSuffix(line, " ") && !strings.HasSuffix(line, "\t") {
		fields = fields[:len(fields)-1] // the last word may have been cut short
	}
	if len(fields) == 0 {
		return ""
	}
	interp := path.Base(fields[0])
	if interp == "env" {
		interp = ""
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") || strings.Contains(f, "=") {
				continue
			}
			interp = path.Base(f)
			break
		}
	}
	if slices.Contains(jitRuntimes, interp) {
		return interp
	}
	return ""
}
