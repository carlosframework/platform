// The console floor for write credentials (spec
// 2026-11-25-store-write-credential-design.md §10, Paul's option A): once a
// deployment has had a store writer, no box points a console route live on
// a console build from before writers existed. Such a console would purge a
// store and leave its writer user standing, and would leave the
// storage-grace Deny off it.
//
// It sits beside D2 (program.go) and for the same reason: a console
// rollback can come by any route, a console door or a bucket-direct
// promote, and every one of them ends at an adopting box. Like D2 it judges
// the staged bytes, not the manifest.
//
// The floor object is a deployment-bucket record any region host can
// write. A forged one only makes boxes refuse console builds from before
// the floor: a refusal, never an admission.
package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/safefile"
)

const (
	// ConsoleProgram is the console's Go main package path, as its build
	// info records it (FileProgram).
	ConsoleProgram = "github.com/carlosframework/platform/cmd/console"
	// ConsoleStoreWritersCapability is in the bytes of every console build
	// that knows store writers (cmd/console logs it at boot, so the linker
	// keeps it). No console build from before them carries it.
	ConsoleStoreWritersCapability = "carlos-console-capability:store-writers.v1"
	// ConsoleStoreWritersFloorKey is written, create-only, by a console's
	// first write-credential mint, before any writer exists. It is never
	// deleted: once a deployment has had a writer, the floor stays.
	ConsoleStoreWritersFloorKey = "control/console-floors/store-writers.json"
	// consoleFloorScanChunk is the scanner's read size.
	consoleFloorScanChunk = 1 << 20
)

// PutConsoleStoreWritersFloor records the floor. A floor already there is
// kept as it is.
func PutConsoleStoreWritersFloor(ctx context.Context, s Store, now time.Time) error {
	body, err := json.Marshal(struct {
		Schema     int       `json:"schema"`
		Capability string    `json:"capability"`
		At         time.Time `json:"at"`
	}{1, ConsoleStoreWritersCapability, now.UTC()})
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, ConsoleStoreWritersFloorKey, append(body, '\n'), ""); err != nil && !errors.Is(err, ErrCASConflict) {
		return fmt.Errorf("release: record the console floor: %w", err)
	}
	return nil
}

// consoleFloorRefusal is why the staged build at path, whose Go program is
// program, may not be pointed live: "" when it may. An error (the floor or
// the build could not be read) refuses for this pass; the next asks again.
func consoleFloorRefusal(ctx context.Context, s Store, path, program string) (string, error) {
	if program != ConsoleProgram {
		return "", nil
	}
	present, err := consoleFloorExists(ctx, s)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", ConsoleStoreWritersFloorKey, err)
	}
	if !present {
		return "", nil
	}
	has, err := fileContains(path, []byte(ConsoleStoreWritersCapability))
	if err != nil {
		return "", err
	}
	if has {
		return "", nil
	}
	return "this console build predates write credentials, and this deployment has had a store writer (" +
		ConsoleStoreWritersFloorKey + "), so it would leave writers behind. Promote a console build that knows store writers", nil
}

// consoleFloorExists reports whether the floor object exists, without
// reading its body: any region host can write that key, so its size is not
// root's to trust (Astra code round 1). A one-key bounded listing whose
// prefix is the key itself answers it, because the key sorts before any
// longer key that starts with it. A store with no bounded listing degrades
// to List, as PageLister's other callers do.
func consoleFloorExists(ctx context.Context, s Store) (bool, error) {
	var keys []string
	var err error
	if pl, ok := s.(PageLister); ok {
		keys, err = pl.ListPage(ctx, ConsoleStoreWritersFloorKey, "", 1)
	} else {
		keys, err = s.List(ctx, ConsoleStoreWritersFloorKey)
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(keys, ConsoleStoreWritersFloorKey), nil
}

// fileContains reports whether the file at path holds needle, reading it in
// chunks that overlap by len(needle)-1 so a match across a boundary counts.
func fileContains(path string, needle []byte) (bool, error) {
	f, err := safefile.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, consoleFloorScanChunk+len(needle)-1)
	carry := 0
	for {
		n, err := f.Read(buf[carry:])
		if bytes.Contains(buf[:carry+n], needle) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if keep := len(needle) - 1; carry+n > keep {
			copy(buf, buf[carry+n-keep:carry+n])
			carry = keep
		} else {
			carry += n
		}
	}
}

// consoleFloorAdmits is adoptHost's use of consoleFloorRefusal for the build
// staged for rt at ver: false, with the reason printed, when it may not be
// pointed live. Not recorded as a refusal: the floor and the bytes are read
// again next pass, and nothing was restarted.
func consoleFloorAdmits(ctx context.Context, s Store, optDir string, rt registry.Route, ver, program string) bool {
	why, err := consoleFloorRefusal(ctx, s, VersionPath(optDir, RouteAccount(rt), ver, rt.App), program)
	if err != nil {
		why = "the console floor could not be checked (" + err.Error() + ")"
	}
	if why == "" {
		return true
	}
	fmt.Printf("  %s: %s: %s; not pointed live, will retry\n", rt.Host, ver, why)
	return false
}
