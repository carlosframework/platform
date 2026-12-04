package instancectl

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

const roleProbe Role = "probe"

func GVisorID(host string, role Role, gen uint64) (string, error) {
	if gen != 0 {
		return "", execsandbox.ErrUnsupported
	}
	if role == roleProbe && host == ProbeDirName {
		return "probe", nil
	}
	if role != RoleRun || !provision.ValidHostShape(host) {
		return "", execsandbox.ErrUnsupported
	}
	id := "run-" + provision.InstanceID(host)
	if !execsandbox.ValidID(id) {
		return "", execsandbox.ErrUnsupported
	}
	return id, nil
}
func GVisorUnitName(host string) string {
	if _, err := GVisorID(host, RoleRun, 0); err != nil {
		return ""
	}
	return UnitPrefixGVisor + Escape(provision.InstanceID(host)) + ".service"
}

type gvisorInputs struct {
	User             execsandbox.User
	NOFILE           execsandbox.Rlimit
	App, Live, Nonce string
}

func gvisorBundlePlan(host string, role Role, gen uint64, in gvisorInputs) ([]byte, execsandbox.MountLayout, error) {
	id, err := GVisorID(host, role, gen)
	if err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	iid := provision.InstanceID(host)
	args := []string{SystemBinary, "instance-exec", "--sandbox=gvisor", "run", iid}
	env := []string{"GOMEMLIMIT=241591905"}
	if role == roleProbe {
		iid = ProbeDirName
		nonce, err := hex.DecodeString(in.Nonce)
		if err != nil || len(nonce) != 32 {
			return nil, execsandbox.MountLayout{}, errors.New("invalid sandbox probe nonce")
		}
		args = []string{SystemBinary, "instance-probe", "--sandbox=gvisor"}
		env = append(env, "CARLOS_GVISOR_PROBE_NONCE="+in.Nonce, "CARLOS_GVISOR_PROBE_UID="+strconv.FormatUint(uint64(in.User.UID), 10), "CARLOS_GVISOR_PROBE_GID="+strconv.FormatUint(uint64(in.User.GID), 10))
	}
	if in.User.UID == 0 || in.User.GID == 0 || len(in.User.AdditionalGids) != 0 || in.NOFILE.Type != "RLIMIT_NOFILE" || in.NOFILE.Soft == 0 || in.NOFILE.Hard < in.NOFILE.Soft {
		return nil, execsandbox.MountLayout{}, errors.New("invalid sandbox guest identity or limits")
	}
	in.User.AdditionalGids = []uint32{}
	data := "/data/instances/" + iid
	run := "/run/carlos/instances/" + iid
	layout, err := execsandbox.NewMountLayout([]execsandbox.BindMount{
		{Destination: SystemBinary, Source: SystemBinary, File: true, ReadOnly: true},
		{Destination: "/opt/carlos/app", Source: in.App, File: true, ReadOnly: true},
		{Destination: LiveDir, Source: in.Live, ReadOnly: true},
		{Destination: data, Source: data},
		{Destination: run, Source: run},
	})
	if err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	spec := execsandbox.Spec{Version: "1.0.2", Process: execsandbox.Process{
		User: in.User, Args: args, Env: env, Cwd: data, Capabilities: execsandbox.EmptyCapabilities(), NoNewPrivileges: true, Rlimits: []execsandbox.Rlimit{in.NOFILE},
	}, Root: execsandbox.Root{Path: execsandbox.RootfsDir(id), Readonly: true}, Mounts: layout.Mounts, Linux: execsandbox.Linux{Namespaces: execsandbox.PrivateNamespaces()}}
	raw, err := json.Marshal(spec)
	return raw, layout, err
}

func (s *Server) gvisorBundle(host string, role Role, gen uint64) ([]byte, error) {
	raw, _, err := s.gvisorBundleLayout(host, role, gen)
	return raw, err
}
func (s *Server) gvisorBundleLayout(host string, role Role, gen uint64) ([]byte, execsandbox.MountLayout, error) {
	if _, err := GVisorID(host, role, gen); err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	app, live, err := s.gvisorExecutable(host, role, execsandbox.CheckRootDir, execsandbox.OpenRootFile)
	if err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	if err := gvisorRegularExecutable(SystemBinary, execsandbox.OpenRootFile); err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	user, err := readCarlosUser()
	if err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	nofile, err := s.gvisorNOFILE()
	if err != nil {
		return nil, execsandbox.MountLayout{}, err
	}
	nonce := ""
	if role == roleProbe {
		nonce = s.gvisorProbeNonce
	}
	return gvisorBundlePlan(host, role, gen, gvisorInputs{User: user, NOFILE: nofile, App: app, Live: live, Nonce: nonce})
}

// Only package tests supply these operations, to observe writes without root.
// Production always uses the checked constructor, writers and verifier below.
type gvisorBundleOps struct {
	state       func(string) error // nil: no state directory
	layout      func(string, Role, uint64) ([]byte, execsandbox.MountLayout, error)
	writeRootfs func(string, execsandbox.MountLayout) error
	writeBundle func(string, []byte) error
	verify      func(string, Role, uint64) error
}

// Callers hold the original-run fence and prove the old invocation idle before
// writing. Cleanup belongs to that fence's stop proof, never to this writer.
func (s *Server) writeGVisorBundle(host string, role Role, gen uint64) (id string, raw []byte, err error) {
	id, err = GVisorID(host, role, gen)
	if err != nil {
		return "", nil, err
	}
	ops := gvisorBundleOps{layout: s.gvisorBundleLayout, writeRootfs: execsandbox.WriteRootfs, writeBundle: execsandbox.WriteBundle, verify: s.verifyGVisorBundle}
	if s.gvisorBundleTestOps != nil {
		ops = *s.gvisorBundleTestOps
	}
	var layout execsandbox.MountLayout
	raw, layout, err = ops.layout(host, role, gen)
	if err != nil {
		return "", nil, err
	}
	if err = ops.writeRootfs(id, layout); err != nil {
		return "", nil, err
	}
	if err = ops.writeBundle(id, raw); err != nil {
		return "", nil, err
	}
	if err = ops.verify(host, role, gen); err != nil {
		return "", nil, err
	}
	return id, raw, nil
}
func (s *Server) verifyGVisorBundle(host string, role Role, gen uint64) error {
	id, err := GVisorID(host, role, gen)
	if err != nil {
		return err
	}
	want, layout, err := s.gvisorBundleLayout(host, role, gen)
	if err != nil {
		return err
	}
	raw, err := execsandbox.ReadBundle(id)
	if err != nil {
		return err
	}
	// Exact bytes also assert ro on the platform, app and live binds. Host
	// ProtectSystem does not prove the guest sees those mounts read-only.
	if err = execsandbox.CompareBundle(raw, want); err != nil {
		return err
	}
	return execsandbox.VerifyRootfs(id, layout)
}

func readCarlosUser() (execsandbox.User, error) {
	f, err := execsandbox.OpenRootFile("/etc/passwd")
	if err != nil {
		return execsandbox.User{}, err
	}
	defer f.Close()
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return execsandbox.User{}, err
	}
	if len(raw) > limit {
		return execsandbox.User{}, errors.New("sandbox passwd exceeds limit")
	}
	return parseCarlosUser(raw)
}
func parseCarlosUser(raw []byte) (execsandbox.User, error) {
	var user execsandbox.User
	found := false
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		fields := strings.Split(string(line), ":")
		if fields[0] != "carlos" {
			continue
		}
		if found || len(fields) != 7 {
			return user, errors.New("invalid sandbox carlos passwd entry")
		}
		uid, e1 := strconv.ParseUint(fields[2], 10, 32)
		gid, e2 := strconv.ParseUint(fields[3], 10, 32)
		if e1 != nil || e2 != nil || uid == 0 || gid == 0 {
			return user, errors.New("invalid sandbox carlos uid or gid")
		}
		user = execsandbox.User{UID: uint32(uid), GID: uint32(gid), AdditionalGids: []uint32{}}
		found = true
	}
	if !found {
		return user, errors.New("sandbox carlos passwd entry missing")
	}
	return user, nil
}
func (s *Server) gvisorNOFILE() (execsandbox.Rlimit, error) {
	if s.Systemctl == nil {
		return execsandbox.Rlimit{}, errors.New("sandbox native limits unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), DeadlineControl)
	defer cancel()
	out, err := s.Systemctl(ctx, "show", "--property=DefaultLimitNOFILE", "--property=DefaultLimitNOFILESoft")
	if err != nil {
		return execsandbox.Rlimit{}, err
	}
	props := parseShow(out)
	soft, e1 := strconv.ParseUint(props["DefaultLimitNOFILESoft"], 10, 64)
	hard, e2 := strconv.ParseUint(props["DefaultLimitNOFILE"], 10, 64)
	if e1 != nil || e2 != nil || soft == 0 || hard < soft {
		return execsandbox.Rlimit{}, errors.New("invalid sandbox native NOFILE limits")
	}
	return execsandbox.Rlimit{Type: "RLIMIT_NOFILE", Soft: soft, Hard: hard}, nil
}

func (s *Server) gvisorExecutable(host string, role Role, checkDir func(string) error, openFile func(string) (*os.File, error)) (string, string, error) {
	return s.gvisorExecutableWith(host, role, checkDir, openFile, filepath.EvalSymlinks)
}
func (s *Server) gvisorExecutableWith(host string, role Role, checkDir func(string) error, openFile func(string) (*os.File, error), resolve func(string) (string, error)) (string, string, error) {
	if _, err := GVisorID(host, role, 0); err != nil {
		return "", "", err
	}
	iid := provision.InstanceID(host)
	if role == roleProbe {
		iid = ProbeDirName
	}
	if !filepath.IsAbs(s.ExeRoot) || filepath.Clean(s.ExeRoot) != s.ExeRoot {
		return "", "", errors.New("invalid sandbox executable root")
	}
	dir := filepath.Join(s.ExeRoot, iid)
	live := filepath.Join(dir, "live")
	if err := checkDir(dir); err != nil {
		return "", "", err
	}
	if err := checkDir(live); err != nil {
		return "", "", err
	}
	link, err := os.Readlink(filepath.Join(dir, "app"))
	if err != nil {
		return "", "", err
	}
	var staged *StagedExe
	if role == roleProbe {
		if link != SystemBinary {
			return "", "", ErrStagedExe
		}
	} else if link == filepath.Join(LiveDir, host) {
		if err := checkDir(LiveDir); err != nil {
			return "", "", err
		}
	} else {
		saved, ok := s.gvisorStaged.Load(host)
		if !ok {
			return "", "", ErrStagedExe
		}
		x := saved.(StagedExe)
		if x.Path != link {
			return "", "", ErrStagedExe
		}
		staged = &x
	}
	resolved, err := resolve(filepath.Join(dir, "app"))
	if err != nil {
		return "", "", err
	}
	if staged != nil && resolved != staged.Path {
		return "", "", ErrStagedExe
	}
	if err := gvisorRegularExecutable(resolved, openFile); err != nil {
		return "", "", err
	}
	if staged != nil {
		if err := s.validateStagedExe(host, *staged); err != nil {
			return "", "", err
		}
	}
	entries, err := os.ReadDir(live)
	if err != nil {
		return "", "", err
	}
	if len(entries) != 1 || entries[0].Name() != host {
		return "", "", errors.New("sandbox live directory differs from prepared layout")
	}
	back, err := os.Readlink(filepath.Join(live, host))
	if err != nil || back != "../app" {
		return "", "", errors.New("sandbox live link differs from prepared layout")
	}
	return resolved, live, nil
}

func gvisorRegularExecutable(path string, openFile func(string) (*os.File, error)) error {
	f, err := openFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("sandbox executable is not a regular executable: %s", path)
	}
	return nil
}
