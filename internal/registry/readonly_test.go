package registry

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoteReadOnlyWALRegistry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only permission fixture requires a nonroot uid")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.Upsert(Route{Host: "readonly", Kind: "instance", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	defer func() {
		os.Chmod(dir, 0755)
		for _, suffix := range []string{"", "-wal", "-shm"} {
			os.Chmod(path+suffix, 0644)
		}
	}()
	requestR, requestW := io.Pipe()
	responseR, responseW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := ServeRemoteReadOnly(path, requestR, responseW)
		requestR.Close()
		responseW.Close()
		done <- err
	}()
	reader, err := OpenRemote(path, requestW, responseR, func() error { return <-done })
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	row, err := reader.Get("readonly")
	if err != nil || row == nil || row.Account != "acct" || row.App != "app" {
		t.Fatalf("readonly WAL read: %+v %v", row, err)
	}
	if err := reader.Upsert(Route{Host: "forbidden", Kind: "instance"}); err == nil {
		t.Fatal("read-only worker accepted mutation")
	}
	if _, err := reader.Get("readonly"); err != nil {
		t.Fatalf("read after refused mutation: %v", err)
	}
	if writable, err := Open(path); err == nil {
		writable.Close()
		t.Fatal("normal registry open accepted read-only state")
	}
}
