package demobuild

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// The readiness build proves the selected compiler family, offline dependency closure,
// overlay support and actual namespace setup before advertising this bundle.
// It imports the locked framework, never executes the resulting binary, and
// uses the same resource, output and termination gates as submitted builds.
func (w *Worker) probeBundle(ctx context.Context) (err error) {
	if err = w.proof(ctx); err != nil {
		return err
	}
	src, err := probeSource(w.lock)
	if err != nil {
		return err
	}
	id, err := NewJobID()
	if err != nil {
		return err
	}
	dir := filepath.Join(w.root, id, "1")
	cleanup, err := w.prepareUnit(ctx, dir, src)
	if cleanup != nil {
		defer func() { err = errors.Join(err, cleanup()) }()
	}
	if err != nil {
		return err
	}
	out, err := w.runUnit(ctx, dir, w.lock)
	out.Release()
	return err
}

func probeSource(lock Lock) (Source, error) {
	var mod, sum strings.Builder
	fmt.Fprintf(&mod, "module demo.local/app\n\ngo %s\n\nrequire (\n", lock.GoVersion)
	for _, m := range lock.Modules {
		fmt.Fprintf(&mod, "\t%s %s\n", m.Path, m.Version)
		fmt.Fprintf(&sum, "%s %s %s\n%s %s/go.mod %s\n", m.Path, m.Version, m.Sum, m.Path, m.Version, m.GoModSum)
	}
	mod.WriteString(")\n")
	files := []struct{ name, body string }{{"go.mod", mod.String()}, {"go.sum", sum.String()}, {"main.go", "package main\nimport _ \"" + lock.Rastrillo.Path + "\"\nfunc main() {}\n"}}
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0444, Size: int64(len(f.body)), Format: tar.FormatUSTAR}); err != nil {
			return Source{}, err
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			return Source{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return Source{}, err
	}
	if err := gz.Close(); err != nil {
		return Source{}, err
	}
	src, _, err := ValidateSource(bytes.NewReader(b.Bytes()), lock)
	return src, err
}
