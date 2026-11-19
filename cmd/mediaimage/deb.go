package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
)

// errBadDeb is a .deb this tool cannot read.
var errBadDeb = errors.New("bad deb")

const arMagic = "!<arch>\n"

// readDeb returns a .deb's data tar stream, decompressed. The caller
// closes it.
func readDeb(ctx context.Context, r io.Reader) (io.ReadCloser, error) {
	return readDebMember(ctx, r, "data.tar")
}

// readDebMember finds a tar member of a .deb (an ar archive) by its name
// before the compression suffix.
func readDebMember(ctx context.Context, r io.Reader, member string) (io.ReadCloser, error) {
	magic := make([]byte, len(arMagic))
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != arMagic {
		return nil, fmt.Errorf("%w: not an ar archive", errBadDeb)
	}
	for {
		var header [60]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return nil, fmt.Errorf("%w: no %s member", errBadDeb, member)
		}
		if string(header[58:60]) != "`\n" {
			return nil, fmt.Errorf("%w: a member header is damaged", errBadDeb)
		}
		name := strings.TrimRight(strings.TrimSpace(string(header[:16])), "/")
		size, err := strconv.ParseInt(strings.TrimSpace(string(header[48:58])), 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("%w: a member size is damaged", errBadDeb)
		}
		if name == member || strings.HasPrefix(name, member+".") {
			return decompressMember(ctx, name, io.LimitReader(r, size))
		}
		if _, err := io.CopyN(io.Discard, r, size+size%2); err != nil {
			return nil, fmt.Errorf("%w: a member is cut short", errBadDeb)
		}
	}
}

func decompressMember(ctx context.Context, name string, r io.Reader) (io.ReadCloser, error) {
	switch path.Ext(name) {
	case ".tar":
		return io.NopCloser(r), nil
	case ".gz":
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errBadDeb, name, err)
		}
		return gz, nil
	case ".xz":
		return xzReader(ctx, r)
	}
	return nil, fmt.Errorf("%w: %s is not a compression this tool reads", errBadDeb, name)
}

// maxControlBytes bounds a package's control file.
const maxControlBytes = 1 << 20

// readControl returns a verified package's control file, refusing one
// that does not describe the package the lock pins.
func readControl(ctx context.Context, file string, e lockEntry) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	member, err := readDebMember(ctx, f, "control.tar")
	if err != nil {
		return "", err
	}
	defer member.Close()
	r := tar.NewReader(member)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("%w: no control file", errBadDeb)
		}
		if err != nil {
			return "", fmt.Errorf("%w: %w", errBadDeb, err)
		}
		if strings.TrimPrefix(h.Name, "./") != "control" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(r, maxControlBytes))
		if err != nil {
			return "", fmt.Errorf("%w: %w", errBadDeb, err)
		}
		return checkControl(string(data), e)
	}
}

// checkControl compares a control file with the lock's pin.
func checkControl(control string, e lockEntry) (string, error) {
	var fields map[string]string
	err := stanzas(strings.NewReader(control), func(f map[string]string) error {
		fields = f
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("%w: %w", errBadDeb, err)
	}
	arch := fields["Architecture"]
	if fields["Package"] != e.Package || fields["Version"] != e.Version || (arch != "arm64" && arch != "all") {
		return "", fmt.Errorf("%w: the control file of %s says %s %s for %s", errBadDeb, e.Package, fields["Package"], fields["Version"], arch)
	}
	return control, nil
}

// statusRecord is a control file as dpkg records an installed package.
func statusRecord(control string) string {
	first, rest, _ := strings.Cut(strings.TrimRight(control, "\n")+"\n", "\n")
	return first + "\nStatus: install ok installed\n" + rest
}

// statusPackage names the package of a status record.
func statusPackage(record string) string {
	for _, line := range strings.Split(record, "\n") {
		if name, ok := strings.CutPrefix(line, "Package:"); ok {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// mergeStatus adds the installed records to a dpkg status file. A record
// replaces the base's record of the same package, and the file is sorted
// by package so that it is the same on every build.
func mergeStatus(base []byte, installed map[string]string) []byte {
	records := map[string]string{}
	for _, record := range strings.Split(string(base), "\n\n") {
		if name := statusPackage(record); name != "" {
			records[name] = strings.TrimRight(record, "\n") + "\n"
		}
	}
	maps.Copy(records, installed)
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(records)) {
		out.WriteString(records[name])
		out.WriteString("\n")
	}
	return []byte(out.String())
}

// xzStream is the output of an xz -dc child. Reading it to the end reports
// the child's failure, so a damaged stream is never a short success.
type xzStream struct {
	cmd    *exec.Cmd
	out    io.ReadCloser
	stderr *bytes.Buffer
	cancel context.CancelFunc
	waited bool
	err    error
}

// xzReader decompresses r with the xz program.
func xzReader(ctx context.Context, r io.Reader) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "xz", "-dc")
	cmd.Stdin = r
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("xz: %w", err)
	}
	return &xzStream{cmd: cmd, out: out, stderr: stderr, cancel: cancel}, nil
}

func (x *xzStream) wait() error {
	if !x.waited {
		x.waited = true
		if err := x.cmd.Wait(); err != nil {
			x.err = fmt.Errorf("xz: %w: %s", err, strings.TrimSpace(x.stderr.String()))
		}
	}
	return x.err
}

func (x *xzStream) Read(p []byte) (int, error) {
	n, err := x.out.Read(p)
	if errors.Is(err, io.EOF) {
		if werr := x.wait(); werr != nil {
			return n, werr
		}
	}
	return n, err
}

// Close stops the child if it is still running. A stream abandoned early
// is the caller's choice, so the child's death is not an error here.
func (x *xzStream) Close() error {
	x.cancel()
	_ = x.wait()
	return nil
}
