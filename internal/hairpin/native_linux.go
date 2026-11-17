//go:build linux

package hairpin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/systemd"
	"golang.org/x/sys/unix"
)

func Identity(pid int) (Process, error) {
	var p Process
	if pid <= 0 {
		return p, fmt.Errorf("%w: process PID invalid", ErrConfig)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return p, err
	}
	// comm may contain spaces and parentheses; starttime is field 22.
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return p, fmt.Errorf("%w: process stat has no closing comm delimiter", ErrConfig)
	}
	fields := strings.Fields(string(b[i+1:]))
	if len(fields) < 20 {
		return p, fmt.Errorf("%w: process stat lacks start time", ErrConfig)
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return p, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return p, err
	}
	return Process{PID: pid, Start: fields[19], Boot: strings.TrimSpace(string(boot))}, nil
}

func Authenticate(ctx context.Context, conn net.Conn, p Process) error {
	u, err := user.Lookup("carlos")
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("%w: peer connection is not Unix", ErrConfig)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var inner error
	err = raw.Control(func(fd uintptr) { cred, inner = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	if err != nil || inner != nil || cred == nil || int(cred.Uid) != uid || int(cred.Pid) != p.PID {
		return fmt.Errorf("%w: peer credentials unavailable or do not match agent", ErrConfig)
	}
	return Current(ctx, p)
}
func MainProcess(ctx context.Context) (Process, error) {
	raw, err := systemd.Command(systemd.Systemctl, "show", "carlos-edge.service", "--property=MainPID", "--property=LoadState").CombinedOutput(ctx)
	fields := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			fields[k] = v
		}
	}
	if fields["LoadState"] == "not-found" && (fields["MainPID"] == "0" || fields["MainPID"] == "") {
		return Process{}, nil
	}
	if err != nil {
		return Process{}, err
	}
	pid, err := strconv.Atoi(fields["MainPID"])
	if err != nil || pid < 0 {
		return Process{}, fmt.Errorf("%w: systemd MainPID invalid", ErrConfig)
	}
	if pid == 0 {
		return Process{}, nil
	}
	return Identity(pid)
}
func Current(ctx context.Context, p Process) error {
	now, err := MainProcess(ctx)
	if err != nil || p.PID <= 0 || now != p {
		return fmt.Errorf("%w: process is not the current agent", ErrConfig)
	}
	return nil
}

// Acquire serializes changes, the #367 refresh and both probe variants across
// root processes. The caller must provide a deadline. No background poll exists.
func Acquire(ctx context.Context) (*Lease, error) {
	c, err := Load()
	if err != nil || c == nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, fmt.Errorf("%w: lock context has no deadline", ErrConfig)
	}
	if err := os.Mkdir(RuntimeDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, RuntimeDir+"/lock", &unix.OpenHow{Flags: unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_CREAT, Mode: 0600, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "hairpin lock")
	fail := func(err error) (*Lease, error) { f.Close(); return nil, err }
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0777 != 0600 || st.Nlink != 1 {
		return fail(fmt.Errorf("%w: lock metadata invalid", ErrConfig))
	}
	// The protected directory is read through the file checker as well.
	if _, err := hostenv.ReadGroupFile(RuntimeDir+"/lock", 0, 0600); err != nil {
		return fail(err)
	}
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fail(err)
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fail(ctx.Err())
		case <-timer.C:
		}
	}
	l := &Lease{Config: *c, lock: f}
	b, err := hostenv.ReadGroupFile(RuntimeDir+"/state.json", 0, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil || json.Unmarshal(b, &l.State) != nil {
		return fail(fmt.Errorf("%w: saved state unreadable or invalid", ErrConfig))
	}
	return l, nil
}
func (l *Lease) Close() { l.lock.Close() }
func (l *Lease) Save(state State) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	// Only root can create these siblings. A prior interrupted write is replaced
	// without following its leaf; no agent-owned directory appears in the path.
	path := RuntimeDir + "/state.new"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		if err = os.Remove(path); err != nil {
			return err
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	}
	if err != nil {
		return err
	}
	defer os.Remove(path)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err = os.Rename(path, RuntimeDir+"/state.json"); err != nil {
		return err
	}
	dir, err := os.Open(RuntimeDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = dir.Sync(); err == nil {
		l.State = state
	}
	return err
}

func run(ctx context.Context, input string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	if input != "" {
		c.Stdin = strings.NewReader(input)
	}
	out, err := c.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("group_hairpin_operation: %s: %w", args[0], err)
	}
	return out, nil
}

// nft's numeric, stateless output has stable tokens. Comparing every token
// refuses an extra rule, chain, port, address or conntrack bypass as well as a
// missing rule. No request text enters either the script or the comparison.
func (l *Lease) Verify(ctx context.Context) error {
	want, err := l.Config.Rules()
	if err != nil {
		return err
	}
	got, err := run(ctx, "", "nft", "-s", "-nn", "-y", "list", "table", "inet", Table)
	if err != nil {
		return err
	}
	compact := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if compact(string(got)) != compact(want) {
		return fmt.Errorf("%w: nft readback differs: got=%q want=%q", ErrConfig, string(got[:min(len(got), 8192)]), want)
	}
	return nil
}
func (l *Lease) Install(ctx context.Context) error {
	rules, err := l.Config.Rules()
	if err != nil {
		return err
	}
	// add is idempotent for a table. Delete+recreate in this single transaction
	// replaces only our table, never the independently owned IMDS denial.
	_, err = run(ctx, "add table inet "+Table+"\ndelete table inet "+Table+"\n"+rules, "nft", "-f", "-")
	return err
}
func (l *Lease) Addresses(ctx context.Context, on bool) error {
	// Refuse a replaced or foreign interface before modifying anything.
	found, err := l.dummyPresent(ctx)
	if err != nil {
		return err
	}
	if !found {
		if !on {
			return nil
		}
		return fmt.Errorf("%w: address assignment requires dummy interface", ErrConfig)
	}
	if !on {
		_, err = run(ctx, "", "ip", "-4", "addr", "flush", "dev", Interface)
		if err != nil {
			return err
		}
		if err := l.CheckAddresses(ctx, false); err != nil {
			return err
		}
		raw, err := run(ctx, "", "ip", "-j", "-4", "route", "show", "table", "local", "dev", Interface)
		if err != nil {
			return err
		}
		var routes []json.RawMessage
		if json.Unmarshal(raw, &routes) != nil || routes == nil || len(routes) != 0 {
			return fmt.Errorf("%w: local routes remain or route inventory invalid", ErrConfig)
		}
		return nil
	}
	for _, setting := range []struct{ name, value string }{{"arp_ignore", "1"}, {"arp_announce", "2"}} {
		b, err := os.ReadFile(filepath.Join("/proc/sys/net/ipv4/conf/all", setting.name))
		if err != nil || strings.TrimSpace(string(b)) != setting.value {
			return fmt.Errorf("%w: ARP suppression setting invalid", ErrConfig)
		}
	}
	// No broader destination can reach the interface, even after a partial
	// activation. Removing old addresses precedes every new assignment.
	if _, err = run(ctx, "", "ip", "-4", "addr", "flush", "dev", Interface); err != nil {
		return err
	}
	for _, ip := range l.Config.PublicIPs {
		if _, err = run(ctx, "", "ip", "addr", "add", ip+"/32", "dev", Interface); err != nil {
			return err
		}
		// Without a preferred primary source, Linux selects the destination EIP as
		// the client source. Replies to its ephemeral port would meet the fence.
		if _, err = run(ctx, "", "ip", "route", "replace", "table", "local", "local", ip+"/32", "dev", Interface, "src", l.Config.PrimaryIPv4); err != nil {
			return err
		}
	}
	return l.CheckAddresses(ctx, true)
}

// WatchExit uses a kernel process descriptor, not a new polling cadence. The
// descriptor pins the process across PID reuse. Call cancel on failed enable.
func WatchExit(p Process, exited func()) (func(), error) {
	fd, err := unix.PidfdOpen(p.PID, 0)
	if err != nil {
		return nil, err
	}
	now, err := Identity(p.PID)
	if err != nil || now != p {
		unix.Close(fd)
		return nil, fmt.Errorf("%w: process identity changed while opening pidfd", ErrConfig)
	}
	stopR, stopW, err := os.Pipe()
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	go func() {
		defer unix.Close(fd)
		defer stopR.Close()
		defer stopW.Close()
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(stopR.Fd()), Events: unix.POLLIN}}
		for {
			_, err := unix.Poll(fds, -1)
			if err == unix.EINTR {
				continue
			}
			if err == nil && fds[0].Revents != 0 {
				exited()
			}
			return
		}
	}()
	return func() { stopW.Close() }, nil
}

func Load() (*Config, error) { return loadSnapshot() }

// Prepare creates only the dormant interface. It never assigns an EIP.
func (l *Lease) Prepare(ctx context.Context) error {
	present, err := l.dummyPresent(ctx)
	if err != nil {
		return err
	}
	if !present {
		if _, err = run(ctx, "", "ip", "link", "add", Interface, "type", "dummy"); err != nil {
			return err
		}
	}
	if err := l.CheckAddresses(ctx, false); err != nil {
		return err
	}
	if _, err := run(ctx, "", "ip", "link", "set", "dev", Interface, "up"); err != nil {
		return err
	}
	if err := l.Install(ctx); err != nil {
		return err
	}
	return l.Verify(ctx)
}

// Read back the complete IPv4 inventory. An extra non-ingress address must
// never inherit the exemption or be silently treated as an ingress address.
func (l *Lease) CheckAddresses(ctx context.Context, on bool) error {
	raw, err := run(ctx, "", "ip", "-j", "-4", "addr", "show", "dev", Interface)
	if err != nil {
		return err
	}
	// With -4, ip omits an existing interface that has no IPv4 addresses.
	// The command must succeed; a missing interface still refuses above.
	if !on && strings.TrimSpace(string(raw)) == "[]" {
		return nil
	}
	var links []struct {
		Addrs []struct {
			Local  string `json:"local"`
			Prefix int    `json:"prefixlen"`
		} `json:"addr_info"`
	}
	if json.Unmarshal(raw, &links) != nil || len(links) != 1 {
		return fmt.Errorf("%w: address inventory invalid", ErrConfig)
	}
	seen := map[string]bool{}
	for _, a := range links[0].Addrs {
		if !on || a.Prefix != 32 || !slices.Contains(l.Config.PublicIPs, a.Local) || seen[a.Local] {
			return fmt.Errorf("%w: address inventory contains unexpected or duplicate entry", ErrConfig)
		}
		seen[a.Local] = true
	}
	if on && len(seen) != len(l.Config.PublicIPs) {
		return fmt.Errorf("%w: address inventory missing ingress entries", ErrConfig)
	}
	return nil
}

func (l *Lease) dummyPresent(ctx context.Context) (bool, error) {
	raw, err := run(ctx, "", "ip", "-j", "-d", "link", "show")
	if err != nil {
		return false, err
	}
	var links []struct {
		Name     string `json:"ifname"`
		LinkInfo struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
	}
	if json.Unmarshal(raw, &links) != nil {
		return false, fmt.Errorf("%w: link inventory invalid", ErrConfig)
	}
	found := false
	for _, link := range links {
		if link.Name == Interface {
			if link.LinkInfo.Kind != "dummy" {
				return false, fmt.Errorf("%w: hairpin interface is not dummy", ErrConfig)
			}
			found = true
		}
	}

	return found, nil
}
