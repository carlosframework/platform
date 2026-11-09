package main

// carlos devbox: publish a dev server or a folder as a link on a shared
// workstation (devbox mode design §5.6, #474). share, unshare and list talk
// to the devbox service's registrar over its Unix socket; serve is what the
// unit runs. The registrar answers with machine codes only, and every word
// a person reads here comes from the copy deck
// (docs/superpowers/plans/2026-10-30-devbox-mode-copy.md), one constant per
// row.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/devbox"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/launchd"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tsidentity"
)

// Copy deck rows (DBX-Cn). Each is the row's text, byte for byte.
const (
	devboxUsageShare    = "usage: carlos devbox share [--port <port>, --socket <path> or --dir <path>] [--allow <logins>] [<name>]"                               // DBX-C94
	devboxUsageUnshare  = "usage: carlos devbox unshare [<name>]"                                                                                                 // DBX-C3
	devboxUsageList     = "usage: carlos devbox list [--allowed]"                                                                                                 // DBX-C113
	devboxHelpShare     = "share publishes https://<name>.<devbox domain> to people on the tailnet. without a name it uses your git branch"                       // DBX-C6
	devboxHelpPort      = "the port your dev server listens on, on 127.0.0.1. the link follows it live"                                                           // DBX-C7
	devboxHelpDir       = "a folder of static files to publish. the link serves a copy, and sharing again replaces it"                                            // DBX-C8
	devboxHelpUnshare   = "unshare removes a link you published. without a name it uses your git branch"                                                          // DBX-C9
	devboxHelpList      = "list shows every link on this devbox, who owns it and whether it is answering"                                                         // DBX-C10
	devboxListHeader    = "name owner kind target access age state"                                                                                               // DBX-C109
	devboxListEmpty     = "no links yet. publish one with: carlos devbox share --port <port> <name>"                                                              // DBX-C14
	devboxKindLive      = "live"                                                                                                                                  // DBX-C15
	devboxKindFolder    = "folder"                                                                                                                                // DBX-C16
	devboxAnswering     = "answering"                                                                                                                             // DBX-C17
	devboxNotAnswering  = "not answering"                                                                                                                         // DBX-C18
	devboxServing       = "serving"                                                                                                                               // DBX-C19
	devboxOwnerGone     = "account removed"                                                                                                                       // DBX-C20
	devboxEitherFlag    = "give one of --port for a dev server, --socket for a socket or --dir for a folder"                                                      // DBX-C97
	devboxSpoolFull     = "the devbox has no room for another folder. remove one you no longer need with carlos devbox unshare, or tell whoever runs this devbox" // DBX-C30
	devboxSandboxHint   = "if you are inside an agent sandbox, that is the likely cause: the sandbox blocks the socket. run this command outside the sandbox"     // DBX-C34
	devboxNotUnderstood = "the devbox service answered with something this carlos does not understand. update carlos and try again"                               // DBX-C35
	devboxInternal      = "the devbox service could not finish that. try again, or tell whoever runs this devbox"                                                 // DBX-C54
)

// Identity and private targets (#486 A).
const (
	devboxHelpAllow         = "tailnet logins that may open the link, separated by commas, such as alice@github. anyone else sees a page saying the link is private. without --allow, everyone on the tailnet can open it. sharing again replaces the list" // DBX-C96
	devboxSocketUnsupported = "--socket works on Linux devboxes only for now. on this devbox, use --port"                                                                                                                                                   // DBX-C104
	devboxAllowUnsupported  = "--allow works on Linux devboxes only for now. on this devbox, every link is open to the tailnet"                                                                                                                             // DBX-C105
	devboxKindSocket        = "socket"                                                                                                                                                                                                                      // DBX-C110
	devboxPrivateAccess     = "private"                                                                                                                                                                                                                     // DBX-C111
	devboxTailnetAccess     = "tailnet"                                                                                                                                                                                                                     // DBX-C112
	devboxHelpAllowed       = "also show who can open your private links"                                                                                                                                                                                   // DBX-C114
)

func devboxHelpSocket(dir string) string {
	return fmt.Sprintf("a Unix socket your tool listens on, inside %s. share makes it private to you and the devbox service. if your tool restarts and makes a new socket, share again", dir) // DBX-C95
}
func devboxSocketPathRefusal(path, dir string) string {
	return fmt.Sprintf("%s is not directly inside %s. have your tool create its socket there, then share it", path, dir) // DBX-C98
}
func devboxNotASocket(path string) string {
	return fmt.Sprintf("%s is not a socket. give the path of the Unix socket your tool listens on", path) // DBX-C99
}
func devboxSocketNotYours(path string) string {
	return fmt.Sprintf("%s belongs to another account. you can only share a socket you created", path) // DBX-C100
}
func devboxSocketUnreachable(path string) string {
	return fmt.Sprintf("nothing is answering on %s. start your tool, then share again", path) // DBX-C101
}
func devboxSocketACLFailed(path string) string {
	return fmt.Sprintf("could not let the devbox service open %s. check that the socket is yours, or tell whoever runs this devbox", path) // DBX-C102
}
func devboxMissingServiceUser(user string) string {
	return fmt.Sprintf("this machine has no devbox service user called %s. tell whoever runs this devbox", user) // DBX-C103
}
func devboxBadAllow(login string) string {
	return fmt.Sprintf("%s is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces", login) // DBX-C106
}

// Quote an empty entry so C106 still has a visible subject.
func devboxAllowLogin(login string) string {
	if login == "" {
		return strconv.Quote(login)
	}
	return login
}
func devboxAllowedAccess(logins string) string {
	return fmt.Sprintf("private: %s", logins) // DBX-C115
}

// serve's rows (macOS plan #488).
const (
	devboxUsageServe  = "usage: carlos devbox serve [--env-file <env file>]"                                                                                                                                                                                                                                                     // DBX-C58
	devboxHelpServe   = "serve runs the devbox service. its systemd unit or launchd daemon starts it, and nobody else needs to"                                                                                                                                                                                                  // DBX-C59
	devboxHelpEnvFile = "a file of KEY=VALUE lines to read before serving. blank lines and lines starting with # are skipped, and values are taken as written, with no quotes. a setting in the file replaces one already in the environment. the file must belong to this account, and only this account may read or change it" // DBX-C60
)

func devboxEnvUnreadable(file string) string {
	return fmt.Sprintf("could not read the environment file %s. check that it exists and that this account can read it", file) // DBX-C61
}
func devboxEnvOpen(file string) string {
	return fmt.Sprintf("other accounts can read or change the environment file %s. make it private with: chmod 600 %s", file, file) // DBX-C62
}
func devboxEnvOwner(file string) string {
	return fmt.Sprintf("the environment file %s belongs to another account. it must belong to the account the service runs as", file) // DBX-C63
}
func devboxEnvACL(file string) string {
	return fmt.Sprintf("the environment file %s has an access control list, which can let other accounts read or change it. remove it with: chmod -N %s", file, file) // DBX-C93
}
func devboxEnvBadLine(line int, file string) string {
	return fmt.Sprintf("line %d of %s is not KEY=VALUE, where KEY is letters, digits and underscores and does not start with a digit. each line must be a setting, a comment starting with #, or blank", line, file) // DBX-C64
}
func devboxEnvDuplicate(key, file string, first, second int) string {
	return fmt.Sprintf("%s is set twice in %s, on lines %d and %d. keep one", key, file, first, second) // DBX-C65
}

// The launchd socket's rows.
const (
	devboxLaunchdNotManaged  = "CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but launchd did not start this process, so there is no socket to take. start the service with launchctl, or unset CARLOS_DEVBOX_LAUNCHD_SOCKET to run it by hand" // DBX-C66
	devboxLaunchdUnsupported = "CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but only macOS hands over sockets this way. unset it, and the service binds CARLOS_DEVBOX_LISTEN itself"                                                          // DBX-C69
)

func devboxLaunchdNoSocket(name string) string {
	return fmt.Sprintf("launchd has no socket called %s for this service. the Sockets entry in the plist and CARLOS_DEVBOX_LAUNCHD_SOCKET must use the same name", name) // DBX-C67
}
func devboxLaunchdTooMany(count int, name string) string {
	return fmt.Sprintf("launchd handed over %d sockets called %s, and the service serves on exactly one. set SockFamily to IPv4 in the plist", count, name) // DBX-C68
}
func devboxLaunchdEveryInterface(addr string) string {
	return fmt.Sprintf("launchd's socket listens on every interface, %s. set SockNodeName in the plist to the tailnet address in CARLOS_DEVBOX_LISTEN", addr) // DBX-C70
}
func devboxLaunchdWrongAddr(addr, want string) string {
	return fmt.Sprintf("launchd's socket listens on %s, but CARLOS_DEVBOX_LISTEN is %s. make SockNodeName and SockServiceName in the plist match it", addr, want) // DBX-C71
}

// The rows with placeholders, one format each.
func devboxPrinted(url string) string { return url }                            // DBX-C11
func devboxRemoved(url string) string { return fmt.Sprintf("removed %s", url) } // DBX-C12
func devboxUnknownCommand(c string) string {
	return fmt.Sprintf("unknown devbox command %s. use share, unshare or list", c) // DBX-C5
}
func devboxTaken(name, owner string) string {
	return fmt.Sprintf("%s is taken by %s. pick another name", name, owner) // DBX-C21
}
func devboxInvalidName(name string) string {
	return fmt.Sprintf("%s is not a name a link can have. use 1 to 63 lower case letters, digits or hyphens, with no hyphen at the start or end", name) // DBX-C22
}
func devboxBranchHasNoName(branch string) string {
	return fmt.Sprintf("the branch %s has no letters or digits to make a name from. give a name: carlos devbox share <name>", branch) // DBX-C23
}

const devboxNoBranch = "no name given, and there is no git branch to take one from. give a name: carlos devbox share <name>" // DBX-C24

func devboxBadPort(port string) string {
	return fmt.Sprintf("%s is not a port. use a number from 1 to 65535. the link points at 127.0.0.1 on this machine", port) // DBX-C25
}
func devboxNotAFolder(path string) string { return fmt.Sprintf("%s is not a folder", path) } // DBX-C27
func devboxFolderTooBig(path string) string {
	return fmt.Sprintf("%s is over 200 MiB once packed. share a smaller folder", path) // DBX-C28
}
func devboxNotPlain(file string) string {
	return fmt.Sprintf("%s is a symbolic link or a special file. only plain files and folders can be shared. remove it and try again", file) // DBX-C29
}
func devboxNotYours(owner string) string {
	return fmt.Sprintf("not your link. ask its owner, %s, to remove it", owner) // DBX-C31
}
func devboxUnknownLink(name string) string {
	return fmt.Sprintf("no link called %s. see what exists with: carlos devbox list", name) // DBX-C32
}
func devboxUnreachable(socket string) string {
	return fmt.Sprintf("could not reach the devbox service at %s. check that it is running, or tell whoever runs this devbox", socket) // DBX-C33
}
func devboxInUse(name string) string {
	return fmt.Sprintf("%s is already in use on this devbox. pick another name", name) // DBX-C53
}

// devboxDefaultSocket is where the service puts the registrar socket: the
// systemd unit's RuntimeDirectory on Linux, and on macOS the folder the
// runbook creates, since /var/run there is root's alone.
func devboxDefaultSocket(goos string) string {
	if goos == "darwin" {
		return "/usr/local/var/run/carlos-devbox/devbox.sock"
	}
	return "/run/carlos-devbox/devbox.sock"
}

// devboxSocketPath is the registrar socket: CARLOS_DEVBOX_SOCKET, or this
// OS's default.
func devboxSocketPath() string {
	if sock := strings.TrimSpace(os.Getenv("CARLOS_DEVBOX_SOCKET")); sock != "" {
		return sock
	}
	return devboxDefaultSocket(runtime.GOOS)
}

// devboxSpoolCap is the total the folder spool may hold.
const devboxSpoolCap = 5 << 30

// errNoGitBranch: the working directory is not on a git branch (not a
// repository, or a detached HEAD).
var errNoGitBranch = errors.New("devbox: no git branch")

// devboxCLI is one run of carlos devbox: where it prints, the socket it
// talks to, and the seams a test replaces.
type devboxCLI struct {
	stdout, stderr io.Writer
	socket         string
	branch         func() (string, error)
	now            func() time.Time
	goos           string
	uid            int
	serviceUID     func() (uint32, error)
	grantACL       func(*os.File, uint32) error
}

func newDevboxCLI(stdout, stderr io.Writer) *devboxCLI {
	return &devboxCLI{stdout: stdout, stderr: stderr, socket: devboxSocketPath(), branch: gitCurrentBranch, now: time.Now, goos: runtime.GOOS, uid: os.Geteuid(), serviceUID: devboxServiceUID, grantACL: grantDevboxSocketACL}
}

// devboxCommand is `carlos devbox`. runDevbox and its devboxCLI.run keep
// their word switches and exit-code table until devbox's args step, so
// each leaf re-prepends its word and calls runDevbox whole (spec A5's
// whole-function dispatchers), and so does the fallback: bare (usage on
// stderr, 2), help words (usage on stdout, 0) and an unknown word (2) are
// run's own answers.
func devboxCommand() *clireg.Node {
	const cust = clireg.Customer
	verb := func(name string, aud clireg.Audience) *clireg.Node {
		return raw(name, aud, func(args []string) { runDevbox(append([]string{name}, args...)) })
	}
	return &clireg.Node{
		Name:     "devbox",
		Audience: cust,
		Children: []*clireg.Node{
			verb("serve", clireg.BoxLocal),
			verb("share", cust),
			verb("unshare", cust),
			verb("list", cust),
		},
		Fallback: func(args, consumed []string) { runDevbox(args) },
	}
}

func runDevbox(args []string) {
	if len(args) > 0 && args[0] == "serve" {
		if err := runDevboxServe(args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
			log.Fatal(err)
		}
		return
	}
	if code := newDevboxCLI(os.Stdout, os.Stderr).run(args); code != 0 {
		os.Exit(code)
	}
}

// gitCurrentBranch is the branch HEAD names. symbolic-ref works on a branch
// with no commits yet, and fails on a detached HEAD, which has no branch.
func gitCurrentBranch() (string, error) {
	out, err := exec.Command("git", "symbolic-ref", "--short", "-q", "HEAD").Output()
	if err != nil {
		return "", errNoGitBranch
	}
	b := strings.TrimSpace(string(out))
	if b == "" {
		return "", errNoGitBranch
	}
	return b, nil
}

// devboxRefusal is a sentence from the deck that ends the command with exit 1.
// It holds two lines for an unreachable socket: DBX-C33, then DBX-C34.
type devboxRefusal struct{ lines []string }

func (r *devboxRefusal) Error() string { return strings.Join(r.lines, "\n") }

func refuseWith(lines ...string) error { return &devboxRefusal{lines: lines} }

func (c *devboxCLI) usage(w io.Writer) {
	fmt.Fprintln(w, devboxUsageShare)
	fmt.Fprintln(w, devboxUsageUnshare)
	fmt.Fprintln(w, devboxUsageList)
	fmt.Fprintln(w)
	fmt.Fprintln(w, devboxHelpShare)
	fmt.Fprintln(w, devboxHelpUnshare)
	fmt.Fprintln(w, devboxHelpList)
}

// run is carlos devbox args, except serve. It returns the exit code: 0, 1
// for a refusal, 2 for a command line that does not parse.
func (c *devboxCLI) run(args []string) int {
	if len(args) == 0 {
		c.usage(c.stderr)
		return 2
	}
	var err error
	switch args[0] {
	case "help", "-h", "--help":
		c.usage(c.stdout)
		return 0
	case "share":
		err = c.share(args[1:])
	case "unshare":
		err = c.unshare(args[1:])
	case "list":
		err = c.list(args[1:])
	default:
		fmt.Fprintln(c.stderr, devboxUnknownCommand(args[0]))
		return 2
	}
	var ref *devboxRefusal
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errDevboxUsage), errors.As(err, new(flagParseError)):
		return 2
	case errors.As(err, &ref):
		for _, l := range ref.lines {
			fmt.Fprintln(c.stderr, l)
		}
		return 1
	default:
		// Not a registrar answer and not a deck refusal: an error from this
		// machine (reading the folder), shown as the system words it.
		fmt.Fprintln(c.stderr, err.Error())
		return 1
	}
}

// errDevboxUsage: a command line with too many words; the usage has been
// printed. (A flag the flag package refused is a flagParseError, from
// parseInterspersed in config_cli.go, and it has printed its own.)
var errDevboxUsage = errors.New("devbox: usage")

func (c *devboxCLI) flagSet(name, usage, help string) *flag.FlagSet {
	fs := flag.NewFlagSet("devbox "+name, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	fs.Usage = flagUsage(fs, usage+"\n"+help)
	return fs
}

// linkName is the name a command acts on: the one typed, checked as typed,
// or else the current git branch folded into a name.
func (c *devboxCLI) linkName(pos []string) (string, error) {
	if len(pos) > 0 {
		if devbox.ValidName(pos[0]) != nil {
			return "", refuseWith(devboxInvalidName(pos[0]))
		}
		return pos[0], nil
	}
	branch, err := c.branch()
	if err != nil {
		return "", refuseWith(devboxNoBranch)
	}
	name, err := devbox.NameFromBranch(branch)
	if err != nil {
		return "", refuseWith(devboxBranchHasNoName(branch))
	}
	return name, nil
}

func (c *devboxCLI) share(args []string) error {
	fs := c.flagSet("share", devboxUsageShare, devboxHelpShare)
	port := fs.String("port", "", devboxHelpPort)
	dir := fs.String("dir", "", devboxHelpDir)
	socket := fs.String("socket", "", devboxHelpSocket(devboxSocketsDir()))
	allowFlag := fs.String("allow", "", devboxHelpAllow)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	portSet, dirSet, socketSet := flagGiven(fs, "port"), flagGiven(fs, "dir"), flagGiven(fs, "socket")
	allowSet := flagGiven(fs, "allow")
	if c.goos != "linux" {
		if socketSet {
			return refuseWith(devboxSocketUnsupported)
		}
		if allowSet {
			return refuseWith(devboxAllowUnsupported)
		}
	}
	if len(pos) > 1 {
		fs.Usage()
		return errDevboxUsage
	}
	targets := 0
	for _, set := range []bool{portSet, dirSet, socketSet} {
		if set {
			targets++
		}
	}
	if targets != 1 {
		return refuseWith(devboxEitherFlag)
	}
	var allow []string
	if allowSet {
		var invalid *devbox.AllowError
		allow, err = devbox.ValidateAllow(strings.Split(*allowFlag, ","))
		if err != nil {
			if errors.As(err, &invalid) {
				return refuseWith(devboxBadAllow(devboxAllowLogin(invalid.Login)))
			}
			return err
		}
	}
	var portN int
	if portSet {
		portN, err = strconv.Atoi(*port)
		if err != nil || portN < 1 || portN > 65535 {
			return refuseWith(devboxBadPort(*port))
		}
	}
	name, err := c.linkName(pos)
	if err != nil {
		return err
	}
	rc := refusalContext{name: name, port: *port, path: *dir, allow: *allowFlag}
	var entry devbox.ListEntry
	if portSet {
		body, _ := json.Marshal(struct {
			Name  string   `json:"name"`
			Port  int      `json:"port"`
			Allow []string `json:"allow"`
		}{name, portN, allow})
		err = c.call(http.MethodPost, "/share/live", "application/json", body, rc, &entry)
	} else if socketSet {
		rc.path = *socket
		var path string
		path, err = c.prepareSocket(*socket)
		if err != nil {
			return err
		}
		body, _ := json.Marshal(struct {
			Name  string   `json:"name"`
			Path  string   `json:"path"`
			Allow []string `json:"allow"`
		}{name, path, allow})
		err = c.call(http.MethodPost, "/share/socket", "application/json", body, rc, &entry)
	} else {
		var site []byte
		site, err = packDevboxFolder(*dir)
		if err != nil {
			return err
		}
		query := url.Values{"name": {name}, "allow": allow}
		err = c.call(http.MethodPost, "/share/folder?"+query.Encode(), "application/gzip", site, rc, &entry)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, devboxPrinted("https://"+entry.Host))
	return nil
}

func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			given = true
		}
	})
	return given
}

// packDevboxFolder packs a folder as the registrar takes it, refusing in the
// deck's words what it cannot send. A folder given as a symlink is followed
// once, at the top; below it nothing is.
func packDevboxFolder(dir string) ([]byte, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, refuseWith(devboxNotAFolder(dir))
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return nil, refuseWith(devboxNotAFolder(dir))
	}
	// PackDir refuses the same entries, but names them by full path inside
	// an error; walking first finds the file to name, relative to the folder.
	var bad string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Type().IsRegular() {
			return nil
		}
		bad, _ = filepath.Rel(root, p)
		return filepath.SkipAll
	})
	if err != nil {
		return nil, err
	}
	if bad != "" {
		return nil, refuseWith(devboxNotPlain(filepath.ToSlash(bad)))
	}
	site, err := edge.PackDir(root)
	if err != nil {
		return nil, err
	}
	if len(site) > devbox.MaxFolderBytes {
		return nil, refuseWith(devboxFolderTooBig(dir))
	}
	return site, nil
}

func (c *devboxCLI) unshare(args []string) error {
	fs := c.flagSet("unshare", devboxUsageUnshare, devboxHelpUnshare)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		fs.Usage()
		return errDevboxUsage
	}
	name, err := c.linkName(pos)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(struct {
		Name string `json:"name"`
	}{name})
	var entry devbox.ListEntry
	if err := c.call(http.MethodPost, "/unshare", "application/json", body, refusalContext{name: name}, &entry); err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, devboxRemoved("https://"+entry.Host))
	return nil
}

func (c *devboxCLI) list(args []string) error {
	fs := c.flagSet("list", devboxUsageList, devboxHelpList)
	allowed := fs.Bool("allowed", false, devboxHelpAllowed)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		fs.Usage()
		return errDevboxUsage
	}
	var entries []devbox.ListEntry
	if err := c.call(http.MethodGet, "/list", "", nil, refusalContext{}, &entries); err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Fprintln(c.stdout, devboxListEmpty)
		return nil
	}
	slices.SortFunc(entries, func(a, b devbox.ListEntry) int { return strings.Compare(a.Name, b.Name) })
	tw := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(strings.Fields(devboxListHeader), "\t"))
	now := c.now()
	for _, e := range entries {
		kind, state := devboxKindLive, devboxNotAnswering
		if e.Kind == devbox.KindFolder {
			kind = devboxKindFolder
		} else if e.Kind == devbox.KindSocket {
			kind = devboxKindSocket
		}
		access := devboxTailnetAccess
		if e.Private {
			access = devboxPrivateAccess
			if *allowed && e.OwnerUID == uint32(c.uid) && len(e.Allow) > 0 {
				access = devboxAllowedAccess(strings.Join(e.Allow, ","))
			}
		}
		if e.Answering {
			state = devboxAnswering
			if e.Kind == devbox.KindFolder {
				state = devboxServing
			}
		}
		fmt.Fprintln(tw, strings.Join([]string{e.Name, devboxOwner(e), kind, e.Target, access, devboxAge(now.Sub(e.Created)), state}, "\t"))
	}
	return tw.Flush()
}

// devboxOwner is the owner column. The registrar sends an empty owner, with
// the uid, for an account it cannot name: that account is gone from this
// machine.
func devboxOwner(e devbox.ListEntry) string {
	if e.Owner == "" {
		return devboxOwnerGone
	}
	return e.Owner
}

// devboxAge is a count and one letter: 40s, 5m, 3h, 2d.
func devboxAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(max(int(d/time.Second), 0)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// refusalContext is what a refusal's sentence fills in: the name, the port
// and the folder as the person typed them.
type refusalContext struct{ name, port, path, allow string }

// render turns a registrar refusal into its deck sentence.
func (rc refusalContext) render(w devbox.WireError) error {
	switch w.Code {
	case devbox.CodeOwned:
		if w.Owner == "" {
			return refuseWith(devboxInUse(rc.name))
		}
		return refuseWith(devboxTaken(rc.name, w.Owner))
	case devbox.CodeInvalidName:
		return refuseWith(devboxInvalidName(rc.name))
	case devbox.CodeBadPort:
		return refuseWith(devboxBadPort(rc.port))
	case devbox.CodeFolderTooBig:
		return refuseWith(devboxFolderTooBig(rc.path))
	case devbox.CodeSpoolFull:
		return refuseWith(devboxSpoolFull)
	case devbox.CodeNotYours:
		return refuseWith(devboxNotYours(w.Owner))
	case devbox.CodeUnknownLink:
		return refuseWith(devboxUnknownLink(rc.name))
	case devbox.CodeSocketPath:
		if w.SocketsDir == "" {
			return refuseWith(devboxNotUnderstood)
		}
		return refuseWith(devboxSocketPathRefusal(rc.path, w.SocketsDir))
	case devbox.CodeNotASocket:
		return refuseWith(devboxNotASocket(rc.path))
	case devbox.CodeSocketNotYours:
		return refuseWith(devboxSocketNotYours(rc.path))
	case devbox.CodeSocketUnreachable:
		return refuseWith(devboxSocketUnreachable(rc.path))
	case devbox.CodeSocketUnsupported:
		return refuseWith(devboxSocketUnsupported)
	case devbox.CodeBadAllow:
		_, err := devbox.ValidateAllow(strings.Split(rc.allow, ","))
		var invalid *devbox.AllowError
		if errors.As(err, &invalid) {
			return refuseWith(devboxBadAllow(devboxAllowLogin(invalid.Login)))
		}
		return refuseWith(devboxNotUnderstood)
	case devbox.CodeInternal:
		return refuseWith(devboxInternal)
	}
	return refuseWith(devboxNotUnderstood)
}

// devboxCallTimeout bounds one call. A folder upload may take the
// registrar's two minutes to arrive, so it gets more.
const (
	devboxCallTimeout   = 30 * time.Second
	devboxUploadTimeout = 3 * time.Minute
)

// call sends one request to the registrar and decodes its answer into out.
// A refusal comes back as its deck sentence; a socket that cannot be
// reached as DBX-C33 and the sandbox hint.
func (c *devboxCLI) call(method, path, contentType string, body []byte, rc refusalContext, out any) error {
	timeout := devboxCallTimeout
	if strings.HasPrefix(path, "/share/folder") {
		timeout = devboxUploadTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", c.socket)
		},
	}
	defer tr.CloseIdleConnections()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://devbox"+path, rd)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return refuseWith(devboxUnreachable(c.socket), devboxSandboxHint)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return refuseWith(devboxUnreachable(c.socket), devboxSandboxHint)
	}
	if resp.StatusCode != http.StatusOK {
		var w devbox.WireError
		if json.Unmarshal(raw, &w) != nil {
			return refuseWith(devboxNotUnderstood)
		}
		return rc.render(w)
	}
	if json.Unmarshal(raw, out) != nil {
		return refuseWith(devboxNotUnderstood)
	}
	return nil
}

// ---- serve: what the unit runs ----------------------------------------------

// runDevboxServe reads the unit's environment, opens the registry and the
// link record under CARLOS_DATA_DIR, and serves the edge and the registrar
// until SIGTERM or SIGINT, or until either fails.
func runDevboxServe(args []string) error {
	fs := flag.NewFlagSet("devbox serve", flag.ContinueOnError)
	fs.Usage = flagUsage(fs, devboxUsageServe+"\n"+devboxHelpServe)
	envFile := fs.String("env-file", "", devboxHelpEnvFile)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("devbox serve: takes no arguments, got %q", fs.Args())
	}
	// The file first, so that everything below reads the environment the
	// service is meant to have.
	if *envFile != "" {
		if err := loadDevboxEnvFile(*envFile, os.Geteuid()); err != nil {
			return err
		}
	}
	listen := strings.TrimSpace(os.Getenv("CARLOS_DEVBOX_LISTEN"))
	domain := strings.ToLower(strings.TrimSpace(os.Getenv("CARLOS_DEVBOX_DOMAIN")))
	dataDir := strings.TrimSpace(os.Getenv("CARLOS_DATA_DIR"))
	switch {
	case listen == "":
		return errors.New("devbox serve: CARLOS_DEVBOX_LISTEN is unset; set it to the tailnet address and port, such as 100.64.0.10:443")
	case domain == "":
		return errors.New("devbox serve: CARLOS_DEVBOX_DOMAIN is unset")
	case dataDir == "":
		return errors.New("devbox serve: CARLOS_DATA_DIR is unset")
	}
	// The domain links live under must be the wildcard the edge obtains, or
	// every link would fail its handshake.
	if !slices.ContainsFunc(strings.Split(os.Getenv("CARLOS_WILDCARD_DOMAINS"), ","), func(d string) bool {
		return strings.ToLower(strings.TrimSpace(d)) == domain
	}) {
		return fmt.Errorf("devbox serve: CARLOS_DEVBOX_DOMAIN %s is not in CARLOS_WILDCARD_DOMAINS", domain)
	}
	// On macOS launchd binds port 443 and hands the socket over; the plist
	// names its Sockets entry here. It is held to CARLOS_DEVBOX_LISTEN
	// before anything else starts.
	var given net.Listener
	if name := strings.TrimSpace(os.Getenv("CARLOS_DEVBOX_LAUNCHD_SOCKET")); name != "" {
		ln, err := devboxLaunchdListener(name, launchd.Listeners)
		if err != nil {
			return err
		}
		if err := edge.CheckDevboxListener(ln, listen); err != nil {
			ln.Close()
			return devboxListenerRefusal(err)
		}
		// ServeDevbox closes it once it has it; this is for a failure on
		// the way there.
		defer ln.Close()
		given = ln
	}
	// The unit's StateDirectory makes it; this is for a run outside one.
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("devbox serve: %w", err)
	}
	reg, err := registry.Open(filepath.Join(dataDir, "registry.db"))
	if err != nil {
		return fmt.Errorf("devbox serve: %w", err)
	}
	defer reg.Close()
	links, err := devbox.OpenLinks(filepath.Join(dataDir, "links.json"))
	if err != nil {
		return fmt.Errorf("devbox serve: %w", err)
	}
	spool := filepath.Join(dataDir, "spool")
	r := &devbox.Registrar{
		Reg:        reg,
		Links:      links,
		Domain:     domain,
		SpoolRoot:  spool,
		SpoolCap:   devboxSpoolCap,
		LookupUser: lookupUsername,
	}
	cfg := edge.DevboxConfig{Registry: reg, ListenAddr: listen, Listener: given, CertDir: filepath.Join(dataDir, "certs"), SpoolRoot: spool}
	if err := configureDevboxIdentity(runtime.GOOS, r, &cfg); err != nil {
		return fmt.Errorf("devbox serve: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return serveDevboxParts(ctx, devboxSocketPath(), r, func(ctx context.Context) error {
		return devboxListenerRefusal(edge.ServeDevbox(ctx, cfg))
	})
}

func configureDevboxIdentity(goos string, r *devbox.Registrar, cfg *edge.DevboxConfig) error {
	cfg.AllowFor = r.AllowFor
	if goos != "linux" {
		return nil
	}
	dir := devboxSocketsDir()
	if err := prepareDevboxSocketsDir(dir, os.Geteuid()); err != nil {
		return err
	}
	r.SocketsDir = dir
	socket := os.Getenv("CARLOS_DEVBOX_TAILSCALED_SOCKET")
	if socket == "" {
		socket = "/var/run/tailscale/tailscaled.sock"
	}
	cfg.Identity = edge.NewCachedIdentity(tsidentity.New(socket, 2*time.Second), time.Now)
	for _, node := range strings.Split(os.Getenv("CARLOS_DEVBOX_SHARED_NODES"), ",") {
		if node = strings.TrimSpace(node); node != "" {
			cfg.SharedNodes = append(cfg.SharedNodes, node)
		}
	}
	cfg.SocketOwnerFor = r.SocketOwnerFor
	return nil
}

func prepareDevboxSocketsDir(path string, uid int) error {
	const mode = os.ModeSticky | 0o733
	mkdirErr := os.Mkdir(path, mode)
	if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
		return mkdirErr
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return &os.PathError{Op: "lstat", Path: path, Err: syscall.ELOOP}
	}
	if !fi.IsDir() {
		return &os.PathError{Op: "lstat", Path: path, Err: syscall.ENOTDIR}
	}
	if owner, ok := fileOwner(fi); !ok || owner != uid {
		return &os.PathError{Op: "lstat", Path: path, Err: os.ErrPermission}
	}
	if mkdirErr == nil || fi.Mode() != os.ModeDir|mode {
		return os.Chmod(path, mode)
	}
	return nil
}

func devboxSocketsDir() string {
	if dir := os.Getenv("CARLOS_DEVBOX_SOCKETS_DIR"); dir != "" {
		return dir
	}
	return devbox.DefaultSocketsDir
}

func devboxServiceUser() string {
	if name := os.Getenv("CARLOS_DEVBOX_SERVICE_USER"); name != "" {
		return name
	}
	return "carlos-devbox"
}

// Local checks precede the ACL write. The registrar checks the socket and
// connected peer again before it registers the link.
func (c *devboxCLI) prepareSocket(path string) (string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || filepath.Dir(clean) != filepath.Clean(devboxSocketsDir()) {
		return "", refuseWith(devboxSocketPathRefusal(path, devboxSocketsDir()))
	}
	socket, err := openDevboxSocket(clean, c.uid)
	if err != nil {
		return "", err
	}
	defer socket.Close()
	uid, err := c.serviceUID()
	if err != nil {
		return "", refuseWith(devboxMissingServiceUser(devboxServiceUser()))
	}
	if err := c.grantACL(socket, uid); err != nil {
		return "", refuseWith(devboxSocketACLFailed(path))
	}
	return clean, nil
}

func devboxServiceUID() (uint32, error) {
	u, err := user.Lookup(devboxServiceUser())
	if err != nil {
		return 0, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	return uint32(uid), err
}

// devboxLaunchdListener takes the one listening socket launchd opened for
// the plist's Sockets entry called name, refusing in the deck's words what
// it cannot serve on. take is launchd.Listeners (a test replaces it).
func devboxLaunchdListener(name string, take func(string) ([]net.Listener, error)) (net.Listener, error) {
	lns, err := take(name)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return nil, errors.New(devboxLaunchdUnsupported)
	case errors.Is(err, launchd.ErrNotManaged):
		return nil, errors.New(devboxLaunchdNotManaged)
	case errors.Is(err, launchd.ErrNoSocket):
		return nil, errors.New(devboxLaunchdNoSocket(name))
	case err != nil:
		return nil, fmt.Errorf("devbox serve: %w", err)
	}
	switch len(lns) {
	case 0:
		return nil, errors.New(devboxLaunchdNoSocket(name))
	case 1:
		return lns[0], nil
	}
	for _, ln := range lns {
		ln.Close()
	}
	return nil, errors.New(devboxLaunchdTooMany(len(lns), name))
}

// devboxListenerRefusal words the edge's refusal of launchd's socket for a
// person; any other error is returned as it is.
func devboxListenerRefusal(err error) error {
	var le *edge.DevboxListenerError
	if !errors.As(err, &le) {
		return err
	}
	if le.Unspecified {
		return errors.New(devboxLaunchdEveryInterface(le.Addr))
	}
	return errors.New(devboxLaunchdWrongAddr(le.Addr, le.Want))
}

// lookupUsername is the account name for uid, or "" when this machine has
// none.
func lookupUsername(uid uint32) string {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return ""
	}
	return u.Username
}

// devboxDrain bounds the registrar's shutdown, as the edge's own drain is.
const devboxDrain = 10 * time.Second

// serveDevboxParts runs the registrar on sock and serveEdge under one
// context. Cancelling ctx stops both. If either returns first, the other is
// stopped and that error is returned: a devbox with only half of itself
// running is a failed unit, which systemd restarts.
func serveDevboxParts(ctx context.Context, sock string, r *devbox.Registrar, serveEdge func(context.Context) error) error {
	// A socket left by a process that did not get to clean up would make
	// the listen fail. Only a socket is removed, never anything else.
	if fi, err := os.Lstat(sock); err == nil && fi.Mode()&fs.ModeSocket != 0 {
		_ = os.Remove(sock)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("devbox serve: %w", err)
	}
	// Every account on the machine may reach the registrar; it knows each
	// caller by the uid the kernel reports, not by who could open the file.
	if err := os.Chmod(sock, 0o666); err != nil {
		ln.Close()
		return fmt.Errorf("devbox serve: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	srv := &http.Server{
		Handler:           r.Handler(),
		ConnContext:       devbox.ConnContext,
		ReadHeaderTimeout: 10 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	edged := make(chan error, 1)
	go func() { edged <- serveEdge(ctx) }()

	var edgeErr, srvErr error
	edgeDone, srvDone := false, false
	select {
	case <-ctx.Done():
	case edgeErr = <-edged:
		edgeDone = true
		if edgeErr == nil {
			edgeErr = errors.New("devbox serve: the edge stopped")
		}
	case srvErr = <-served:
		srvDone = true
		srvErr = fmt.Errorf("devbox serve: registrar: %w", srvErr)
	}
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), devboxDrain)
	defer scancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
		if srvErr == nil {
			srvErr = fmt.Errorf("devbox serve: registrar drain: %w", err)
		}
	}
	// Serve closes the listener, which removes the socket file, before it
	// returns; wait for that, so no socket outlives this call.
	if !srvDone {
		<-served
	}
	if !edgeDone {
		edgeErr = <-edged
	}
	return errors.Join(edgeErr, srvErr)
}
