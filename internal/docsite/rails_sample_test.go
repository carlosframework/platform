package docsite

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sampleRoot = "../../examples/rails-shop"

// TestRailsGuideQuotesTheSample: every fence on rails.md whose first line is
// "# <path>" has a body (the lines after it) that is a substring of
// examples/rails-shop/<path>, and the page's one json fence decodes equal
// (reflect.DeepEqual over map[string]any) to examples/rails-shop/processes.json.
func TestRailsGuideQuotesTheSample(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var page *Page
	for _, p := range site.Pages() {
		if p.Slug == "rails" {
			page = p
		}
	}
	if page == nil {
		t.Fatal("no rails page")
	}
	quoted, jsons := 0, 0
	for _, f := range page.Fences {
		if f.Lang == "json" {
			jsons++
			var got, want map[string]any
			if err := json.Unmarshal([]byte(f.Body), &got); err != nil {
				t.Errorf("rails.md:%d: the json fence does not decode: %v", f.Line, err)
				continue
			}
			raw, err := os.ReadFile(filepath.Join(sampleRoot, "processes.json"))
			if err != nil {
				t.Errorf("rails.md:%d: %v", f.Line, err)
				continue
			}
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Errorf("processes.json does not decode: %v", err)
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("rails.md:%d: the json fence is not what examples/rails-shop/processes.json has", f.Line)
			}
			continue
		}
		first, body, _ := strings.Cut(f.Body, "\n")
		path, ok := strings.CutPrefix(first, "# ")
		if !ok || strings.Contains(path, " ") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sampleRoot, path))
		if err != nil {
			t.Errorf("rails.md:%d quotes %s: %v", f.Line, path, err)
			continue
		}
		if !strings.Contains(string(raw), body) {
			t.Errorf("rails.md:%d: the quoted %s is not what examples/rails-shop has", f.Line, path)
		}
		quoted++
	}
	if quoted < 4 {
		t.Fatalf("rails.md quotes %d sample files, want puma.rb, database.yml, storage.yml and the Dockerfile at least", quoted)
	}
	if jsons != 1 {
		t.Fatalf("rails.md has %d json fences, want the one processes.json", jsons)
	}
}

// TestRailsSampleHasItsFiles: every path the sample must have exists, and the
// ones it must not have do not.
func TestRailsSampleHasItsFiles(t *testing.T) {
	must := []string{
		"README.md", "Dockerfile", "processes.json", "Gemfile", "Gemfile.lock",
		"config/puma.rb", "config/database.yml", "config/storage.yml",
		"config/cache.yml", "config/cable.yml", "config/recurring.yml",
		"config/environments/production.rb", "config/routes.rb",
		"app/models/ping.rb", "app/models/heartbeat.rb", "app/models/upload.rb",
		"app/jobs/ping_job.rb", "app/jobs/heartbeat_job.rb", "app/jobs/crash_worker_job.rb",
		"app/controllers/pages_controller.rb", "app/controllers/pings_controller.rb",
		"app/controllers/uploads_controller.rb", "app/controllers/crashes_controller.rb",
		"app/views/pages/show.html.erb", "app/views/layouts/application.html.erb",
		"db/schema.rb", ".dockerignore", "v2.patch",
	}
	for _, p := range must {
		if _, err := os.Stat(filepath.Join(sampleRoot, p)); err != nil {
			t.Errorf("the sample lacks %s: %v", p, err)
		}
	}
	for n := 1; n <= 7; n++ {
		prefix := "2026102400000" + string(rune('0'+n)) + "_*.rb"
		m, err := filepath.Glob(filepath.Join(sampleRoot, "db/migrate", prefix))
		if err != nil || len(m) != 1 {
			t.Errorf("db/migrate/%s: want exactly one file, got %v (%v)", prefix, m, err)
		}
	}
	mustNot := []string{
		"db/queue_schema.rb", "db/cache_schema.rb", "db/cable_schema.rb",
		"bin/docker-entrypoint",
	}
	for _, p := range mustNot {
		if _, err := os.Stat(filepath.Join(sampleRoot, p)); err == nil {
			t.Errorf("the sample has %s, which it must not", p)
		}
	}
	err := filepath.WalkDir(sampleRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") {
			t.Errorf("the sample holds a Go file: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
