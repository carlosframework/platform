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
//
// Process sizes have a floor of the same kind (#1743, spec
// 2026-12-06-process-formation-design.md §6.8, Paul's ruling 7): once a
// deployment has set a process size, no box points a console build from
// before process sizes live. Such a console re-signs an app's policy
// without the sizes. Its key is created after the first successful set and
// nothing deletes it, so the floor outlives every size being cleared.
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
	// ConsoleProcessSizesCapability is in the bytes of every console build
	// that knows process sizes (#1743), kept there as the store-writers one
	// is. No console build from before them carries it.
	ConsoleProcessSizesCapability = "carlos-console-capability:process-sizes.v1"
	// ConsoleProcessSizesFloorKey is written, create-only, by the console
	// after the deployment's first successful process size. It is never
	// deleted and this package has no function that would: the floor is
	// permanent, whatever is cleared or purged afterwards.
	ConsoleProcessSizesFloorKey = "control/console-floors/process-sizes.json"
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

// PutConsoleProcessSizesFloor records the process sizes floor. A floor
// already there is kept as it is and counts as success: another console
// put it. Create-only, and there is no function that deletes it.
func PutConsoleProcessSizesFloor(ctx context.Context, s Store, now time.Time) error {
	body, err := json.Marshal(struct {
		Schema     int       `json:"schema"`
		Capability string    `json:"capability"`
		At         time.Time `json:"at"`
	}{1, ConsoleProcessSizesCapability, now.UTC()})
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, ConsoleProcessSizesFloorKey, append(body, '\n'), ""); err != nil && !errors.Is(err, ErrCASConflict) {
		return fmt.Errorf("release: record the process sizes console floor: %w", err)
	}
	return nil
}

// ConsoleProcessSizesFloorExists reports whether the permanent process
// sizes floor key exists, by the same one-key listing the box's admission
// makes (consoleFloorExists), never reading its body. The console's
// publication judge asks it when its own database holds no first-use
// obligation: a database restored from before the first set does not
// lift the floor the bucket still records (branch review R1). Root never
// calls it.
func ConsoleProcessSizesFloorExists(ctx context.Context, s Store) (bool, error) {
	return consoleFloorExists(ctx, s, ConsoleProcessSizesFloorKey)
}

// consoleProcessSizesFloorRefusal (PZ-33) takes the floor's key and
// ProcessSizesFloor.
const consoleProcessSizesFloorRefusal = "this console build predates process sizes, and this deployment has set one (%s), so it cannot run here. promote a console build of %s or later" // PZ-33

// consoleFloorRefusal is why the staged build at path, whose Go program is
// program, may not be pointed live: "" when it may. An error (a floor or
// the build could not be read) refuses for this pass; the next asks again.
//
// Two rules, each a floor key and the capability a build must carry while
// that key exists: store writers, then process sizes. A build is refused
// by the first rule it fails.
func consoleFloorRefusal(ctx context.Context, s Store, path, program string) (string, error) {
	if program != ConsoleProgram {
		return "", nil
	}
	for _, rule := range []struct{ key, capability, refusal string }{
		{ConsoleStoreWritersFloorKey, ConsoleStoreWritersCapability, "this console build predates write credentials, and this deployment has had a store writer (" +
			ConsoleStoreWritersFloorKey + "), so it would leave writers behind. Promote a console build that knows store writers"},
		{ConsoleProcessSizesFloorKey, ConsoleProcessSizesCapability, fmt.Sprintf(consoleProcessSizesFloorRefusal, ConsoleProcessSizesFloorKey, ProcessSizesFloor)},
	} {
		present, err := consoleFloorExists(ctx, s, rule.key)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", rule.key, err)
		}
		if !present {
			continue
		}
		has, err := fileContains(path, []byte(rule.capability))
		if err != nil {
			return "", err
		}
		if !has {
			return rule.refusal, nil
		}
	}
	return "", nil
}

// consoleFloorExists reports whether the floor object at key exists, without
// reading its body: any region host can write that key, so its size is not
// root's to trust (Astra code round 1). A one-key bounded listing whose
// prefix is the key itself answers it, because the key sorts before any
// longer key that starts with it. A store with no bounded listing degrades
// to List, as PageLister's other callers do.
func consoleFloorExists(ctx context.Context, s Store, key string) (bool, error) {
	var keys []string
	var err error
	if pl, ok := s.(PageLister); ok {
		keys, err = pl.ListPage(ctx, key, "", 1)
	} else {
		keys, err = s.List(ctx, key)
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(keys, key), nil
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

// ErrConsoleFloor is what every *ConsoleFloorError is (errors.Is): a
// console build PointLive refused because it is below the console floor,
// or because the floor could not be checked.
var ErrConsoleFloor = errors.New("release: refused by the console floor")

// errNoFloorStore is a console build offered to PointLive with no store to
// read the floor from: refused, as a floor read that fails is.
var errNoFloorStore = errors.New("no deployment store to read it from")

// ConsoleFloorError is PointLive's refusal: nothing was repointed.
type ConsoleFloorError struct {
	Host, Version, Reason string
}

func (e *ConsoleFloorError) Error() string {
	return e.Host + ": " + e.Version + ": " + e.Reason + "; not pointed live"
}

func (e *ConsoleFloorError) Is(target error) bool { return target == ErrConsoleFloor }

// admitConsoleFloor is the one console-floor admission (store write
// credential design §12-§13, Paul's option A). PointLive asks it before
// every swap of a live link, so a box points no console build below the
// floor live by any path. It judges the bytes staged at ver, as D2 does:
// their Go program, and only for the console, the floor's key and the
// marker. nil admits; a *ConsoleFloorError refuses.
//
// The rules are consoleFloorRefusal's: each floor's existence is a
// one-key bounded listing and its body is never read.
func admitConsoleFloor(ctx context.Context, s Store, optDir, host, acct, ver, app string) error {
	path := VersionPath(optDir, acct, ver, app)
	program := FileProgram(path)
	if program != ConsoleProgram {
		return nil
	}
	var why string
	var err error
	if s == nil {
		err = errNoFloorStore
	} else {
		why, err = consoleFloorRefusal(ctx, s, path, program)
	}
	if err != nil {
		why = "the console floor could not be checked (" + err.Error() + ")"
	}
	if why == "" {
		return nil
	}
	return &ConsoleFloorError{Host: host, Version: ver, Reason: why}
}

// AbortBeforeEffect is the abort rule for an attempt the console floor
// refused (store write credential design §14, Paul's choice A of
// 2026-11-25), in one place. Every path whose repoint PointLive can refuse
// passes PointLive's error through it, with the undo of whatever it
// recorded for the attempt before the swap (most record nothing and pass
// no undo).
//
// When err is the floor's refusal (ErrConsoleFloor, a floor read that
// failed included), nothing was published: the attempt never ran. Each
// undo then runs, in order, every one even if an earlier one failed. An
// undo touches root's local state only, never the deployment store, so a
// cancellation cannot wait on the outage that caused the refusal; and it
// records no refusal, so the build counts as never tried and the next
// pass asks again. Any other error is returned as it is and nothing is
// undone: a repoint that failed for another reason may have moved the link.
func AbortBeforeEffect(err error, undo ...func() error) error {
	if !errors.Is(err, ErrConsoleFloor) {
		return err
	}
	var failed []error
	for _, u := range undo {
		if u == nil {
			continue
		}
		if uerr := u(); uerr != nil {
			failed = append(failed, uerr)
		}
	}
	if len(failed) == 0 {
		return err
	}
	return errors.Join(err, fmt.Errorf("cancelling the refused attempt: %w", errors.Join(failed...)))
}

// CheckConsoleFloor is admitConsoleFloor for a caller that must know the
// answer before work it would otherwise have to undo (named-unit recovery
// asks it before capturing a rollback attempt). It moves nothing; PointLive
// asks again at the swap.
func CheckConsoleFloor(ctx context.Context, s Store, optDir, host, acct, ver, app string) error {
	return admitConsoleFloor(ctx, s, optDir, host, acct, ver, app)
}

// consoleFloorAdmits is adoptHost's early ask of the same admission, before
// it converges capabilities or begins a history attempt for the build
// staged for rt at ver: false, with the reason printed, when it may not be
// pointed live. PointLive asks again at the swap; this only saves the work
// in between. Not recorded as a refusal: the floor and the bytes are read
// again next pass, and nothing was restarted.
func consoleFloorAdmits(ctx context.Context, s Store, optDir string, rt registry.Route, ver string) bool {
	err := admitConsoleFloor(ctx, s, optDir, rt.Host, RouteAccount(rt), ver, rt.App)
	if err == nil {
		return true
	}
	fmt.Printf("  %s, will retry\n", err)
	return false
}
