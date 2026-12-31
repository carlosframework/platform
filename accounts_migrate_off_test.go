package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// `carlos accounts migrate` says it is off, fails, and touches nothing: the
// registry isn't even opened, which would create it.
func TestAccountsMigrateIsOff(t *testing.T) {
	bin, dir := buildCarlos(t), t.TempDir()
	bucket, reg := filepath.Join(dir, "bucket"), filepath.Join(dir, "registry.db")
	store := release.NewDirStore(bucket)
	for _, key := range []string{"apps/old/releases/v1/old", "apps/old/channels/stable.json", "apps/bab/shop/releases/v1/shop"} {
		if _, err := store.Put(context.Background(), key, []byte("v1"), ""); err != nil {
			t.Fatal(err)
		}
	}
	before := treeOf(t, dir)
	for _, args := range [][]string{
		nil,
		{"-h"},
		{"-registry", reg, "-app", "shop", "-to", "cac"},
		{"-registry", reg, "-app", "shop", "-from", "bab", "-to", "cac", "-dry-run"},
		{"-registry", reg, "-app", "old", "-from", "legacy", "-to", "bab"},
		{"-registry", reg, "-app", "old", "-from", "legacy", "-to", "bab", "-dry-run"},
	} {
		out, err := runCarlosEnv(t, bin, append([]string{"accounts", "migrate"}, args...), "CARLOS_DEPLOYMENT_DIR="+bucket)
		if err == nil || !strings.Contains(out, msgMigrateOff) || strings.Count(out, "\n") != 1 {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	if after := treeOf(t, dir); after != before {
		t.Fatalf("files changed:\nbefore %s\nafter  %s", before, after)
	}
}

func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			body, rerr := os.ReadFile(p)
			b.WriteString(p + "=" + string(body) + "\n")
			return rerr
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
