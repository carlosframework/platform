// Command fakeplugin stands in for session-manager-plugin in the
// grouprollaws session tests. Its environment is the adapter's isolated
// one, so it takes its instructions from $TMPDIR/fakeplugin.json and
// records what it saw in $TMPDIR/fakeplugin-record.json (and each
// --version call as a line in $TMPDIR/fakeplugin-version.log).
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type control struct {
	Version    string `json:"version"`
	Mode       string `json:"mode"` // frame (default), hang, flood, exit, latebanner
	Body       string `json:"body"`
	Code       string `json:"code"`
	Exit       int    `json:"exit"`
	FloodTotal int    `json:"flood_total"`
	BannerID   string `json:"banner_id"` // the id the banner names, if not the answer's
	// VersionMode: "fork" prints the version and exits, leaving a child
	// that holds stdout open; "hang" prints it and never exits.
	VersionMode string `json:"version_mode"`
}

// forkChild starts this program again as a child in the same process
// group, sharing stdout and stderr, ignoring SIGTERM, and returns its pid.
func forkChild(mode string) int {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	child := exec.Command(self, mode)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		panic(err)
	}
	return child.Process.Pid
}

type record struct {
	Argv     []string `json:"argv"`
	Env      []string `json:"env"`
	PID      int      `json:"pid"`
	Child    int      `json:"child"`
	SID      int      `json:"sid"`
	PGID     int      `json:"pgid"`
	StdinTTY bool     `json:"stdin_tty"`
	StdinEOF bool     `json:"stdin_eof"`
	Raw      bool     `json:"raw"`
}

var nonce = regexp.MustCompile(`([0-9a-f]{32}):BEGIN`)

func main() {
	dir := os.Getenv("TMPDIR")
	if len(os.Args) > 1 && (os.Args[1] == "child" || os.Args[1] == "childflood") {
		signal.Ignore(syscall.SIGTERM)
		if os.Args[1] == "childflood" {
			os.Stdout.WriteString(strings.Repeat("x", 4<<20+1))
		}
		for {
			time.Sleep(time.Hour)
		}
	}
	var c control
	if raw, err := os.ReadFile(filepath.Join(dir, "fakeplugin.json")); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		f, _ := os.OpenFile(filepath.Join(dir, "fakeplugin-version.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		fmt.Fprintln(f, strings.Join(os.Environ(), "\x00"))
		f.Close()
		v := c.Version
		if v == "" {
			v = "1.2.835.0"
		}
		signal.Ignore(syscall.SIGTERM)
		if c.VersionMode == "fork" {
			pid := forkChild("child")
			_ = os.WriteFile(filepath.Join(dir, "fakeplugin-version-child"), []byte(fmt.Sprint(pid)), 0o600)
		}
		fmt.Println(v)
		if c.VersionMode == "hang" {
			_ = os.WriteFile(filepath.Join(dir, "fakeplugin-version-child"), []byte(fmt.Sprint(os.Getpid())), 0o600)
			for {
				time.Sleep(time.Hour)
			}
		}
		return
	}

	rec := record{Argv: os.Args[1:], Env: os.Environ(), PID: os.Getpid(), PGID: unix.Getpgrp()}
	rec.SID, _ = unix.Getsid(0)
	if t, err := unix.IoctlGetTermios(0, ioctlGetTermios); err == nil {
		rec.StdinTTY = true
		rec.Raw = t.Lflag&(unix.ICANON|unix.ECHO|unix.ISIG) == 0 && t.Oflag&unix.OPOST == 0
	}
	// Stdin stays open and silent: a short poll sees no data and no EOF.
	if err := unix.SetNonblock(0, true); err == nil {
		buf := make([]byte, 1)
		n, err := unix.Read(0, buf)
		rec.StdinEOF = n == 0 && err == nil
		_ = unix.SetNonblock(0, false)
	}
	signal.Ignore(syscall.SIGTERM)
	switch c.Mode {
	case "hang", "orphan":
		rec.Child = forkChild("child")
	case "orphanflood":
		rec.Child = forkChild("childflood")
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, "fakeplugin-record.json"), raw, 0o600); err != nil {
		panic(err)
	}

	var resp struct{ SessionId string }
	if len(os.Args) > 1 {
		_ = json.Unmarshal([]byte(os.Getenv(os.Args[1])), &resp)
	}
	var request struct{ Parameters map[string][]string }
	if len(os.Args) > 5 {
		_ = json.Unmarshal([]byte(os.Args[5]), &request)
	}
	n := ""
	if cmd := request.Parameters["command"]; len(cmd) == 1 {
		if m := nonce.FindStringSubmatch(cmd[0]); m != nil {
			n = m[1]
		}
	}
	id := resp.SessionId
	if c.BannerID != "" {
		id = c.BannerID
	}
	banner := "\nStarting session with SessionId: " + id + "\n"
	if c.Mode == "latebanner" {
		banner = ""
	}
	code := c.Code
	if code == "" {
		code = "0"
	}
	frame := "\n" + n + ":BEGIN\n" + c.Body + "\n" + n + ":END:" + code + "\n"
	switch c.Mode {
	case "hang":
		os.Stdout.WriteString(banner)
		for {
			time.Sleep(time.Hour)
		}
	case "orphan", "orphanflood":
		// The leader exits at once; its child keeps the terminal open.
		os.Stdout.WriteString(banner)
		os.Exit(0)
	case "flood":
		pad := c.FloodTotal - len(banner) - len(frame)
		os.Stdout.WriteString(banner + strings.Repeat("x", pad) + frame)
	case "latebanner":
		// The banner last, with no line end: only the whole-text scan sees it.
		os.Stdout.WriteString(frame + "Starting session with SessionId: " + id)
	case "exit":
		os.Stdout.WriteString(banner + frame)
		os.Exit(c.Exit)
	default:
		os.Stdout.WriteString(banner + frame + "\n\nExiting session with sessionId: " + resp.SessionId + ".\n\n")
	}
}
