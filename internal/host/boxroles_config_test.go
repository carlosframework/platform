package host

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRoleRegionConfig(t *testing.T) {
	for _, body := range []string{`{"v":1,"region_code":"ie","placement":""}`, `{"v":1,"region_code":"uk","placement":"uk"}`} {
		placement := ""
		if body == `{"v":1,"region_code":"uk","placement":"uk"}` {
			placement = "uk"
		}
		if _, err := parseRoleRegionConfig([]byte(body), placement); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{`{}`, `{"v":2,"region_code":"ie","placement":""}`, `{"v":1,"region_code":"","placement":""}`, `{"v":1,"region_code":"../ie","placement":""}`, `{"v":1,"region_code":"ie","placement":"uk"}`, `{"v":1,"region_code":"ie","placement":"","extra":true}`, `{"v":1,"region_code":"ie","placement":null}`, `{"v":1,"region_code":"ie"}`} {
		if _, err := parseRoleRegionConfig([]byte(body), ""); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestRoleConfigRefusesUntrustedFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux protected configuration")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "region-config.json")
	body := []byte(`{"v":1,"region_code":"ie","placement":""}`)
	if err := os.WriteFile(path, body, 0666); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if _, err := readRoleRegionConfig(path, ""); err == nil {
			t.Fatal("accepted agent-owned config")
		}
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := readRoleRegionConfig(path, ""); err == nil {
		t.Fatal("accepted writable config")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readRoleRegionConfig(link, ""); err == nil {
		t.Fatal("accepted symlink")
	}
}
