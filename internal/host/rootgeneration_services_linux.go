//go:build linux

package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/rootstate"
	"golang.org/x/sys/unix"
)

type generationService struct {
	group, executable string
	main              int
	selected          rootstate.FileIdentity
}

func generationServiceReader(ctx context.Context) func(string, []byte) (bool, error) {
	units := map[string]generationService{}
	return func(path string, status []byte) (bool, error) {
		raw, err := generationRead(path + "/cgroup")
		if err != nil {
			return false, err
		}
		group := strings.TrimPrefix(strings.TrimSpace(string(raw)), "0::")
		if !strings.HasPrefix(group, "/") || strings.Contains(group, "\n") || strings.Contains(group, "/carlos-instances.slice/") {
			return false, os.ErrPermission
		}
		unit := filepath.Base(group)
		for _, part := range strings.Split(group, "/") {
			if strings.HasSuffix(part, ".service") {
				unit = part
				break
			}
		}
		if !strings.HasSuffix(unit, ".service") && group != "/init.scope" {
			return false, os.ErrPermission
		}
		s, ok := units[unit]
		if !ok {
			if group == "/init.scope" {
				s = generationService{group: group, main: 1}
			} else {
				out, err := exec.CommandContext(ctx, "systemctl", "show", unit, "-p", "ControlGroup", "-p", "MainPID", "-p", "ExecStart", "-p", "FragmentPath", "-p", "DropInPaths").Output()
				if err != nil {
					return false, err
				}
				props := map[string]string{}
				for _, line := range strings.Split(string(out), "\n") {
					if k, v, ok := strings.Cut(line, "="); ok {
						props[k] = v
					}
				}
				s.group, s.main = props["ControlGroup"], 0
				s.main, err = strconv.Atoi(props["MainPID"])
				if err != nil || s.main <= 0 || props["FragmentPath"] == "" {
					return false, os.ErrPermission
				}
				for _, file := range append([]string{props["FragmentPath"]}, strings.Fields(props["DropInPaths"])...) {
					file, err = filepath.EvalSymlinks(file)
					if err != nil {
						return false, err
					}
					f, err := rootstate.OpenTrustedFile(file)
					if err != nil {
						return false, err
					}
					f.Close()
				}
				_, tail, found := strings.Cut(props["ExecStart"], "path=")
				if !found {
					return false, os.ErrPermission
				}
				s.executable, _, _ = strings.Cut(tail, " ;")
				if unit == "carlos-edge.service" && s.executable == "/opt/carlos/system/guard/carlos" {
					if !generationGuardEdgeStart(unit, props["ExecStart"]) {
						return false, os.ErrPermission
					}
					if _, err := readRootFloorBinary("/opt/carlos", s.executable); err != nil {
						return false, err
					}
					selected, err := readRootFloorBinary("/opt/carlos", "/opt/carlos/carlos")
					if err != nil {
						return false, err
					}
					s.selected = selected.File
				}
			}
			units[unit] = s
		}
		supervisor := generationServiceSupervisor(unit, group, s.group, status, s.main)
		if !generationServiceGroup(group, s.group) && !supervisor {
			return false, os.ErrPermission
		}
		name, err := os.Readlink(path + "/exe")
		if err != nil {
			return false, err
		}
		actual, err := generationServiceExecutable(path, name)
		if err != nil {
			return false, fmt.Errorf("%s: %w", name, err)
		}

		// Non-root services may execute only the program selected by their
		// root-owned unit. UID and a service-looking cgroup are insufficient.
		if _, err := generationRootTask(status); err != nil || s.selected != (rootstate.FileIdentity{}) {
			want, e := generationIdentity(s.executable)
			if s.selected != (rootstate.FileIdentity{}) {
				want, e = s.selected, nil
			}
			if e != nil || want != actual {
				return false, os.ErrPermission
			}
		}
		mainGroup, err := generationRead("/proc/" + strconv.Itoa(s.main) + "/cgroup")
		mainPath := strings.TrimPrefix(strings.TrimSpace(string(mainGroup)), "0::")
		if err != nil || (!generationServiceGroup(mainPath, s.group) && !(supervisor && mainPath == group)) {
			return false, os.ErrPermission
		}
		return true, nil
	}
}

func generationGuardEdgeStart(unit, start string) bool {
	if unit != "carlos-edge.service" || strings.Count(start, "{") != 1 || strings.Count(start, "}") != 1 {
		return false
	}
	fields := strings.Split(start, " ; ")
	return len(fields) >= 4 && fields[0] == "{ path=/opt/carlos/system/guard/carlos" &&
		fields[1] == "argv[]=/opt/carlos/system/guard/carlos system guard-exec edge" && fields[2] == "ignore_errors=no"
}

func generationServiceGroup(group, base string) bool {
	if group == base && base != "" {
		return true
	}
	if filepath.Clean(group) != group || base == "" || !strings.HasPrefix(group, base+"/") {
		return false
	}
	for p := group; ; p = filepath.Dir(p) {
		var st unix.Stat_t
		if unix.Lstat(filepath.Join("/sys/fs/cgroup", p), &st) != nil || st.Uid != 0 || st.Mode&0022 != 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return false
		}
		if p == base {
			return true
		}
	}
}

func generationServiceExecutable(task, name string) (rootstate.FileIdentity, error) {
	var zero rootstate.FileIdentity
	if !filepath.IsAbs(name) || filepath.Clean(name) != name || name == "/" {
		return zero, os.ErrPermission
	}
	root, err := os.Open(task + "/root")
	if err != nil {
		return zero, err
	}
	defer root.Close()
	fd, err := unix.FcntlInt(root.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return zero, err
	}
	defer func() { unix.Close(fd) }()
	parts := strings.Split(strings.TrimPrefix(name, "/"), "/")
	for i := 0; ; i++ {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return zero, err
		}
		kind := uint32(unix.S_IFDIR)
		if i == len(parts) {
			kind = unix.S_IFREG
		}
		if st.Uid != 0 || st.Mode&unix.S_IFMT != kind || st.Mode&0022 != 0 || (kind == unix.S_IFREG && st.Nlink != 1) {
			return zero, os.ErrPermission
		}
		if i == len(parts) {
			id := rootstate.FileIdentity{Device: uint64(st.Dev), Inode: st.Ino}
			actual, err := generationIdentity(task + "/exe")
			if err != nil || actual != id {
				return zero, os.ErrPermission
			}
			return id, nil
		}
		next, err := unix.Openat(fd, parts[i], unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return zero, err
		}
		unix.Close(fd)
		fd = next
	}
}

func generationServiceSupervisor(unit, group, base string, status []byte, main int) bool {
	if unit != "carlos-edge.service" || base == "" || filepath.Clean(base) != base || group != base+"/supervise" || main <= 0 {
		return false
	}
	tgid := ""
	for _, line := range strings.Split(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "Tgid:"); ok {
			if tgid != "" {
				return false
			}
			tgid = strings.TrimSpace(value)
		}
	}
	return tgid == strconv.Itoa(main)
}
