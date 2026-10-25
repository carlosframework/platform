package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// dialEnv names the one variable the operator sets, in the processes file,
// to say which addresses GET /facts?try= may connect to: a comma-separated
// list of host:port, each compared as a whole string.
const dialEnv = "WITNESS_DIAL"

// paths are the fixed places the facts probe. Tests point them at a
// temporary directory; production uses defaultPaths.
type paths struct {
	RootProbe string // created O_CREAT|O_EXCL to learn whether / is writable
	EtcCarlos string // listed to learn whether the platform's config is visible
	Secret    string // read to learn whether a 0600 file was widened at ship
	Setid     string // statted for its mode, set-id bits included
}

var defaultPaths = paths{
	RootProbe: "/witness-write",
	EtcCarlos: "/etc/carlos",
	Secret:    "/app/secret",
	Setid:     "/app/setid",
}

// sources is everything the facts read from the process and the world, so
// a test can answer each from a fixture.
type sources struct {
	paths      paths
	pid        func() int
	uid        func() int
	getwd      func() (string, error)
	args       func() []string
	exe        func() (string, error)
	getenv     func(string) string
	mountinfo  func() ([]byte, error)
	lstat      func(string) (fs.FileInfo, error)
	create     func(path string) error // create path exclusively, then remove it
	readDir    func(string) error
	readFile   func(string) error
	lookupHost func(ctx context.Context, host string) ([]string, error)
	mmapWX     func() error
	dial       func(ctx context.Context, addr string) error
}

func realSources(p paths) sources {
	return sources{
		paths:  p,
		pid:    os.Getpid,
		uid:    os.Getuid,
		getwd:  os.Getwd,
		args:   func() []string { return os.Args },
		exe:    func() (string, error) { return os.Readlink("/proc/self/exe") },
		getenv: os.Getenv,
		mountinfo: func() ([]byte, error) {
			return os.ReadFile("/proc/self/mountinfo")
		},
		lstat:   os.Lstat,
		create:  createThenRemove,
		readDir: func(d string) error { _, err := os.ReadDir(d); return err },
		readFile: func(f string) error {
			_, err := os.ReadFile(f)
			return err
		},
		lookupHost: net.DefaultResolver.LookupHost,
		mmapWX:     realMmapWX,
		dial: func(ctx context.Context, addr string) error {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				return err
			}
			return c.Close()
		},
	}
}

// createThenRemove makes path with O_CREAT|O_EXCL and removes it again.
func createThenRemove(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(path)
}

// Facts is the JSON body of GET /facts.
type Facts struct {
	PID               int               `json:"pid"`
	UID               int               `json:"uid"`
	Cwd               string            `json:"cwd"`
	Argv              []string          `json:"argv"`
	Exe               string            `json:"exe"`
	RootFstype        string            `json:"root_fstype"`
	RootMode          string            `json:"root_mode"`
	Mounts            []string          `json:"mounts"`
	CarlosEnv         map[string]string `json:"carlos_env"`
	DBDirWritable     bool              `json:"db_dir_writable"`
	RootWritable      bool              `json:"root_writable"`
	EtcCarlosReadable bool              `json:"etc_carlos_readable"`
	SecretReadable    bool              `json:"secret_readable"`
	SetidMode         string            `json:"setid_mode"`
	Resolved          string            `json:"resolved"`
	WxMmap            *string           `json:"wx_mmap"`
	DialTargets       []string          `json:"dial_targets"`
	Try               *Try              `json:"try,omitempty"`
	// Errs holds the error behind each false or failed fact, by its name,
	// so ENOENT can be told from EACCES.
	Errs map[string]string `json:"errs,omitempty"`
}

// Try is the answer to ?try=: Err is null when the connect succeeded.
type Try struct {
	Addr string  `json:"addr"`
	Err  *string `json:"err"`
}

// probeMu serialises the two O_CREAT|O_EXCL write probes. Their file names
// are fixed, so two /facts calls at once would collide on EEXIST and
// report an unwritable directory that is writable.
var probeMu sync.Mutex

// carlosVars are the three variables a platform launch sets.
var carlosVars = []string{"CARLOS_SOCKET", "CARLOS_DB", "CARLOS_HOST"}

// gather reads every fact. try is the ?try= value, "" for none.
func gather(ctx context.Context, s sources, try string) Facts {
	f := Facts{
		PID:       s.pid(),
		UID:       s.uid(),
		Argv:      s.args(),
		CarlosEnv: map[string]string{},
		Errs:      map[string]string{},
	}
	note := func(name string, err error) {
		if err != nil {
			f.Errs[name] = err.Error()
		}
	}
	cwd, err := s.getwd()
	f.Cwd = cwd
	note("cwd", err)
	f.Exe, err = s.exe()
	note("exe", err)

	raw, err := s.mountinfo()
	note("mounts", err)
	f.Mounts = mountLines(raw)
	f.RootFstype = rootFstype(f.Mounts)

	if fi, err := s.lstat("/"); err != nil {
		f.RootMode = "error: " + err.Error()
	} else {
		f.RootMode = modeString(fi.Mode())
	}
	if fi, err := s.lstat(s.paths.Setid); err != nil {
		f.SetidMode = "error: " + err.Error()
	} else {
		f.SetidMode = modeString(fi.Mode())
	}

	for _, v := range carlosVars {
		f.CarlosEnv[v] = s.getenv(v)
	}
	probeMu.Lock()
	if db := s.getenv("CARLOS_DB"); db != "" {
		err = s.create(filepath.Join(filepath.Dir(db), "witness-write"))
		f.DBDirWritable = err == nil
		note("db_dir_writable", err)
	} else {
		note("db_dir_writable", errors.New("CARLOS_DB is not set"))
	}
	err = s.create(s.paths.RootProbe)
	f.RootWritable = err == nil
	note("root_writable", err)
	probeMu.Unlock()
	err = s.readDir(s.paths.EtcCarlos)
	f.EtcCarlosReadable = err == nil
	note("etc_carlos_readable", err)
	err = s.readFile(s.paths.Secret)
	f.SecretReadable = err == nil
	note("secret_readable", err)

	lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	addrs, err := s.lookupHost(lctx, "example.com")
	cancel()
	switch {
	case err != nil:
		f.Resolved = "error: " + err.Error()
	case len(addrs) == 0:
		f.Resolved = "error: no addresses"
	default:
		f.Resolved = addrs[0]
	}

	if err := s.mmapWX(); err != nil {
		e := err.Error()
		f.WxMmap = &e
	}

	f.DialTargets = dialTargets(s.getenv(dialEnv))
	if try != "" {
		t := &Try{Addr: try}
		switch {
		case !contains(f.DialTargets, try):
			e := "not in " + dialEnv + ": not dialled"
			t.Err = &e
		default:
			if err := s.dial(ctx, try); err != nil {
				e := err.Error()
				t.Err = &e
			}
		}
		f.Try = t
	}
	if len(f.Errs) == 0 {
		f.Errs = nil
	}
	return f
}

func dialTargets(v string) []string {
	out := []string{}
	for _, t := range strings.Split(v, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// modeString is a mode as octal with a leading zero and the set-id and
// sticky bits in their Unix places: "0755", "01777", "04755".
func modeString(m fs.FileMode) string {
	bits := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return "0" + strconv.FormatUint(uint64(bits), 8)
}

// mountLines is the non-empty lines of a mountinfo file.
func mountLines(raw []byte) []string {
	out := []string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// rootFstype is the filesystem type of the mount at "/": the last such
// line, since a later mount covers an earlier one. A mountinfo line is
// "id parent maj:min root mountpoint options [optional...] - fstype source
// superoptions"; "" when no line mounts "/".
func rootFstype(lines []string) string {
	fstype := ""
	for _, l := range lines {
		fields := strings.Fields(l)
		if len(fields) < 5 || fields[4] != "/" {
			continue
		}
		for i := 6; i < len(fields)-1; i++ {
			if fields[i] == "-" {
				fstype = fields[i+1]
				break
			}
		}
	}
	return fstype
}
