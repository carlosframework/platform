package grouprollaws

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/carlosframework/platform/internal/grouproll"
)

var _ grouproll.Box = (*Adapter)(nil)

// pluginName is the Session Manager plugin the AWS CLI runs.
const pluginName = "session-manager-plugin"

// pluginFloor is StartSessionCaller.LAST_PLUGIN_VERSION_WITHOUT_ENV_VAR in
// awscli/customizations/sessionmanager.py at aws-cli commit
// 37b21e674b4e262f2789d58b82ac72dfc63e6bdd (develop, 2026-11-10). The CLI
// hands the StartSession answer over in the environment only when
// VersionRequirement.meets_requirement(plugin_version) holds with its
// default inclusive=False, i.e. for a plugin strictly newer than this;
// older plugins get it in argv, token and all, so they are refused (spec
// §5.3, §7 V8).
const pluginFloor = "1.2.497.0"

// pluginFloorShown is the version the plugin_old text names as the oldest
// accepted ("Version {floor} or later"): the first four-part version above
// pluginFloor, since pluginFloor itself is refused.
const pluginFloorShown = "1.2.497.1"

// responseVariable is the CLI's DEFAULT_SSM_ENV_NAME: the plugin reads the
// StartSession answer from the variable argv names.
const responseVariable = "AWS_SSM_START_SESSION_RESPONSE"

// sessionTimeouts are the script's SESSION_TIMEOUTS (:228-230): each verb's
// local bound, the box-side bound plus a margin. Other verbs get
// defaultSessionTimeout, the script's invoke(timeout=15).
var sessionTimeouts = map[string]time.Duration{
	"prepare":      360 * time.Second,
	"apply":        990 * time.Second,
	"rollback":     990 * time.Second,
	"drain":        (grouproll.DrainBound + 90) * time.Second,
	"edge-stop":    (grouproll.EdgeStopBound + 90) * time.Second,
	"fence-clear":  60 * time.Second,
	"drain-cancel": (grouproll.CancelBound + 90) * time.Second,
}

const defaultSessionTimeout = 15 * time.Second

// versionBound bounds the whole --version run, descendants included.
var versionBound = 15 * time.Second

func sessionBound(verb string) time.Duration {
	if d, ok := sessionTimeouts[verb]; ok {
		return d
	}
	return defaultSessionTimeout
}

var (
	// sessionBanner is the plugin's banner as session_output scraped it
	// while reading; sessionBannerAny is the request branch's scan of the
	// whole text afterwards.
	sessionBanner    = regexp.MustCompile(`Starting session with SessionId: ([A-Za-z0-9_-]+)\r?\n`)
	sessionBannerAny = regexp.MustCompile(`Starting session with SessionId: ([A-Za-z0-9_-]+)`)
	bannerPrefix     = []byte("Starting session with SessionId: ")
	sessionID        = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// The CLI's SSM_SESSION_PLUGIN_VERSION_REGEX, after it removes all
	// whitespace: one to four numeric components.
	pluginVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}$`)
	whitespace    = regexp.MustCompile(`\s+`)
	plainVersion  = regexp.MustCompile(`^[0-9A-Za-z.+_-]{1,64}$`)
)

// pluginCheck caches the plugin's path and version check for one Adapter.
type pluginCheck struct {
	mu   sync.Mutex
	done bool
	path string
	err  error
}

// pluginEnvironment is the plugin's environment: the spec §4 allow-list and
// the three fixed values, whatever the process environment holds now.
func (a *Adapter) pluginEnvironment() []string {
	return append(allowedEnvironment(os.Environ()),
		"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true",
		"AWS_EC2_METADATA_DISABLED=true",
		"AWS_PROFILE="+a.c.Profile)
}

// CheckPlugin finds session-manager-plugin on PATH and refuses one whose
// --version is not strictly above pluginFloor. It runs the plugin once per
// Adapter; the engine calls it at plan, and Run calls it before any
// session.
func (a *Adapter) CheckPlugin(ctx context.Context) error {
	_, err := a.checkedPlugin(ctx)
	return err
}

func (a *Adapter) checkedPlugin(ctx context.Context) (string, error) {
	a.plugin.mu.Lock()
	defer a.plugin.mu.Unlock()
	if a.plugin.done {
		return a.plugin.path, a.plugin.err
	}
	path, err := checkPlugin(ctx, a.pluginEnvironment())
	if ctx.Err() != nil {
		// An interrupted check is not an answer; the next call asks again.
		return "", ctx.Err()
	}
	a.plugin.done, a.plugin.path, a.plugin.err = true, path, err
	return path, err
}

func checkPlugin(ctx context.Context, env []string) (string, error) {
	path, err := exec.LookPath(pluginName)
	if err != nil {
		return "", grouproll.Refusal{Key: "plugin_missing"}
	}
	out, runErr := runVersion(ctx, path, env, versionBound)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var unsupported grouproll.Refusal
	if errors.As(runErr, &unsupported) {
		return "", unsupported
	}
	version := strings.TrimSpace(out)
	if runErr != nil || !versionAbove(whitespace.ReplaceAllString(out, ""), pluginFloor) {
		shown := version
		if !plainVersion.MatchString(shown) {
			if len(shown) > 64 {
				shown = shown[:64]
			}
			shown = strconv.QuoteToASCII(shown)
		}
		return "", grouproll.Refusal{Key: "plugin_old", Args: map[string]string{
			"version": shown, "floor": pluginFloorShown}}
	}
	return path, nil
}

// versionAbove reports whether dotted numeric version v is strictly greater
// than floor; missing components count as zero. Anything else is not.
func versionAbove(v, floor string) bool {
	parse := func(s string) ([]uint64, bool) {
		if !pluginVersion.MatchString(s) {
			return nil, false
		}
		var parts []uint64
		for _, p := range strings.Split(s, ".") {
			n, err := strconv.ParseUint(p, 10, 64)
			if err != nil {
				return nil, false
			}
			parts = append(parts, n)
		}
		return parts, true
	}
	have, ok := parse(v)
	want, _ := parse(floor)
	if !ok {
		return false
	}
	for i := 0; i < len(have) || i < len(want); i++ {
		var h, w uint64
		if i < len(have) {
			h = have[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if h != w {
			return h > w
		}
	}
	return false
}

// pluginEndpoint is the SSM endpoint the SDK resolves for the client's
// region and partition, as the CLI passes client.meta.endpoint_url. The
// client has no configured endpoint (newAdapter clears it), so these are
// the parameters its own requests resolve with.
func (a *Adapter) pluginEndpoint(ctx context.Context) (string, error) {
	o := a.ssm.Options()
	ep, err := o.EndpointResolverV2.ResolveEndpoint(ctx, ssm.EndpointParameters{
		Region:       aws.String(o.Region),
		UseFIPS:      aws.Bool(o.EndpointOptions.UseFIPSEndpoint == aws.FIPSEndpointStateEnabled),
		UseDualStack: aws.Bool(o.EndpointOptions.UseDualStackEndpoint == aws.DualStackEndpointStateEnabled),
	})
	if err != nil {
		return "", grouproll.Refusal{Key: "config_invalid"}
	}
	return ep.URI.String(), nil
}

// startRequest is the StartSession request as the plugin gets it in argv
// (the CLI's json.dumps(parameters)). It holds no secret.
type startRequest struct {
	Target       string              `json:"Target"`
	DocumentName string              `json:"DocumentName"`
	Parameters   map[string][]string `json:"Parameters"`
}

// startResponse is the StartSession answer the plugin reads from
// responseVariable. TokenValue is a session credential: it goes only into
// the child's environment, never into argv, an error or a log.
type startResponse struct {
	SessionId  string `json:"SessionId"`
	TokenValue string `json:"TokenValue"`
	StreamUrl  string `json:"StreamUrl"`
}

func compactJSON(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return hex.EncodeToString(b[:])
}

// Run runs one framed verb on member iid through Session Manager: the
// script's AWS.request session branch (:963-989) over session_output
// (:733-784). It calls ssm:StartSession with the config's document and the
// framed command, then session-manager-plugin on a fresh pseudo-terminal
// in its own session and process group, reading until the plugin ends or
// the verb's local bound. Each session id is reported to onSession once,
// synchronously, as soon as it is seen: the StartSession answer's first,
// then any other the plugin prints.
//
// Errors: the 4 MiB output cap and a nonzero plugin exit are
// Refusal(remote); the bound is Uncertain{remote, Timeout} after the
// plugin's process group is killed; a failure to run the plugin is
// Uncertain(remote); a failed StartSession is Uncertain(api); Ctrl-C (ctx)
// kills the group and returns ctx.Err(). The output is then ParseFramed's.
func (a *Adapter) Run(ctx context.Context, iid, verb string, args grouproll.BoxArgs, onSession func(id string)) (grouproll.BoxResult, error) {
	var none grouproll.BoxResult
	if err := requireIID(iid, "record"); err != nil {
		return none, err
	}
	nonce := newNonce()
	command, err := grouproll.RemoteCommand(verb, args, nonce)
	if err != nil {
		return none, err
	}
	path, err := a.checkedPlugin(ctx)
	if err != nil {
		return none, err
	}
	endpoint, err := a.pluginEndpoint(ctx)
	if err != nil {
		return none, err
	}
	request := startRequest{Target: iid, DocumentName: a.c.Document,
		Parameters: map[string][]string{"command": {command}}}
	requestJSON, err := compactJSON(request)
	if err != nil {
		return none, grouproll.Refusal{Key: "record"}
	}

	// The terminal first: failing here costs no session.
	term, err := openPTY()
	if err != nil {
		var r grouproll.Refusal
		if errors.As(err, &r) {
			return none, r
		}
		return none, grouproll.Uncertain{Key: "remote"}
	}
	defer term.close()

	end := time.Now().Add(sessionBound(verb))
	seen := map[string]bool{}
	last := ""
	report := func(id string) {
		if !seen[id] {
			seen[id] = true
			last = id
			if onSession != nil {
				onSession(id)
			}
		}
	}

	out, err := call(ctx, func(c context.Context) (*ssm.StartSessionOutput, error) {
		return a.ssm.StartSession(c, &ssm.StartSessionInput{
			Target:       aws.String(iid),
			DocumentName: aws.String(a.c.Document),
			Parameters:   request.Parameters,
		})
	})
	if err != nil {
		return none, err
	}
	if out.SessionId == nil || !sessionID.MatchString(*out.SessionId) {
		return none, malformed()
	}
	report(*out.SessionId)
	// The observer may have cut the request (the engine does when it
	// cannot journal the id). Then the plugin must not start: the remote
	// command runs only once the plugin attaches. End the session by id.
	if err := ctx.Err(); err != nil {
		_ = a.CancelSession(context.WithoutCancel(ctx), *out.SessionId)
		return none, err
	}
	if out.TokenValue == nil || out.StreamUrl == nil {
		// No plugin can attach to it, so nothing will end it: cancel the
		// session in place. A failed cancel leaves it to idle out.
		_ = a.CancelSession(context.WithoutCancel(ctx), *out.SessionId)
		return none, malformed()
	}
	responseJSON, err := compactJSON(startResponse{SessionId: *out.SessionId,
		TokenValue: *out.TokenValue, StreamUrl: *out.StreamUrl})
	if err != nil {
		return none, malformed()
	}

	argv := []string{responseVariable, a.c.Region, "StartSession", a.c.Profile, requestJSON, endpoint}
	env := append(a.pluginEnvironment(), responseVariable+"="+responseJSON)
	body, err := term.run(ctx, path, argv, env, end, report)
	if err != nil {
		return none, err
	}
	// The script decoded the bytes before anything else; bytes that do not
	// decode reached main as the record text.
	if !utf8.Valid(body) {
		return none, grouproll.Refusal{Key: "record"}
	}
	text := string(body)
	if ids := sessionBannerAny.FindAllStringSubmatch(text, -1); len(ids) == 1 && ids[0][1] != last {
		last = ids[0][1]
		if onSession != nil {
			onSession(last)
		}
	}
	return grouproll.ParseFramed(text, nonce, verb)
}

// scanSessions reports every complete banner in body[from:] and returns
// where the next scan starts: at a banner still waiting for its line end,
// or just short of the end, so a banner split across reads is found once
// it completes. It finds what the script's findall over the whole body
// found, without rescanning megabytes on every read.
func scanSessions(body []byte, from int, report func(string)) int {
	next := from
	for _, m := range sessionBanner.FindAllSubmatchIndex(body[from:], -1) {
		report(string(body[from+m[2] : from+m[3]]))
		next = from + m[1]
	}
	if i := bytes.LastIndex(body[next:], bannerPrefix); i >= 0 {
		return next + i
	}
	if tail := len(body) - len(bannerPrefix) + 1; tail > next {
		return tail
	}
	return next
}

// CancelSession ends session id (ssm:TerminateSession), as the script's
// terminate_session op does after a cut. A malformed id is refused with no
// call.
func (a *Adapter) CancelSession(ctx context.Context, id string) error {
	if !sessionID.MatchString(id) {
		return grouproll.Refusal{Key: "remote"}
	}
	_, err := call(ctx, func(c context.Context) (*ssm.TerminateSessionOutput, error) {
		return a.ssm.TerminateSession(c, &ssm.TerminateSessionInput{SessionId: aws.String(id)})
	})
	return err
}
