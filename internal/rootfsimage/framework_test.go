package rootfsimage

import (
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestFillConsoleForRails(t *testing.T) {
	tr := treeWith(t, map[string]string{"rails/bin/rails": "x", "rails/config/application.rb": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"bin/rails", "server"}, WorkingDir: "/rails", Env: map[string]string{"RAILS_ENV": "production"}}}
	out, fw := FillConsole(tr, procs)
	if fw != Rails {
		t.Fatalf("framework = %q", fw)
	}
	want := release.Process{Command: []string{"bin/rails", "console"}, WorkingDir: "/rails", Env: map[string]string{"RAILS_ENV": "production"}}
	if !reflect.DeepEqual(out["console"], want) {
		t.Fatalf("console = %+v", out["console"])
	}
	if _, had := procs["console"]; had {
		t.Fatal("FillConsole changed its input")
	}
	if !reflect.DeepEqual(out["web"], procs["web"]) {
		t.Fatalf("web = %+v", out["web"])
	}
	out["console"].Env["RAILS_ENV"] = "changed"
	if procs["web"].Env["RAILS_ENV"] != "production" {
		t.Fatal("the console shares its env with web")
	}
}

func TestFillConsoleForLaravel(t *testing.T) {
	tr := treeWith(t, map[string]string{"var/www/artisan": "x", "usr/local/bin/php": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"php", "artisan", "serve"}, WorkingDir: "/var/www"}}
	out, fw := FillConsole(tr, procs)
	if fw != Laravel {
		t.Fatalf("framework = %q", fw)
	}
	want := release.Process{Command: []string{"php", "artisan", "tinker"}, WorkingDir: "/var/www"}
	if !reflect.DeepEqual(out["console"], want) {
		t.Fatalf("console = %+v", out["console"])
	}
}

func TestFillConsoleForDjangoPrefersPython(t *testing.T) {
	tr := treeWith(t, map[string]string{"srv/manage.py": "x", "usr/bin/python": "x", "usr/bin/python3": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"gunicorn", "app"}, WorkingDir: "/srv"}}
	out, fw := FillConsole(tr, procs)
	if fw != Django {
		t.Fatalf("framework = %q", fw)
	}
	if got, want := out["console"].Command, []string{"python", "manage.py", "shell"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("command = %v", got)
	}
}

func TestFillConsoleForDjangoFallsBackToPython3(t *testing.T) {
	tr := treeWith(t, map[string]string{"srv/manage.py": "x", "usr/bin/python3": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"gunicorn", "app"}, WorkingDir: "/srv"}}
	out, fw := FillConsole(tr, procs)
	if fw != Django {
		t.Fatalf("framework = %q", fw)
	}
	if got, want := out["console"].Command, []string{"python3", "manage.py", "shell"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("command = %v", got)
	}
}

func TestFillConsoleLooksForPythonOnTheWebsPath(t *testing.T) {
	tr := treeWith(t, map[string]string{"srv/manage.py": "x", "venv/bin/python": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"gunicorn", "app"}, WorkingDir: "/srv", Env: map[string]string{"PATH": "/venv/bin"}}}
	out, fw := FillConsole(tr, procs)
	if fw != Django || out["console"].Command[0] != "python" {
		t.Fatalf("got %v, %+v", fw, out["console"])
	}
}

func TestFillConsoleLeavesADeclaredConsole(t *testing.T) {
	tr := treeWith(t, map[string]string{"rails/bin/rails": "x", "rails/config/application.rb": "x"}, 0o755)
	procs := map[string]release.Process{
		"web":     {Command: []string{"bin/rails", "server"}, WorkingDir: "/rails"},
		"console": {Command: []string{"bin/rails", "runner"}, WorkingDir: "/rails"},
	}
	out, fw := FillConsole(tr, procs)
	if fw != "" {
		t.Fatalf("framework = %q", fw)
	}
	if !reflect.DeepEqual(out, procs) {
		t.Fatalf("out = %+v", out)
	}
}

func TestFillConsoleFindsNothingWithoutTheFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"artisan but no php":         {"var/www/artisan": "x"},
		"rails without application":  {"var/www/bin/rails": "x"},
		"rails without bin/rails":    {"var/www/config/application.rb": "x"},
		"manage.py but no python":    {"var/www/manage.py": "x", "usr/bin/ruby": "x"},
		"nothing":                    {"var/www/app.rb": "x"},
		"a php that is not a binary": {"var/www/artisan": "x", "usr/local/bin/php": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			mode := int64(0o755)
			if name == "a php that is not a binary" {
				mode = 0o644
			}
			tr := treeWith(t, files, mode)
			procs := map[string]release.Process{"web": {Command: []string{"x"}, WorkingDir: "/var/www"}}
			out, fw := FillConsole(tr, procs)
			if fw != "" || !reflect.DeepEqual(out, procs) {
				t.Fatalf("got %q, %+v", fw, out)
			}
		})
	}
}

func TestFillConsoleLooksUnderWebsWorkingDir(t *testing.T) {
	tr := treeWith(t, map[string]string{"bin/rails": "x", "config/application.rb": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"x"}, WorkingDir: "/app"}}
	out, fw := FillConsole(tr, procs)
	if fw != "" || !reflect.DeepEqual(out, procs) {
		t.Fatalf("got %q, %+v", fw, out)
	}
	// With no working dir, the root is where it looks.
	procs["web"] = release.Process{Command: []string{"x"}}
	if _, fw := FillConsole(tr, procs); fw != Rails {
		t.Fatalf("framework = %q", fw)
	}
}

func TestFillConsoleFirstMatchWins(t *testing.T) {
	tr := treeWith(t, map[string]string{
		"app/bin/rails": "x", "app/config/application.rb": "x", "app/artisan": "x", "app/manage.py": "x",
		"usr/bin/php": "x", "usr/bin/python": "x",
	}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"x"}, WorkingDir: "/app"}}
	if _, fw := FillConsole(tr, procs); fw != Rails {
		t.Fatalf("framework = %q", fw)
	}
}
