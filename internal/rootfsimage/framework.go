package rootfsimage

import (
	"maps"

	"github.com/carlosframework/platform/internal/release"
)

// Framework is a web framework whose console the platform knows how to
// start.
type Framework string

const (
	Rails   Framework = "Rails"
	Laravel Framework = "Laravel"
	Django  Framework = "Django"
)

// FillConsole is procs with a console process added when the image looks
// like a Rails, Laravel or Django app and none is declared, and the
// framework it found. It looks under web's WorkingDir (the root when unset)
// and the first match wins:
//
//	Rails:   bin/rails (an executable) and config/application.rb
//	         -> bin/rails console
//	Laravel: artisan, and php resolves -> php artisan tinker
//	Django:  manage.py, and python resolves (else python3)
//	         -> <that> manage.py shell
//
// The filled process copies web's WorkingDir and Env, so it runs in the same
// place with the same settings. A declared console, a missing web, or an
// image that matches nothing leaves procs as it was and answers "". The
// result is a new map; procs is not changed. A Laravel or Django console
// needs its interpreter to resolve, so a console that could not start is
// never filled in.
func FillConsole(t *Tree, procs map[string]release.Process) (map[string]release.Process, Framework) {
	out := maps.Clone(procs)
	web, ok := procs[release.ProcessWeb]
	if _, has := procs[release.ProcessConsole]; has || !ok {
		return out, ""
	}
	dir, _ := t.Resolve(workDir(web))
	var command []string
	var fw Framework
	switch {
	case isFile(t, dir, "bin/rails", true) && isFile(t, dir, "config/application.rb", false):
		command, fw = []string{"bin/rails", "console"}, Rails
	case isFile(t, dir, "artisan", false) && resolves(t, web, "php"):
		command, fw = []string{"php", "artisan", "tinker"}, Laravel
	case isFile(t, dir, "manage.py", false):
		for _, py := range []string{"python", "python3"} {
			if resolves(t, web, py) {
				command, fw = []string{py, "manage.py", "shell"}, Django
				break
			}
		}
	}
	if fw == "" {
		return out, ""
	}
	out[release.ProcessConsole] = release.Process{
		Command:    command,
		WorkingDir: web.WorkingDir,
		Env:        maps.Clone(web.Env),
	}
	return out, fw
}

// isFile reports whether rel, under dir, is a regular file once symlinks are
// followed, with an exec bit when exec is set.
func isFile(t *Tree, dir, rel string, exec bool) bool {
	final, ok := t.Resolve(absolute(dir, rel))
	if !ok {
		return false
	}
	e, ok := t.Lookup(final)
	return ok && e.Type == TypeFile && (!exec || e.Mode&0o111 != 0)
}

// resolves reports whether command is found for p as ResolveCommands would
// find it.
func resolves(t *Tree, p release.Process, command string) bool {
	_, _, ok := lookupCommand(t, p, command)
	return ok
}
