//go:build linux

package stopevidence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

type fdOps struct {
	readDir  func(string) ([]os.DirEntry, error)
	readlink func(string) (string, error)
	stat     func(string) (os.FileInfo, error)
}

func realFDOps() fdOps { return fdOps{os.ReadDir, os.Readlink, os.Stat} }

func FDHolders(procRoot string, paths []string) ([]int, error) {
	return fdHolders(context.Background(), procRoot, paths, realFDOps())
}

func fdHolders(ctx context.Context, procRoot string, paths []string, ops fdOps) ([]int, error) {
	if ctx == nil || !filepath.IsAbs(procRoot) || len(paths) == 0 {
		return nil, ErrInvalidInput
	}
	wanted := make(map[string]bool, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return nil, ErrInvalidInput
		}
		wanted[filepath.Clean(path)] = true
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := ops.readDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrIncomplete, err)
	}
	var holders []int
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		pidDir := filepath.Join(procRoot, entry.Name())
		tasks, err := readProcDir(filepath.Join(pidDir, "task"), pidDir, ops)
		if err != nil {
			return nil, fmt.Errorf("%w: pid %d: %w", ErrIncomplete, pid, err)
		}
		found := false
		for _, task := range tasks {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			tid, err := strconv.Atoi(task.Name())
			if err != nil || tid <= 0 {
				continue
			}
			taskDir := filepath.Join(pidDir, "task", task.Name())
			fdDir := filepath.Join(taskDir, "fd")
			fds, err := readProcDir(fdDir, taskDir, ops)
			if err != nil {
				return nil, fmt.Errorf("%w: pid %d tid %d: %w", ErrIncomplete, pid, tid, err)
			}
			for _, fd := range fds {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				target, err := ops.readlink(filepath.Join(fdDir, fd.Name()))
				if procGone(err) {
					continue
				}
				if err != nil {
					return nil, fmt.Errorf("%w: pid %d tid %d fd %s: %w", ErrIncomplete, pid, tid, fd.Name(), err)
				}
				if !filepath.IsAbs(target) {
					continue
				}
				if wanted[filepath.Clean(target)] || wanted[filepath.Clean(strings.TrimSuffix(target, " (deleted)"))] {
					found = true
				}
			}
		}
		if found {
			holders = append(holders, pid)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Ints(holders)
	return holders, nil
}

func scanFDs(ctx context.Context, root string, paths []string) ([]int, error) {
	return fdHolders(ctx, root, paths, realFDOps())
}

func procGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func readProcDir(path, owner string, ops fdOps) ([]os.DirEntry, error) {
	entries, err := ops.readDir(path)
	if procGone(err) {
		if _, ownerErr := ops.stat(owner); procGone(ownerErr) {
			return nil, nil
		} else if ownerErr != nil {
			return nil, ownerErr
		}
	}
	return entries, err
}
