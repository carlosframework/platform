// Which mode the CLI runs in, and the console API client for the mode that
// doesn't touch the deployment bucket directly.
//
// Every verb that used to reach straight for CARLOS_DEPLOYMENT_BUCKET /
// CARLOS_DEPLOYMENT_DIR now checks resolveMode first. Direct-mode wins
// whenever either env var is set — that is unchanged behaviour, and it wins
// unconditionally: a box configured for direct bucket access keeps working
// exactly as it always has, whether or not the same machine also happens to
// hold a console credential (`carlos auth login` is meant for a human's
// laptop, not a box; see auth.go's HEADLESS AND BOX-SIDE USE note). Only when
// neither env var is set does the CLI need a credential at all, and it is
// credential-first from there: no local registry, no guessing an account by
// name against a bucket the caller may not even be able to reach — the
// console resolves the account (by sqid OR name) against the caller's own
// memberships, which is also the authorization check.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/schedule"
	"github.com/carlosframework/platform/internal/telemetry"
	"github.com/carlosframework/platform/internal/updatewords"
)

// serviceSessionLabel stands in for the address in "using X as Y" lines
// when the session is a service token: the CLI has no door that tells it
// the credential's name, and a person's whoami does not answer for one.
const serviceSessionLabel = "a service credential (CARLOS_SERVICE_TOKEN)"

// apiSession is the resolved API mode: which console, as whom. console and
// address are carried for messages (Task 5's "logged in to X as Y" lines),
// not used by the calls below.
type apiSession struct {
	c       *consoleClient
	console string // origin, for messages
	address string
	// defAcct memoizes defaultAccount's answer: resolution happens once per
	// invocation however many times a verb asks (runSecretsSet asks twice —
	// once for the seal key, once for the write; two chooser prompts there
	// once sealed a value with one account's key and wrote it to another).
	defAcct *apiAcct
	// The memberships response, fetched at most once (listAccounts):
	// account resolution reads the accounts, app resolution reads each
	// account's apps — same wire bytes, one request.
	accts          []apiAccountEntry
	acctsSupported bool
	acctsFetched   bool
	// defApp memoizes defaultApp's answer, defAcct's rule for the sibling
	// flag: one resolution — and at most one chooser — per invocation.
	defApp string
	// appPrompted records that defaultApp's answer came from the CHOOSER —
	// only interactively-resolved values belong in a save offer (a silent
	// single-app auto-resolve prompting "save?" on every run would nag).
	appPrompted bool
	// deferSaves suppresses the inline save offers (account chooser, app
	// chooser): set by zero-arg deploy, whose ONE combined offer at the end
	// of first-run resolution covers everything (spec: one save offer).
	deferSaves bool
	// shipSwap is the release's own swap demand for ship ("hold" or ""),
	// set from --swap by runShip and runDeploy. A field for deferSaves'
	// reason: ship has many callers and only those two take the flag.
	shipSwap      string
	shipStateless bool
	// shipMail is the release's mail declaration for ship (--mail), set by
	// runShip, runDeploy and runCanaryDeploy and carried exactly as
	// shipSwap is. "" sends no mail key.
	shipMail string
	// shipAssets is the release's asset folders for ship (--assets), set by
	// runShip, carried exactly as shipSwap is. nil sends no assets key.
	shipAssets []string
}

// resolveMode decides which mode the CLI is in. (nil, nil) means direct mode
// — the store env is set, and the caller proceeds exactly as it does today,
// straight against the bucket. A non-nil session means API mode: every call
// goes through the console named in the credential loggedInCredential
// resolved, as the address that credential belongs to.
//
// consoleFlag is the verb's --console value ("" meaning "the only one" —
// pick's ordinary disambiguation rule, unchanged here).
//
// An explicit --console alongside either store env is refused outright
// (design ruling, review round 2026-08-03) rather than silently winning as
// direct mode: the spec's "the two modes never mix in one invocation" intent
// (§1) would otherwise be violated invisibly — someone who typed --console
// meaning it gets bucket access instead, with no signal that their flag was
// ignored. A BARE env with no --console still wins silently, unchanged: that
// half of §1 (operators, CI, box-side scripts) is deliberately untouched.
//
// CARLOS_SERVICE_TOKEN is CI's way in (spec §8): with it set, API mode runs
// as that token against the console named by --console or CARLOS_CONSOLE,
// and nothing else is consulted: no config default, no stored credential,
// no credentials file. A token beside a store env is refused, as --console
// is, because the two name different places to send the work.
func resolveMode(consoleFlag string) (*apiSession, error) {
	bucketSet := os.Getenv("CARLOS_DEPLOYMENT_BUCKET") != ""
	dirSet := os.Getenv("CARLOS_DEPLOYMENT_DIR") != ""
	if consoleFlag != "" && (bucketSet || dirSet) {
		return nil, errors.New("--console conflicts with CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR " +
			"— unset the env to use the console, or drop --console")
	}
	token := os.Getenv("CARLOS_SERVICE_TOKEN")
	if token != "" && (bucketSet || dirSet) {
		return nil, errors.New("CARLOS_SERVICE_TOKEN and CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR are both set. The token works through the console and the store variables go straight to the bucket. Unset one of them.")
	}
	if bucketSet || dirSet {
		return nil, nil
	}
	if token != "" {
		// CI's path (spec §8): the console is named outright, never taken
		// from a config default or a stored credential, and the credentials
		// file is not read.
		console := consoleFlag
		if console == "" {
			console = os.Getenv("CARLOS_CONSOLE")
		}
		if console == "" {
			return nil, errors.New("CARLOS_SERVICE_TOKEN is set but no console is named: set CARLOS_CONSOLE or pass --console")
		}
		origin, err := normalizeConsole(console)
		if err != nil {
			return nil, err
		}
		return &apiSession{c: newConsoleClient(origin, token), console: origin, address: serviceSessionLabel}, nil
	}
	cred, err := loggedInCredential(consoleFlag)
	if err != nil {
		// loggedInCredential's own errors already name their own fix (log in
		// to the right console, re-log in, disambiguate with --console) —
		// except the plain "there are no credentials at all" case (pick's
		// exact, non-interpolated wording below), which never mentions
		// direct mode because pick() has no idea direct mode exists. That's
		// the one case worth widening here: a fresh checkout with neither a
		// bucket/dir nor a login has TWO ways to fix it, and the naked "not
		// logged in" message only offers one.
		if err.Error() == noCredentialsMsg {
			// But "not logged in" is also what pick() says when a credential
			// EXISTS but every entry on disk has expired — its live-credential
			// filter treats an expired entry as absent, so that case reaches
			// this same string. Those are different problems for a person to
			// fix ("configure a target" vs. "log back in"), and conflating
			// them here would tell someone who has in fact logged in before
			// that nothing is configured at all.
			if expired := expiredCredentialFirst(); expired != nil {
				err = &notLoggedInError{Console: expired.Console, Expired: true,
					msg: fmt.Sprintf("the credential for %s expired — run: carlos auth login --console %s",
						expired.Console, expired.Console)}
			} else {
				err = errNoDeploymentTarget
			}
		}
		// A terminal gets the remedy offered, not just named (#162): log in
		// right here and CONTINUE the command the user actually typed.
		// Scripts, n, and EOF keep the exact errors built above.
		cred, err = offerLogin(err, consoleFlag)
		if err != nil {
			return nil, err
		}
	}
	return &apiSession{
		c:       newConsoleClient(cred.Console, cred.Token),
		console: cred.Console,
		address: cred.Address,
	}, nil
}

// consoleMovedError is a permanent-redirect answer from a console (#160):
// the host this CLI was pointed at now lives somewhere else, and the
// message carries the whole story — a script that hits it needs no oracle.
type consoleMovedError struct{ From, To string }

func (e *consoleMovedError) Error() string {
	return fmt.Sprintf("this console has moved: %s -> %s — run: carlos auth login --console %s",
		e.From, e.To, e.To)
}

// consoleMoved inspects one response for a console-shaped redirect. Only a
// PERMANENT redirect (301/308) whose Location names an ABSOLUTE origin
// normalizeConsole would accept (https, or http strictly on-box) and that
// differs from the one dialed counts — 302/307 are what SSO walls and
// identity proxies answer with, and reading those as "the console moved"
// would offer a login to accounts.google.com; a same-origin or path-level
// redirect stays a plain unexpected status; and a Location the CLI would
// refuse to log in to is never surfaced as a destination. The Location is
// trusted for DISPLAY AND PROMPTING only: nothing follows it, and no
// credential exists until the human confirms the device flow against it.
func consoleMoved(from string, status int, location string) *consoleMovedError {
	switch status {
	case http.StatusMovedPermanently, http.StatusPermanentRedirect:
	default:
		return nil
	}
	u, err := url.Parse(location)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return nil
	}
	origin, err := normalizeConsole(u.Scheme + "://" + u.Host)
	if err != nil || origin == from {
		return nil
	}
	return &consoleMovedError{From: from, To: origin}
}

// consoleMovedOffered makes the offer once-per-process: polling verbs
// (`logs -f`, authLogin's approval loop) hit the same 3xx every interval,
// and prompting on each would eat the terminal's stdin; and the offer
// itself runs authLogin, whose polls reach these same response sites — the
// guard is also the re-entrancy stop for a redirect chain. After the one
// offer (taken or declined), every further hit is the typed error.
var consoleMovedOffered bool

// quietConsoleOffers suppresses the offer entirely — set around calls
// whose contract is to degrade silently (whoami's memberships bonus line),
// where even one prompt would make a working command look broken.
var quietConsoleOffers bool

// offerConsoleMoved is the terminal's version of consoleMovedError: explain
// the move, offer the standard device flow against the new host, and — when
// a .carlos/config names the old console — offer to repoint it (keeping
// every other key, account included: the pair moves together). The verb
// still ends nonzero: its request died against the old host mid-flight, and
// "logged in — re-run your command" is the honest state.
func offerConsoleMoved(e *consoleMovedError) error {
	if !interactiveTerminal() || quietConsoleOffers || consoleMovedOffered {
		return e
	}
	consoleMovedOffered = true
	fmt.Fprintf(stdout, "this console has moved: %s -> %s\n", e.From, e.To)
	if !promptYes(stdout, fmt.Sprintf("log in to %s now? [y/N] ", e.To)) {
		return e
	}
	if err := authLogin(stdout, []string{"--console", e.To}); err != nil {
		return err
	}
	if cfgConsole, src, err := configDefault(); err == nil && cfgConsole == e.From && src != "" {
		// The destination is named in the prompt, not only the file: a y
		// here changes where future ships go, and that must never rest on
		// remembering what the previous prompt said.
		if promptYes(stdout, fmt.Sprintf("update %s to point at %s too? [y/N] ", src, e.To)) {
			if err := saveConfigFile(src, e.To, 0o755); err != nil {
				warnf(stdout, "not updated (%s): %v", src, err)
			} else {
				mutedf(stdout, "updated: %s now names %s", src, e.To)
			}
		}
	}
	return fmt.Errorf("logged in to %s — re-run your command against it", e.To)
}

// errNoDeploymentTarget is resolveMode's "nothing configured at all"
// refusal — a var so offerLogin can recognize it by identity rather than
// by matching its wording.
var errNoDeploymentTarget = errors.New("no deployment target configured: " +
	"set CARLOS_DEPLOYMENT_BUCKET (or CARLOS_DEPLOYMENT_DIR) for direct bucket access, " +
	"or run carlos auth login --console <url> to work through a console")

// offerLogin is the interactive half of resolveMode's refusals (#162). On
// a terminal, a refusal that names a console offers to run the device flow
// against it right now; the nothing-configured refusal asks for a URL
// (typing one IS the consent — no second prompt). Everything else — and
// every non-terminal caller — gets the original error back verbatim. The
// login flow itself is authLogin, unchanged: browser approval, per-origin
// credential, no shortcuts.
func offerLogin(origErr error, consoleFlag string) (*credential, error) {
	if !interactiveTerminal() {
		return nil, origErr
	}
	var target string
	var nle *notLoggedInError
	switch {
	case errors.As(origErr, &nle):
		if nle.Expired {
			fmt.Fprintf(stdout, "your login for %s has expired\n", nle.Console)
			if !promptYes(stdout, "log in again now? [y/N] ") {
				return nil, origErr
			}
		} else {
			fmt.Fprintf(stdout, "not logged in to %s\n", nle.Console)
			if !promptYes(stdout, "log in now? [y/N] ") {
				return nil, origErr
			}
		}
		target = nle.Console
	case errors.Is(origErr, errNoDeploymentTarget):
		fmt.Fprintln(stdout, "no console configured and no login found.")
		raw := promptLine(stdout, "console URL (e.g. https://console.carloku.com): ")
		if raw == "" {
			return nil, origErr
		}
		n, err := normalizeConsole(raw)
		if err != nil {
			return nil, err
		}
		target = n
	default:
		return nil, origErr
	}
	if err := authLogin(stdout, []string{"--console", target}); err != nil {
		return nil, err
	}
	return loggedInCredential(consoleFlag)
}

// noCredentialsMsg is (*credentialFile).pick's exact wording (auth.go) for
// "no --console given (and no CARLOS_CONSOLE either) and there is nothing
// live to pick from" — the one pick() refusal that never mentions direct
// mode, since pick has no idea direct mode exists. Matched by exact string
// rather than a sentinel error because pick constructs a fresh error each
// call; this is the one pick() message with no interpolated value, so an
// exact match is precise, not fragile.
//
// It is ALSO the one case pick() reaches both when the credentials file is
// genuinely empty and when it holds only expired entries (pick's "live"
// filter excludes expired credentials before counting), which is why
// resolveMode calls expiredCredentialFirst before treating it as "nothing
// configured".
const noCredentialsMsg = "not logged in — run: carlos auth login --console <url>"

// expiredCredentialFirst reports whether the credentials file holds at
// least one entry and every one of them is expired, returning one such
// entry if so (and nil otherwise, including when the file is empty or
// unreadable). Only ever consulted from the noCredentialsMsg branch above,
// where consoleFlag and CARLOS_CONSOLE are already known to both be empty —
// pick() would have taken its console!="" branch, and returned its OWN
// (already specific) expired-credential message, otherwise.
func expiredCredentialFirst() *credential {
	f, err := loadCredentials()
	if err != nil || len(f.Credentials) == 0 {
		return nil
	}
	now := time.Now()
	for i := range f.Credentials {
		if !f.Credentials[i].Expired(now) {
			return nil
		}
	}
	return &f.Credentials[0]
}

// apiChannel is one row of a channel ladder read back through the console
// API, mirroring the runChannels per-row ERROR behaviour: a channel whose
// pointer failed verification is a row with Err set, not a failed call.
type apiChannel struct {
	Channel    string
	Version    string
	PromotedAt string
	Rung       string
	Err        string
	// Digests is whether the pointer carries signed manifest digests;
	// Straggler is a pointer without them written after digests went on
	// (#253). An older console omits both, which reads as false.
	Digests   bool
	Straggler bool
}

// apiChannelsResult is what `channels` returns: the channel rows plus the
// app's declared pipeline (release pipelines v2, Task 11), folded down to
// the two facts a deploy-side caller actually needs — where a release
// enters and the full order — rather than re-exposing release.Pipeline's
// whole shape over the wire a second time.
//
// PipelineEntry == "" means "no pipeline" — a legacy app on the implicit
// edge/beta/stable ladder, OR a console whose pipeline read failed
// (handleAPIChannels omits both pipeline_entry/pipeline_channels rather
// than failing the listing; this client-side type does not need to tell
// the two apart, since either way there is no entry channel to fall back
// to and the caller's existing no-pipeline behaviour is exactly right).
type apiChannelsResult struct {
	Channels         []apiChannel
	PipelineEntry    string
	PipelineChannels []string
}

// apiPromoteResult and apiShipResult carry the one fact Task 5 needs to
// print a parity message: whether the console did nothing because the
// request already matched what's live (a promote of a version already on
// that channel; a re-ship of bytes already shipped under that version).
// Every other field of the console's response (rung names, artifact
// hashes) is deliberately not modelled here — the CLI already knows the
// version/channel it asked for and prints those, never the server's echo of
// them.
//
// apiShipResult is the one exception: Version (release versioning spec).
// When a ship's meta part carries no version, the CONSOLE mints one from the
// app's target — the caller sent no version to already know, so the
// server's answer is the only place it exists.
type apiPromoteResult struct {
	NoOp bool
	// Held mirrors the console's additive "held" field (Task 6, spec §6.6):
	// true when this is a production app promoting into a rung that bakes.
	// Present on BOTH the promoted and the no-op response — a repeated
	// `carlos deploy` against an unheld app must still watch (the channel
	// already points at the version, but an instance may not have converged
	// yet), so deploy needs this fact on the no-op path too, not only on a
	// fresh promotion.
	Held bool `json:"held"`
	// HeldUntil is when a held promotion lifts, RFC 3339, from a console
	// that knows; "" from an older one.
	HeldUntil string `json:"held_until"`
}

type apiShipResult struct {
	NoOp    bool
	Version string
	// BuildProbe is the app's build-report path, echoed by the ship door
	// (handleAPIShip) and empty for an app that declares none — including
	// against any console built before the field existed, where the key is
	// simply absent and the deploy watch keeps reading the edge's header.
	// `carlos deploy` learns it here rather than through a door of its own:
	// it always ships before it watches, so the value arrives with no extra
	// round trip on a response already scoped to this one app.
	BuildProbe string
}

// apiAcct is one resolved --account/--account-id pair, API-mode: the segment
// the console will resolve, and whether it must match as a sqid only.
type apiAcct struct {
	Seg   string
	Exact bool
}

// apiAccount is resolveAccount's API-mode counterpart. Names resolve
// SERVER-side against the caller's memberships, so --account travels
// verbatim; --account-id travels as the segment plus exact=sqid, so the
// console never name-matches it. Both flags are trimmed exactly as
// resolveAccount trims them, so `--account " ops "` means the same thing in
// either mode, and --account-id passes the same checkAccountID gate — a name
// there is refused on this side of the wire, not turned into a 404 the
// console cannot explain.
func apiAccount(raw, rawID *string) apiAcct {
	if id := checkAccountID(*rawID); id != "" {
		return apiAcct{Seg: id, Exact: true}
	}
	return apiAcct{Seg: strings.TrimSpace(*raw)}
}

// apiPath builds one /api/cli/apps/{account}/{app}/... path. The segment is
// passed through verbatim (sqid or name, exactly what --account carried,
// default "ops") — the console resolves it against the caller's own
// memberships; this client must never resolve it against a local registry.
// --account-id adds ?exact=sqid, the console-side switch that makes the
// segment match as a sqid ONLY (internal/console/apicli.go). Plain string
// concatenation is safe here because no tail this package builds carries a
// query string of its own — every one is a bare path.
func apiPath(a apiAcct, app, tail string) string {
	p := "/api/cli/apps/" + url.PathEscape(a.Seg) + "/" + url.PathEscape(app) + tail
	if a.Exact {
		sep := "?"
		if strings.Contains(p, "?") {
			sep = "&"
		}
		p += sep + "exact=sqid"
	}
	return p
}

// storeEnvTail names the environment a store verb is aimed at, as the query
// parameter every store door reads. "" is the app's own store and adds
// nothing at all, so this CLI's request to an older console is byte-identical
// to the one it has always sent.
//
// It goes in the TAIL rather than after apiPath, because apiPath appends
// `exact=sqid` with its own ?/& check — building the query here keeps one
// place deciding how these paths are punctuated.
func storeEnvTail(tail, env string) string {
	if env == "" {
		return tail
	}
	return tail + "?environment=" + url.QueryEscape(env)
}

func apiAccountStorePath(a apiAcct, tail string) string {
	p := "/api/cli/accounts/" + url.PathEscape(a.Seg) + "/store/" + tail
	if a.Exact {
		p += "?exact=sqid"
	}
	return p
}

// listAccounts fetches the caller's own memberships: GET /api/cli/apps'
// "accounts" array (handleAPIApps — live since main 5856dc5, 2026-08-03).
// supported=false means the console predates the endpoint: the bare mux
// 404, which cannot be the membership gate's 404 because this path carries
// no account or app segment for a gate to refuse. Every other non-200 is
// a real answer (401 expired token, 500) and surfaces via apiErrorFromBody
// — never swallowed into a fallback.
func (s *apiSession) listAccounts(ctx context.Context) (accts []apiAccountEntry, supported bool, err error) {
	// Memoized: account resolution and app resolution both read this, and
	// one invocation makes at most one fetch, however many of them run.
	if s.acctsFetched {
		return s.accts, s.acctsSupported, nil
	}
	status, body, err := s.getJSON(ctx, "/api/cli/apps")
	if err != nil {
		return nil, false, err
	}
	if status == http.StatusNotFound {
		s.accts, s.acctsSupported, s.acctsFetched = nil, false, true
		return nil, false, nil
	}
	if status != http.StatusOK {
		return nil, false, apiErrorFromBody(status, body)
	}
	var out struct {
		Accounts []apiAccountEntry `json:"accounts"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, false, fmt.Errorf("unreadable accounts response from %s: %w", s.console, err)
	}
	s.accts, s.acctsSupported, s.acctsFetched = out.Accounts, true, true
	return out.Accounts, true, nil
}

// defaultAccount answers an omitted --account in API mode (spec:
// docs/superpowers/specs/2026-08-12-account-default-resolution-design.md):
// the config default when its file's console pairs with this session, else
// the caller's one membership, else the chooser (terminal) or the naming
// refusal (script). Whatever is decided for the caller is printed — a
// guessed account that stayed invisible would be the wrong-deployment
// mistake this file already refuses everywhere else.
func (s *apiSession) defaultAccount(ctx context.Context) (apiAcct, error) {
	if s.defAcct != nil {
		return *s.defAcct, nil
	}
	a, err := s.defaultAccountOnce(ctx)
	if err == nil {
		s.defAcct = &a
	}
	return a, err
}

func (s *apiSession) defaultAccountOnce(ctx context.Context) (apiAcct, error) {
	name, src, fileConsole, err := configAccount()
	if err != nil {
		return apiAcct{}, err
	}
	// Honored ONLY when the file names THIS console: the pair is one fact.
	// A consoleless {"account": …} is deliberately not a wildcard — the
	// console key is nearly inert as committed input (no credential, no
	// request), but an account that applied to every console would let a
	// checked-in file silently redirect a ship between stacks the caller
	// really is a member of. saveConfigAccount always writes the pair, so
	// only a hand-written file can even be consoleless.
	if name != "" && fileConsole == s.console {
		// The name travels verbatim, like a typed --account: the console
		// resolves it against the caller's memberships, so a stale config
		// value fails with the same membership 404 a typo would.
		mutedf(stdout, "account: %s (the default from %s)", name, src)
		return apiAcct{Seg: name}, nil
	}
	accts, supported, err := s.listAccounts(ctx)
	if err != nil {
		return apiAcct{}, err
	}
	if !supported {
		// No memberships answer — a console from before the listing
		// endpoint, or any 404-shaped thing in front of one. Keep the
		// pre-discovery default so old consoles regress nothing, but SAY
		// so: a silent ops here followed by the membership 404 is exactly
		// the three-failures-deep riddle #157 was filed about.
		mutedf(stdout, "account: ops (%s did not answer with your memberships)", s.console)
		return apiAcct{Seg: "ops"}, nil
	}
	switch len(accts) {
	case 0:
		return apiAcct{}, fmt.Errorf("your address belongs to no account on %s — create one with: carlos accounts create --name <name>", s.console)
	case 1:
		mutedf(stdout, "account: %s (%s)", accts[0].Name, accts[0].Sqid)
		return apiAcct{Seg: accts[0].Sqid, Exact: true}, nil
	}
	if !interactiveTerminal() {
		return apiAcct{}, severalAccountsErr(accts)
	}
	// ./.carlos/config in the working directory — the same "run it where
	// you want the file" rule as `auth default --project`. Except from
	// $HOME, where that path IS ~/.carlos/config: a y there would silently
	// repoint the machine-wide default console from inside a ship, so the
	// save is not offered at all.
	dest := filepath.Join(".carlos", "config")
	if abs, err := filepath.Abs(dest); err == nil {
		if gp, gerr := globalConfigPath(); gerr == nil && abs == gp {
			dest = ""
		}
	}
	if s.deferSaves {
		// Zero-arg deploy makes ONE combined save offer at the end of
		// first-run resolution — the chooser's own prompt would be a
		// second question about the same file.
		dest = ""
	}
	picked, save, err := chooseAccount(chooserIn, stdout, s.console, accts, dest)
	if err != nil {
		return apiAcct{}, err
	}
	if save && dest != "" {
		// The save is bookkeeping, never a precondition: the human already
		// answered, the account is known, and a read-only checkout must
		// not turn that answer into a dead ship.
		if err := saveConfigAccount(dest, s.console, picked.Name, 0o755); err != nil {
			warnf(stdout, "not saved (%s): %v", dest, err)
		} else {
			mutedf(stdout, "saved: %s is now this directory's default account (%s)", picked.Name, dest)
		}
	}
	return apiAcct{Seg: picked.Sqid, Exact: true}, nil
}

// noAppsError is defaultApp's "this account owns nothing yet" refusal —
// typed so zero-arg deploy can turn it into the create-an-app offer while
// every other verb just prints it.
type noAppsError struct{ Account string }

func (e *noAppsError) Error() string {
	return fmt.Sprintf("account %s has no apps — create one with: carlos apps create --app <name>", e.Account)
}

// defaultApp answers an omitted --app (2026-08-13 project-defaults spec):
// the config default when its file's console pairs with this session,
// else the resolved account's one app, else the chooser (terminal) or the
// naming refusal (script). "" with a nil error means this console cannot
// answer (pre-listing console, or an account the memberships response
// does not name) — the caller falls back to its own usage error, exactly
// the pre-spec behavior. offerSave=false lets zero-arg deploy fold the
// answer into its one combined save instead of prompting twice.
func (s *apiSession) defaultApp(ctx context.Context, acct apiAcct, offerSave bool) (string, error) {
	if s.defApp != "" {
		return s.defApp, nil
	}
	name, src, fileConsole, err := configApp()
	if err != nil {
		return "", err
	}
	if name != "" && fileConsole == s.console {
		mutedf(stdout, "app: %s (the default from %s)", name, src)
		s.defApp = name
		return name, nil
	}
	accts, supported, err := s.listAccounts(ctx)
	if err != nil {
		return "", err
	}
	if !supported {
		return "", nil
	}
	var entry *apiAccountEntry
	for i := range accts {
		if accts[i].Sqid == acct.Seg || accts[i].Name == acct.Seg {
			entry = &accts[i]
			break
		}
	}
	if entry == nil {
		// An explicit --account this token's memberships don't name: the
		// verb's own request will answer that (the membership 404) — app
		// resolution has nothing to add.
		return "", nil
	}
	switch len(entry.Apps) {
	case 0:
		return "", &noAppsError{Account: entry.Name}
	case 1:
		mutedf(stdout, "app: %s", entry.Apps[0])
		s.defApp = entry.Apps[0]
		return entry.Apps[0], nil
	}
	if !interactiveTerminal() {
		return "", severalAppsErr(entry.Name, entry.Apps)
	}
	picked, err := chooseOne(chooserIn, stdout,
		fmt.Sprintf("account %s has several apps:", entry.Name), "app",
		entry.Apps, severalAppsErr(entry.Name, entry.Apps))
	if err != nil {
		return "", err
	}
	s.defApp = picked
	s.appPrompted = true
	if offerSave && !s.deferSaves {
		offerSaveProjectDefaults(s.console, entry.Name, map[string]any{"app": picked},
			fmt.Sprintf("save %s as this project's default app", picked))
	}
	return picked, nil
}

// offerSaveProjectDefaults is the one save prompt every resolution path
// shares: console and account always land with whatever extra keys the
// caller resolved (the file is read as pairs, and a default without its
// console would silently stop applying). Skipped from $HOME (the
// "project" file would be the global config) and never fatal — the
// answers are already in hand, and bookkeeping must not kill the verb.
func offerSaveProjectDefaults(console, account string, extra map[string]any, question string) {
	dest := filepath.Join(".carlos", "config")
	if abs, err := filepath.Abs(dest); err == nil {
		if gp, gerr := globalConfigPath(); gerr == nil && abs == gp {
			return
		}
	}
	if !promptYes(stdout, question+" ("+dest+")? [y/N] ") {
		return
	}
	set := map[string]any{"console": console}
	if account != "" {
		set["account"] = account
	}
	for k, v := range extra {
		set[k] = v
	}
	if err := writeConfigKeys(dest, set, 0o755); err != nil {
		warnf(stdout, "not saved (%s): %v", dest, err)
	} else {
		mutedf(stdout, "saved: project defaults in %s", dest)
	}
}

// resolvedApp is defaultApp's verb-facing wrapper, resolvedAccount's rule
// for the sibling flag: explicit --app travels verbatim; an empty one
// resolves or dies on the verb's own usage message when this console
// cannot answer. Fatal for the same reason resolvedAccount is — every
// caller's next line is the request itself.
func resolvedApp(sess *apiSession, acct apiAcct, app, usage string) string {
	if app != "" {
		return app
	}
	r, err := sess.defaultApp(context.Background(), acct, true)
	if err != nil {
		log.Fatal(err)
	}
	if r == "" {
		log.Fatal(usage)
	}
	return r
}

// resolvedAccount is apiAccount plus the omitted-flag default: the seam
// every API-mode verb reaches through. Explicit flags travel verbatim and
// never touch the network; only an empty pair asks defaultAccount. Fatal
// on refusal because every caller is a verb body whose next line would be
// the request itself — there is nothing for it to do with the error but
// print it and stop.
func resolvedAccount(sess *apiSession, raw, rawID *string) apiAcct {
	a := apiAccount(raw, rawID)
	if a.Seg != "" {
		return a
	}
	if sess == nil {
		// Unreachable from any current verb (each guards its mode before
		// resolving), and kept LOUD: returning the empty segment would
		// build /api/cli/apps//<app> and answer a client-side bug with the
		// membership-404 riddle.
		log.Fatal("resolvedAccount: no session — a direct-mode path reached API account resolution (a bug in this binary)")
	}
	r, err := sess.defaultAccount(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	return r
}

// notFoundErr is what every call here returns for a 404 whose body carries
// no JSON "error" field. apiAccountApp (internal/console/apicli.go) answers
// an unknown account, an unknown app, and someone else's account with the
// SAME http.NotFound — a byte-identical text/plain body, not JSON, by design
// (a token holder must not learn which of those three it was). This is the
// one sane message for all three. A 404 that DOES carry an "error" field
// (an unshipped version on promote, a channel with no history on rollback)
// is a genuine server diagnosis, and apiErrorFromBody surfaces THAT text
// instead — never rewritten into this one.
func notFoundErr() error {
	return errMembershipNotFound
}

// errMembershipNotFound is notFoundErr's one value, so a caller that can
// narrow the riddle (recordNotFound, instances_cli.go) can recognise it with
// errors.Is rather than by matching its text.
var errMembershipNotFound = errors.New("not found: check --account and --app, and that your token's address is a member")

// hasJSONError reports whether a body carries the {"error": "..."} shape —
// the difference between a door's own diagnosis and the mux's byte-identical
// text/plain refusal. apiErrorFromBody asks it to decide which message to
// give; a caller with a better sentence for the second case (relayRotate)
// asks the same question rather than string-matching the answer.
func hasJSONError(body []byte) bool {
	var e struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &e) == nil && e.Error != ""
}

// apiErrorFromBody turns a non-2xx status and its raw body into an error.
// The JSON {"error": "..."} shape is tried FIRST, whatever the status code —
// several doors (promote's unshipped-version 404, rollback's no-history 409)
// answer a real diagnosis worth showing verbatim. Only when the body has no
// such field at all — exactly what apiAccountApp's gate sends, a text/plain
// "404 page not found" — does a 404 fall back to the generic membership
// message; every other unreadable body just reports its status.
func apiErrorFromBody(status int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	if status == http.StatusNotFound {
		return notFoundErr()
	}
	return fmt.Errorf("unexpected response (status %d)", status)
}

// getJSON runs one JSON GET and hands back the status and raw body without
// interpreting a non-200 as an error itself, for the same reason postJSON
// doesn't: a caller here needs the FULL body (to try apiErrorFromBody's
// json-first decode), not just a pre-picked message.
func (s *apiSession) getJSON(ctx context.Context, path string) (int, []byte, error) {
	status, _, body, err := s.getJSONHeader(ctx, path)
	return status, body, err
}

// getJSONHeader is getJSON that also hands back the response headers, for
// the caller that reads one (Retry-After).
func (s *apiSession) getJSONHeader(ctx context.Context, path string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.c.base+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	if merr := consoleMoved(s.c.base, res.StatusCode, res.Header.Get("Location")); merr != nil {
		return res.StatusCode, res.Header, nil, offerConsoleMoved(merr)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, res.Header, nil, err
	}
	return res.StatusCode, res.Header, body, nil
}

// sendJSON runs one JSON request over the given method and hands back the
// status and raw body without interpreting a non-200 as an error itself —
// the one request-building body postJSON/putJSON/patchJSON share (Task 8
// review: three byte-identical copies, method aside, was past the line).
// Unlike (*consoleClient).do, which keeps only a bare "error" string, some
// callers (promote, rollback) need the FULL body on a stable refusal — its
// console_url would otherwise be discarded before the caller ever sees it —
// which is why this returns the raw body rather than pre-deciding what
// counts as an error.
func (s *apiSession) sendJSON(ctx context.Context, method, path string, in any) (int, []byte, error) {
	status, _, body, err := s.sendJSONHeader(ctx, method, path, in, nil)
	return status, body, err
}

// sendJSONHeader is sendJSON with request headers added (hdr, which may be
// nil) and the response headers handed back, for the door that compares and
// swaps on an ETag (the app policy door's If-Match).
func (s *apiSession) sendJSONHeader(ctx context.Context, method, path string, in any, hdr http.Header) (int, http.Header, []byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, s.c.base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, nil, err
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	if merr := consoleMoved(s.c.base, res.StatusCode, res.Header.Get("Location")); merr != nil {
		return res.StatusCode, res.Header, nil, offerConsoleMoved(merr)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, res.Header, nil, err
	}
	return res.StatusCode, res.Header, body, nil
}

// postJSON is sendJSON pinned to POST — the console door shape a create or
// an action verb (promote, restart, ...) always speaks.
func (s *apiSession) postJSON(ctx context.Context, path string, in any) (int, []byte, error) {
	return s.sendJSON(ctx, http.MethodPost, path, in)
}

// consoleRefusal decodes the generalized {"error", "console_url"} 403 shape
// every guarded write door in this family answers with — handleAPIPromote
// and handleAPIRollback's stable/passkey refusal (apicli.go) and
// handleAPIPipelinePut's own passkey-rule refusal (release pipelines v2
// §5) alike — and, when it matches, returns the error the caller should
// see: the console's own refusal text plus where to finish the job. A
// passkey step-up has no bearer-token equivalent, so a channel that demands
// one always ends here, never on this machine. Named for what it now covers
// (not only stable) since Task 10 widened its call sites beyond promote and
// rollback to `carlos pipeline`'s own writes.
func consoleRefusal(status int, body []byte) (error, bool) {
	if status != http.StatusForbidden {
		return nil, false
	}
	var refusal struct {
		Error      string `json:"error"`
		ConsoleURL string `json:"console_url"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.Error == "" {
		return nil, false
	}
	return fmt.Errorf("%s\n  %s", refusal.Error, refusal.ConsoleURL), true
}

// apiProposedError is what a guarded write (promote, rollback, or a
// `carlos pipeline` edit that touches an already-guarded channel) returns
// instead of landing: the console answered 202, spec §4's bearer-token
// shape — a token can never carry a passkey quorum, so the change is
// recorded at zero confirmations and must be finished in the console. Every
// caller here must check for this with errors.As and print it rather than
// let it fall through to apiErrorFromBody, which would otherwise report the
// misleading "unexpected response (status 202)" (the CLI-lies-about-its-
// outcome bug this type exists to close).
type apiProposedError struct {
	PendingID  string
	Needed     int
	Confirmed  int
	ConsoleURL string
}

func (e *apiProposedError) Error() string {
	return fmt.Sprintf("proposed — needs %d confirmation(s); finish at %s", e.Needed, e.ConsoleURL)
}

// proposedFromBody decodes a 202's body — proposeOverAPI's
// {"result","pending_id","needed","confirmed","console_url"} shape
// (pendinghandlers.go) — into an *apiProposedError. The body is decoded
// best-effort: even an unreadable one still yields a usable error, because
// the status code alone already says "proposed", and dropping the whole
// thing here would lose the console_url an operator needs to actually
// finish the job.
func proposedFromBody(body []byte) error {
	var res struct {
		PendingID  string `json:"pending_id"`
		Needed     int    `json:"needed"`
		Confirmed  int    `json:"confirmed"`
		ConsoleURL string `json:"console_url"`
	}
	json.Unmarshal(body, &res)
	return &apiProposedError{PendingID: res.PendingID, Needed: res.Needed, Confirmed: res.Confirmed, ConsoleURL: res.ConsoleURL}
}

// promote asks the console to promote version onto channel. The response's
// "result" is the one field read here — "noop" when the ladder already had
// this version on this channel — because everything else the response
// carries (RUNG names in From/To) is not what the caller prints: the CLI
// already knows the version/channel it asked for and prints those, never
// res.From/res.To.
//
// hotfix rides along as a plain field (release pipelines v2, Task 10): the
// console's promote door reads it strictly after its own rules decision
// (handleAPIPromote's doc comment), so sending it is never itself a bypass
// of anything this call site doesn't already ask for.
func (s *apiSession) promote(ctx context.Context, a apiAcct, app, version, channel string, hotfix, retry bool, messages ...string) (apiPromoteResult, error) {
	message := firstMutationMessage(messages)
	// A retry names this invocation, so the console treats a resend of the
	// same request as that request (stateless replicas retry intent).
	requestID := ""
	if retry {
		requestID = rand.Text()
	}
	in := struct {
		Version   string `json:"version"`
		Channel   string `json:"channel"`
		Hotfix    bool   `json:"hotfix,omitempty"`
		Retry     bool   `json:"retry,omitempty"`
		Message   string `json:"message,omitempty"`
		RequestID string `json:"request_id,omitempty"`
	}{version, channel, hotfix, retry, message, requestID}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/promote"), in)
	if err != nil {
		return apiPromoteResult{}, err
	}
	if status == http.StatusOK {
		var res struct {
			Result    string `json:"result"`
			Held      bool   `json:"held"`
			HeldUntil string `json:"held_until"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			return apiPromoteResult{}, fmt.Errorf("promote: unreadable response: %w", err)
		}
		return apiPromoteResult{NoOp: res.Result == "noop", Held: res.Held, HeldUntil: res.HeldUntil}, nil
	}
	if status == http.StatusAccepted {
		return apiPromoteResult{}, proposedFromBody(body)
	}
	if refErr, ok := consoleRefusal(status, body); ok {
		return apiPromoteResult{}, refErr
	}
	return apiPromoteResult{}, apiErrorFromBody(status, body)
}

// apiCreateAppResult carries what `carlos apps create` prints: the console's
// canonical account sqid (the segment the caller typed may have been a
// name), the normalized app name, and the app's console page.
// Placement is what the console actually stored for the "place" field this
// call's request carried — "" for both "no place was requested" and "a
// place WAS requested but did not stick" (an older console that never
// echoes the field at all leaves this at the same "" zero value
// encoding/json gives an explicit empty string, which is exactly what makes
// it usable as the one signal runAppsCreate needs — see
// placementMismatchErr, apps.go). ControlPlane and BuildProbe are the same
// kind of echo for the two claim-time flags (Task 3): what the console
// actually stamped on the row, read back after the write, not merely what
// the request asked for.
type apiCreateAppResult struct {
	Account      string `json:"account"`
	App          string `json:"app"`
	URL          string `json:"url"`
	Placement    string `json:"placement"`
	ControlPlane bool   `json:"control_plane"`
	BuildProbe   string `json:"build_probe"`

	// The app region the console STORED (nearest-region spec §9.1), under
	// its name. Absent from an older console, which the CLI reads as "no
	// app region recorded".
	Region           string `json:"region"`
	RegionName       string `json:"region_name"`
	RegionSource     string `json:"region_source"`
	RegionsAvailable int    `json:"regions_available"`
	// RegionLabel is the stored region's label, "London (UK)" (region
	// labels spec §4); "" from an older console.
	RegionLabel string `json:"region_label"`

	// Analytics is what the new app's counting resolves to after the
	// create, "edge" or "off", and AnalyticsFrom where that comes from
	// ("app", "account" or "default"). Both "" from an older console, which
	// also ignores a requested choice; runAppsCreate checks the echo.
	Analytics     string `json:"analytics"`
	AnalyticsFrom string `json:"analytics_from"`

	// HAPool and HAStatus are the console's echo for a born-HA create:
	// the pool the app joined and the status sentence. Both "" from an
	// older console, which ignores "ha"; runAppsCreate checks the echo.
	HAPool   string `json:"ha_pool"`
	HAStatus string `json:"ha_status"`
}

// createApp claims one app name through the console — the API door onto the
// same claim the browser's New app form makes. The path is the literal
// `new` segment (mirroring /a/{sqid}/apps/new), which apiPath builds when
// handed "new" as the app.
//
// place is "" or a "fleet/<name>" target (runAppsCreate's --place flag,
// already grammar-checked client-side before this is ever called) — the
// server (handleAPICreateApp, internal/console/apicli.go) applies the SAME
// two checks `carlos apps place` uses on its own target (grammar again,
// server-side, plus fleet ownership) before the app is created, so an
// invalid or foreign place refuses the whole create rather than silently
// creating an unplaced app.
//
// controlPlane and buildProbe are the claim-time flags Task 3 adds
// (-control-plane, -build-probe): carried in the SAME request that claims
// the name, so no SECOND round trip is needed to flag the row. That is not
// the same as atomicity — server-side (handleAPICreateApp,
// internal/console/apicli.go) it is still two writes inside one handler,
// the claim then the stamps, and that handler's own comment is the honest
// account of the window that leaves. The client's job is only to make sure
// the flags travel with the claim rather than after it.
//
// controlPlane costs an owner-only 403
// (server-side; there is no client-side role check possible here) and
// buildProbe is grammar-checked client-side before this is ever called
// (validBuildProbe, apps.go), same "a shape the server is certain to
// refuse should cost nothing" principle as place.
func (s *apiSession) createApp(ctx context.Context, a apiAcct, app, place string, controlPlane bool, buildProbe, region, timezone string) (apiCreateAppResult, error) {
	return s.createAppAnalytics(ctx, a, app, place, controlPlane, buildProbe, region, timezone, "")
}

// createAppAnalytics is createApp with the new app's analytics choice:
// "" follows the account, "edge" or "off" asks for that (`carlos apps create
// --analytics/--no-analytics`). Only an owner may ask for something other
// than the account's default; the console refuses anyone else before the
// name is claimed.
func (s *apiSession) createAppAnalytics(ctx context.Context, a apiAcct, app, place string, controlPlane bool, buildProbe, region, timezone, analytics string) (apiCreateAppResult, error) {
	return s.createAppHA(ctx, a, app, place, controlPlane, buildProbe, region, timezone, analytics, false)
}

// createAppHA is createAppAnalytics with ha: ask for a born-HA app
// (`carlos apps create --ha`). "ha" is omitempty, so a plain create's body is
// unchanged.
func (s *apiSession) createAppHA(ctx context.Context, a apiAcct, app, place string, controlPlane bool, buildProbe, region, timezone, analytics string, ha bool) (apiCreateAppResult, error) {
	in := struct {
		Name         string `json:"name"`
		Place        string `json:"place,omitempty"`
		ControlPlane bool   `json:"control_plane,omitempty"`
		BuildProbe   string `json:"build_probe,omitempty"`
		Region       string `json:"region,omitempty"`
		Timezone     string `json:"timezone,omitempty"`
		Analytics    string `json:"analytics,omitempty"`
		HA           bool   `json:"ha,omitempty"`
	}{app, place, controlPlane, buildProbe, region, timezone, analytics, ha}
	status, body, err := s.postJSON(ctx, apiPath(a, "new", ""), in)
	if err != nil {
		return apiCreateAppResult{}, err
	}
	if status == http.StatusNotFound {
		// Unlike every other verb's 404 there is no --app to second-guess:
		// the create door only 404s on the account.
		return apiCreateAppResult{}, errors.New("not found: check --account, and that your token's address is a member")
	}
	if status != http.StatusOK {
		return apiCreateAppResult{}, apiErrorFromBody(status, body)
	}
	var res apiCreateAppResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiCreateAppResult{}, fmt.Errorf("apps create: unreadable response: %w", err)
	}
	return res, nil
}

// apiAppDefault, apiRegionEntry and apiRegionsResult are the CLI's view of
// GET …/regions (nearest-region spec §9.3). AppDefault is nil from a
// console that predates it. Region is the STORED region in the console's own
// vocabulary: a home app reports the home's code, never "".
type apiAppDefault struct {
	Region         string `json:"region"`
	Name           string `json:"name"`
	Label          string `json:"label"` // region labels spec §4; "" from an older console
	Source         string `json:"source"`
	Effective      string `json:"effective"`
	Reason         string `json:"reason"`
	Available      *bool  `json:"available"`
	RegionKnown    bool   `json:"region_known"`
	PlacementKnown bool   `json:"placement_known"`
	InstanceDomain string `json:"instance_domain"`
}

type apiRegionEntry struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Label string `json:"label"` // region labels spec §4; "" from an older console
}

type apiRegionsResult struct {
	Regions    []apiRegionEntry `json:"regions"`
	Default    string           `json:"default"`
	AppDefault *apiAppDefault   `json:"app_default"`
}

// nameOf is the place name the console gave code, else the code itself.
func (r apiRegionsResult) nameOf(code string) string {
	for _, e := range r.Regions {
		if e.Code == code && e.Name != "" {
			return e.Name
		}
	}
	return code
}

// labelOf is the console's label for code (region labels §4), else nameOf's
// answer: the full place an older console sent, or the code.
func (r apiRegionsResult) labelOf(code string) string {
	for _, e := range r.Regions {
		if e.Code == code {
			if p := cleanPlace(e.Label); p != "" {
				return p
			}
		}
	}
	return r.nameOf(code)
}

// appRegions reads GET …/regions for app: the regions the console knows and,
// from a console that has it, the app's own default.
func (s *apiSession) appRegions(ctx context.Context, a apiAcct, app string) (apiRegionsResult, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/regions"))
	if err != nil {
		return apiRegionsResult{}, err
	}
	if status != http.StatusOK {
		return apiRegionsResult{}, apiErrorFromBody(status, body)
	}
	var out apiRegionsResult
	if err := json.Unmarshal(body, &out); err != nil {
		return apiRegionsResult{}, fmt.Errorf("regions: unreadable response: %w", err)
	}
	return out, nil
}

// rollback asks the console to roll channel back to its previous version.
// There is no noop case for a rollback — it either has a previous version to
// land on (409 if not) or it doesn't. It DOES have a proposed case, exactly
// as promote does: a pipelined channel that demands promote_approvals turns
// this into a 202 (handleAPIRollback, apicli.go), which is why this can no
// longer stay error-or-nil — *apiProposedError is a real, expected return
// alongside a genuine failure, and runRollback tells them apart with
// errors.As.
func (s *apiSession) rollback(ctx context.Context, a apiAcct, app, channel string, messages ...string) error {
	message := firstMutationMessage(messages)
	in := struct {
		Channel string `json:"channel"`
		Message string `json:"message,omitempty"`
	}{channel, message}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/rollback"), in)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusAccepted {
		return proposedFromBody(body)
	}
	if refErr, ok := consoleRefusal(status, body); ok {
		return refErr
	}
	return apiErrorFromBody(status, body)
}

// apiRestartResult is what `carlos restart` prints: the console's CANONICAL
// account sqid and app name, since the segment the caller typed may have been
// a name resolved server-side.
type apiRestartResult struct {
	Account string `json:"account"`
	App     string `json:"app"`
}

// dbClient is the `carlos db` replica client for one instance (db.go): a
// read-only litestream.ReplicaClient whose every request is a GET through
// this session's console, as this session's person. The account segment
// and its ?exact=sqid switch ride on apiPath, exactly as every other verb's
// do; the client itself only ever names a coordinate.
func (s *apiSession) dbClient(a apiAcct, app, host string) *dbdoor.Client {
	return dbdoor.NewClient(func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
		return s.c.doStream(ctx, http.MethodGet, apiPath(a, app, "/db/"+url.PathEscape(host)+tail), nil, -1, h)
	})
}

// restart asks the console to request a process cycle for app on every box
// that serves it (issue #113). Mirrors trashApp's shape — postJSON, a 200
// decodes, anything else is apiErrorFromBody's job — with ONE addition, the
// 404.
//
// A 404 here is genuinely ambiguous, and pretending otherwise would be a lie
// in one direction or the other. An old console has no /restart route at all,
// so net/http's mux answers exactly the same byte-identical "404 page not
// found" apiAccountApp gives an unknown account, someone else's account, or an
// app that isn't there — there is nothing in the response to tell them apart.
// So the message names BOTH, shortest fix first, the same way restoreApp
// widens its own 404 rather than inventing certainty it doesn't have.
func (s *apiSession) restart(ctx context.Context, a apiAcct, app string, messages ...string) (apiRestartResult, error) {
	message := firstMutationMessage(messages)
	in := struct {
		Message string `json:"message,omitempty"`
	}{message}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/restart"), in)
	if err != nil {
		return apiRestartResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiRestartResult{}, fmt.Errorf("%w — or this console predates `carlos restart` "+
				"(no restart door on it at all), in which case redeploy the console first", notFoundErr())
		}
		return apiRestartResult{}, apiErrorFromBody(status, body)
	}
	var res apiRestartResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiRestartResult{}, fmt.Errorf("restart: unreadable response: %w", err)
	}
	return res, nil
}

// apiRestartScopeRoute is one route a narrowed restart addressed — the
// console's answer to "what exactly is about to stop". Hibernate is not
// decoration: a hibernating route is named AND left asleep, and an operator
// who sees it listed with no explanation would read that as a failure.
type apiRestartScopeRoute struct {
	Host        string `json:"host"`
	Environment string `json:"environment"`
	Unit        string `json:"unit"`
	Hibernate   bool   `json:"hibernate"`
}

// apiRestartScopeResult is what the narrowed door answers with. Requested is
// FALSE for a dry run and true otherwise, so the CLI never has to infer from
// its own flags what the console did — the console says.
type apiRestartScopeResult struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Scope   struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"scope"`
	DryRun    bool                   `json:"dry_run"`
	Requested bool                   `json:"requested"`
	Routes    []apiRestartScopeRoute `json:"routes"`
}

// restartScoped asks the console to cycle ONE route, or everything reading one
// config environment — or, with dryRun, to say what that would be and touch
// nothing (discussion #16).
//
// A separate path from restart() above, not a body on it, and the 404 message
// is where that shows. The old door reads no body at all: a narrowed request
// sent there would be answered by restarting every instance the app owns,
// which is the accident this exists to prevent. So the CLI asks a path an old
// console does not serve, gets net/http's byte-identical "404 page not found",
// and says all three things it could mean — shortest fix first — the way
// restart() widens its own.
func (s *apiSession) restartScoped(ctx context.Context, a apiAcct, app, host, environment string, dryRun bool, messages ...string) (apiRestartScopeResult, error) {
	message := firstMutationMessage(messages)
	in := struct {
		Host        string `json:"host"`
		Environment string `json:"environment"`
		DryRun      bool   `json:"dry_run"`
		Message     string `json:"message,omitempty"`
	}{host, environment, dryRun, message}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/restart/scope"), in)
	if err != nil {
		return apiRestartScopeResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiRestartScopeResult{}, fmt.Errorf("%w — or this console predates narrowed restarts "+
				"(--host, --environment, --dry-run), in which case redeploy the console first; "+
				"`carlos restart --app` still works on it, but cycles every instance the app has", notFoundErr())
		}
		return apiRestartScopeResult{}, apiErrorFromBody(status, body)
	}
	var res apiRestartScopeResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiRestartScopeResult{}, fmt.Errorf("restart: unreadable response: %w", err)
	}
	return res, nil
}

// apiScheduleList mirrors handleAPIScheduleList's wire shape
// (internal/console/apischedule.go's scheduleAnswer) byte for byte — this
// binary never imports internal/console, so the shape is redeclared here
// rather than shared. Three of the four schedule doors answer with this;
// scheduleRun answers with its own small {"requested":...} shape instead,
// since a run touches no declaration.
type apiScheduleList struct {
	Account   string              `json:"account"`
	App       string              `json:"app"`
	Schedules []schedule.Schedule `json:"schedules"`
	Instances []schedule.Status   `json:"instances"`
	UpdatedAt string              `json:"updated_at"`
}

// scheduleDoorNotFoundErr is restart's own 404 widening, renamed: ls and
// set carry no {name} segment, so a 404 from either can only be the
// account/app membership gate (apiAccountApp) or a console that predates
// this door at all.
func scheduleDoorNotFoundErr() error {
	return fmt.Errorf("%w — or this console predates `carlos schedule` "+
		"(no schedule door on it at all), in which case redeploy the console first", notFoundErr())
}

// scheduleNameNotFoundErr widens scheduleDoorNotFoundErr for rm and run:
// their {name} segment adds a THIRD cause behind the same byte-identical
// 404 (declaredSchedule, internal/console/apischedule.go, answers an
// undeclared name with the same http.NotFound apiAccountApp's membership
// gate uses) — a probe must not be able to tell any of the three apart, so
// the message names all of them, cheapest fix first.
func scheduleNameNotFoundErr() error {
	return fmt.Errorf("%w, or --name is not declared — or this console predates `carlos schedule` "+
		"(no schedule door on it at all), in which case redeploy the console first", notFoundErr())
}

// scheduleList asks the console what app has declared plus what every
// instance last reported (handleAPIScheduleList). A read: no write budget,
// no audit line on the console side.
func (s *apiSession) scheduleList(ctx context.Context, a apiAcct, app string) (apiScheduleList, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/schedules"))
	if err != nil {
		return apiScheduleList{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiScheduleList{}, scheduleDoorNotFoundErr()
		}
		return apiScheduleList{}, apiErrorFromBody(status, body)
	}
	var res apiScheduleList
	if err := json.Unmarshal(body, &res); err != nil {
		return apiScheduleList{}, fmt.Errorf("schedule ls: unreadable response: %w", err)
	}
	return res, nil
}

// scheduleSet asks the console to declare or replace sc by name
// (handleAPIScheduleSet). The console re-validates sc.Validate() itself —
// this call's caller (schedule.go's runScheduleSet) has already run the
// same check, so most bad requests never reach here at all, but the
// console's answer is what actually lands, never assumed.
func (s *apiSession) scheduleSet(ctx context.Context, a apiAcct, app string, sc schedule.Schedule) (apiScheduleList, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/schedules"), sc)
	if err != nil {
		return apiScheduleList{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiScheduleList{}, scheduleDoorNotFoundErr()
		}
		return apiScheduleList{}, apiErrorFromBody(status, body)
	}
	var res apiScheduleList
	if err := json.Unmarshal(body, &res); err != nil {
		return apiScheduleList{}, fmt.Errorf("schedule set: unreadable response: %w", err)
	}
	return res, nil
}

// scheduleRemove asks the console to drop name (handleAPIScheduleRemove).
func (s *apiSession) scheduleRemove(ctx context.Context, a apiAcct, app, name string) (apiScheduleList, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/schedules/"+url.PathEscape(name)+"/delete"), struct{}{})
	if err != nil {
		return apiScheduleList{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiScheduleList{}, scheduleNameNotFoundErr()
		}
		return apiScheduleList{}, apiErrorFromBody(status, body)
	}
	var res apiScheduleList
	if err := json.Unmarshal(body, &res); err != nil {
		return apiScheduleList{}, fmt.Errorf("schedule rm: unreadable response: %w", err)
	}
	return res, nil
}

// apiScheduleRunResult is handleAPIScheduleRun's answer:
// {"requested":true,"account","app","name"} — the console's CANONICAL
// account sqid and app name, since the segment the caller typed may have
// been a name resolved server-side (restart's apiRestartResult, verbatim
// reasoning; review finding on 23966c9: printing the locally-resolved
// segment here diverged from ls/set/rm, which all print what the console
// echoed back).
type apiScheduleRunResult struct {
	Requested bool   `json:"requested"`
	Account   string `json:"account"`
	App       string `json:"app"`
	Name      string `json:"name"`
}

// scheduleRun asks the console to touch name's run signal
// (handleAPIScheduleRun) — TouchRun's etag movement, never its content, is
// the signal every box's converge pass acts on, restart-gen's own
// mechanism. The response's canonical account/app/name are decoded and
// returned so the caller prints the SAME kind of canonical value
// ls/set/rm do, never the segment this terminal happened to resolve.
func (s *apiSession) scheduleRun(ctx context.Context, a apiAcct, app, name string) (apiScheduleRunResult, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/schedules/"+url.PathEscape(name)+"/run"), struct{}{})
	if err != nil {
		return apiScheduleRunResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiScheduleRunResult{}, scheduleNameNotFoundErr()
		}
		return apiScheduleRunResult{}, apiErrorFromBody(status, body)
	}
	var res apiScheduleRunResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiScheduleRunResult{}, fmt.Errorf("schedule run: unreadable response: %w", err)
	}
	return res, nil
}

// apiFeaturesResult mirrors the console's features answer (apifeatures.go):
// the app's map as the platform now serves it, who last changed it and
// when, and — on a set — whether this call changed anything.
type apiFeaturesResult struct {
	Account  string            `json:"account"`
	App      string            `json:"app"`
	Features map[string]string `json:"features"`
	SetBy    string            `json:"set_by"`
	SetAt    string            `json:"set_at"`
	Changed  bool              `json:"changed"`
}

func (s *apiSession) features(ctx context.Context, a apiAcct, app string) (apiFeaturesResult, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/features"))
	return decodeFeatures(status, body, err)
}

func (s *apiSession) setFeatures(ctx context.Context, a apiAcct, app string, set map[string]string, unset []string, messages ...string) (apiFeaturesResult, error) {
	message := firstMutationMessage(messages)
	in := struct {
		Set     map[string]string `json:"set,omitempty"`
		Unset   []string          `json:"unset,omitempty"`
		Message string            `json:"message,omitempty"`
	}{set, unset, message}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/features"), in)
	return decodeFeatures(status, body, err)
}

func decodeFeatures(status int, body []byte, err error) (apiFeaturesResult, error) {
	if err != nil {
		return apiFeaturesResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiFeaturesResult{}, fmt.Errorf("%w — or this console predates `carlos features` "+
				"(deploy a console built from current main)", apiErrorFromBody(status, body))
		}
		return apiFeaturesResult{}, apiErrorFromBody(status, body)
	}
	var res apiFeaturesResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiFeaturesResult{}, fmt.Errorf("features: unreadable response: %w", err)
	}
	return res, nil
}

// apiRetentionResult mirrors the console's retention answer: the policy as
// recorded, plus the console's own count of currently-eligible versions —
// computed console-side because this terminal has no bucket. Eligible is a
// pointer: nil means the console could not compute the count, which the CLI
// says out loud rather than printing a lying zero.
type apiRetentionResult struct {
	Account          string   `json:"account"`
	App              string   `json:"app"`
	Keep             int      `json:"keep"`
	Off              bool     `json:"off"`
	DryRun           bool     `json:"dry_run"`
	Eligible         *int     `json:"eligible"`
	Total            int      `json:"total"`
	EligibleVersions []string `json:"eligible_versions"`
}

func (s *apiSession) retention(ctx context.Context, a apiAcct, app string) (apiRetentionResult, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/retention"))
	return decodeRetention(status, body, err)
}

func (s *apiSession) setRetention(ctx context.Context, a apiAcct, app string, keep int, off, dryRun bool) (apiRetentionResult, error) {
	in := struct {
		Keep   int  `json:"keep,omitempty"`
		Off    bool `json:"off,omitempty"`
		DryRun bool `json:"dry_run,omitempty"`
	}{keep, off, dryRun}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/retention"), in)
	return decodeRetention(status, body, err)
}

func decodeRetention(status int, body []byte, err error) (apiRetentionResult, error) {
	if err != nil {
		return apiRetentionResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiRetentionResult{}, fmt.Errorf("%w — or this console predates `carlos releases retention` "+
				"(deploy a console built from current main)", apiErrorFromBody(status, body))
		}
		return apiRetentionResult{}, apiErrorFromBody(status, body)
	}
	var res apiRetentionResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiRetentionResult{}, fmt.Errorf("retention: unreadable response: %w", err)
	}
	return res, nil
}

// channels reads one app's channel ladder — and its pipeline envelope, when
// the console carries one — through the console.
func (s *apiSession) channels(ctx context.Context, a apiAcct, app string) (apiChannelsResult, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/channels"))
	if err != nil {
		return apiChannelsResult{}, err
	}
	if status != http.StatusOK {
		return apiChannelsResult{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Channels []struct {
			Channel    string `json:"channel"`
			Version    string `json:"version"`
			PromotedAt string `json:"promoted_at"`
			Rung       string `json:"rung"`
			Error      string `json:"error"`
			Digests    bool   `json:"digests"`
			Straggler  bool   `json:"straggler"`
		} `json:"channels"`
		// PipelineEntry/PipelineChannels are two flat, top-level keys — NOT
		// nested under a "pipeline" object — deliberately distinct from the
		// full release.Pipeline object `carlos pipeline` reads under that
		// name (review fix round 1: the same JSON key meaning an object on
		// one door and a string on another was a trap for any future
		// consumer). Both are absent together for BOTH "no pipeline key at
		// all" (an older console) and "this app has no pipeline" (a
		// confirmed-legacy app) AND a pipeline read failure server-side —
		// this client has no need to tell those apart; see
		// apiChannelsResult's doc comment.
		PipelineEntry    string   `json:"pipeline_entry"`
		PipelineChannels []string `json:"pipeline_channels"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiChannelsResult{}, fmt.Errorf("channels: unreadable response: %w", err)
	}
	out := apiChannelsResult{
		Channels:         make([]apiChannel, len(res.Channels)),
		PipelineEntry:    res.PipelineEntry,
		PipelineChannels: res.PipelineChannels,
	}
	for i, ch := range res.Channels {
		out.Channels[i] = apiChannel{
			Channel: ch.Channel, Version: ch.Version,
			PromotedAt: ch.PromotedAt, Rung: ch.Rung, Err: ch.Error,
			Digests: ch.Digests, Straggler: ch.Straggler,
		}
	}
	return out, nil
}

type apiResignPlan struct {
	Channel        string   `json:"channel"`
	Version        string   `json:"version"`
	Digest         string   `json:"digest"`
	History        []string `json:"history"`
	HistoryDigests []string `json:"history_digests"`
	Computed       []bool   `json:"computed"`
}

// resignPlan asks the console what `channels resign` would sign. Nothing is
// written.
func (s *apiSession) resignPlan(ctx context.Context, a apiAcct, app, channel string) (apiResignPlan, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/channels/resign"), map[string]string{"channel": channel})
	if err != nil {
		return apiResignPlan{}, err
	}
	if status != http.StatusOK {
		return apiResignPlan{}, apiErrorFromBody(status, body)
	}
	var p apiResignPlan
	if err := json.Unmarshal(body, &p); err != nil {
		return apiResignPlan{}, fmt.Errorf("resign: unreadable response: %w", err)
	}
	if len(p.Computed) != len(p.History)+1 || len(p.HistoryDigests) != len(p.History) {
		return apiResignPlan{}, fmt.Errorf("resign: the console's plan is malformed")
	}
	return p, nil
}

// resignSign sends back the digests the operator confirmed; the console
// signs them only if a plan made now is exactly that plan.
func (s *apiSession) resignSign(ctx context.Context, a apiAcct, app, channel, digest string, hd []string) error {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/channels/resign"),
		map[string]any{"channel": channel, "digest": digest, "history_digests": hd})
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	return apiErrorFromBody(status, body)
}

type apiDigestAccount struct {
	Account string `json:"account"`
	On      bool   `json:"on"`
	Since   string `json:"since"`
	Error   string `json:"error"`
}
type apiDigestChannel struct {
	Account   string `json:"account"`
	App       string `json:"app"`
	Channel   string `json:"channel"`
	Version   string `json:"version"`
	Straggler bool   `json:"straggler"`
}
type apiPointerDigests struct {
	Accounts []apiDigestAccount `json:"accounts"`
	Channels []apiDigestChannel `json:"channels"`
}

// pointerDigests reads the pointer-digest report (verb ""), or turns the
// marker on or off for the named accounts (every account when none) and
// reads the report back.
func (s *apiSession) pointerDigests(ctx context.Context, verb string, accounts []string) (apiPointerDigests, error) {
	var status int
	var body []byte
	var err error
	if verb == "" {
		status, body, err = s.getJSON(ctx, "/api/cli/system/pointer-digests")
	} else {
		status, body, err = s.postJSON(ctx, "/api/cli/system/pointer-digests", map[string]any{"on": verb == "on", "accounts": accounts})
	}
	if err != nil {
		return apiPointerDigests{}, err
	}
	if status != http.StatusOK {
		return apiPointerDigests{}, apiErrorFromBody(status, body)
	}
	var rep apiPointerDigests
	if err := json.Unmarshal(body, &rep); err != nil {
		return apiPointerDigests{}, fmt.Errorf("pointer digests: unreadable response: %w", err)
	}
	return rep, nil
}

// --- version target, tags, releases (release versioning spec, 2026-08-08)
//
// The four read/write doors internal/console/apiversion.go opens, in the
// same shape as channels/promote above: decode only the fields the CLI
// prints, and let apiErrorFromBody speak for every non-2xx — the console's
// own refusals ("already released as tag 0.5.0", "want MAJOR.MINOR.PATCH")
// are better sentences than anything this side could re-derive.

// apiVersionTarget is GET .../version-target's shape. An UNSET target is
// Target == "" and a 200, not a 404: unset is a state, exactly as
// release.GetTarget's own contract has it, and this client keeps that shape
// rather than inventing a sentinel error for it.
type apiVersionTarget struct {
	Target string `json:"target"`
	SetBy  string `json:"set_by"`
	SetAt  string `json:"set_at"`
}

func (s *apiSession) versionTarget(ctx context.Context, a apiAcct, app string) (apiVersionTarget, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/version-target"))
	if err != nil {
		return apiVersionTarget{}, err
	}
	if status != http.StatusOK {
		return apiVersionTarget{}, apiErrorFromBody(status, body)
	}
	var out apiVersionTarget
	if err := json.Unmarshal(body, &out); err != nil {
		return apiVersionTarget{}, fmt.Errorf("version target: unreadable response: %w", err)
	}
	return out, nil
}

// setVersionTarget writes the target and returns what the console stored —
// its echo, not the argument sent, so a server that normalised the string is
// the one the operator is shown.
func (s *apiSession) setVersionTarget(ctx context.Context, a apiAcct, app, target string) (string, error) {
	in := struct {
		Target string `json:"target"`
	}{target}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/version-target"), in)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", apiErrorFromBody(status, body)
	}
	var out struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("version target: unreadable response: %w", err)
	}
	return out.Target, nil
}

// apiTag is one row of GET .../tags. Release is the ITERATION the tag was cut
// from ("0.5.0-3"), Version the name it earned ("0.5.0") — the direction
// matters, because every join in this file goes release -> tag.
type apiTag struct {
	Version  string `json:"version"`
	Release  string `json:"release"`
	TaggedAt string `json:"tagged_at"`
	Actor    string `json:"actor"`
}

func (s *apiSession) tags(ctx context.Context, a apiAcct, app string) ([]apiTag, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/tags"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Tags []apiTag `json:"tags"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("tags: unreadable response: %w", err)
	}
	return res.Tags, nil
}

// apiRelease is one row of GET .../releases: what `carlos releases` prints,
// already joined against the tags server-side (handleAPIReleasesList), so
// this client never issues a second call to fill the TAG column.
type apiRelease struct {
	Version string `json:"version"`
	Kind    string `json:"kind"`
	BuiltAt string `json:"built_at"`
	Label   string `json:"label"`
	Tag     string `json:"tag"`
}

func (s *apiSession) releases(ctx context.Context, a apiAcct, app string) ([]apiRelease, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/releases"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Releases []apiRelease `json:"releases"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("releases: unreadable response: %w", err)
	}
	return res.Releases, nil
}

// apiTrashResult is handleAPITrashApp's success shape: the confirmed cooloff
// deadline. The SERVER computes it (it re-reads the marker's own DeletedAt
// after writing — TrashApp is create-only, so an app already in the trash
// keeps its ORIGINAL clock), so this client prints exactly what the server
// confirmed rather than a locally-guessed window.
type apiTrashResult struct {
	RestorableUntil string
}

// apiRestoreResult is handleAPIRestoreApp's success shape: the server's own
// reminder that restoring resurrects no routes (spec §3), carried verbatim
// so the signed-in and headless paths do not drift apart on wording by
// accident — one is the console's copy, the other this binary's own.
type apiRestoreResult struct {
	Note string
}

// trashApp asks the console to move app to the Trash (carlos apps delete,
// signed-in mode). Mirrors promote/rollback's shape exactly: postJSON, a 200
// decodes, anything else is apiErrorFromBody's job — trash's 409 (production
// on or unreadable) and 502 (trash window unconfirmed; retrying is safe,
// since TrashApp is create-only and idempotent) both carry a real
// {"error": ...} body, so the json-first decode surfaces them verbatim.
func (s *apiSession) trashApp(ctx context.Context, a apiAcct, app string) (apiTrashResult, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/delete"), struct{}{})
	if err != nil {
		return apiTrashResult{}, err
	}
	if status != http.StatusOK {
		return apiTrashResult{}, apiErrorFromBody(status, body)
	}
	var res struct {
		RestorableUntil string `json:"restorable_until"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiTrashResult{}, fmt.Errorf("apps delete: unreadable response: %w", err)
	}
	return apiTrashResult{RestorableUntil: res.RestorableUntil}, nil
}

// restoreApp asks the console to restore app from the Trash (carlos apps
// restore, signed-in mode). It resolves through apiTrashedApp server-side, so
// an app that is not (or no longer) in the trash gets the same
// byte-identical 404 apiAccountApp's gate answers for an unknown account or
// app — notFoundErr's generic membership text. That 404 is ALSO what a
// headlessly-trashed app produces while this console's own row has not yet
// materialized from the bucket (the KNOWN WINDOW the brief calls out), so
// this is the one call in this file that widens a 404 rather than passing
// notFoundErr through unchanged — naming the headless retry as a second way
// through, not just "try again".
func (s *apiSession) restoreApp(ctx context.Context, a apiAcct, app string) (apiRestoreResult, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/restore"), struct{}{})
	if err != nil {
		return apiRestoreResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return apiRestoreResult{}, fmt.Errorf("%w — if %s was trashed headlessly (bucket-direct, no console), "+
				"this console's own record of it may not have caught up yet; try again shortly, or restore it "+
				"headlessly instead (CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR and --account-id)", notFoundErr(), app)
		}
		return apiRestoreResult{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiRestoreResult{}, fmt.Errorf("apps restore: unreadable response: %w", err)
	}
	return apiRestoreResult{Note: res.Note}, nil
}

// ---- temporary apps (temporary static sites spec §3, §7) --------------------

// apiCreateTemporaryResult is handleAPICreateTemporaryApp's success shape,
// with expires_at parsed. It is only returned once the expiry is confirmed.
type apiCreateTemporaryResult struct {
	Account   string
	App       string
	URL       string
	ExpiresAt time.Time

	// Region is the region echo /new-temporary shares with /new, in /new's
	// own shape so printAppRegion reads it unchanged.
	Region apiCreateAppResult
}

// apiAppLife is one row of GET /api/cli/apps/{account}/list.
type apiAppLife struct {
	App        string     `json:"app"`
	DeletedAt  *time.Time `json:"deleted_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	PurgeAfter *time.Time `json:"purge_after"`
	// Region and RegionName are the app's stored region (or fleet) and its
	// label (region labels spec §4). RegionName is nil from an older
	// console, which sends neither; "" means the console could not read
	// the placement.
	Region     string  `json:"region"`
	RegionName *string `json:"region_name"`
}

var (
	errTemporaryUnavailable  = errors.New("this console does not offer temporary apps, or the account was not found (it answered 404). Nothing was created") // C11.16
	errTemporaryNameTaken    = errors.New("that name is taken")                                                                                              // C11.17 (sentinel only — see sentinelError)
	errTemporaryNotConfirmed = errors.New("the console did not confirm an expiry")                                                                           // sentinel only — see sentinelError
	errListUnavailable       = errors.New("this console does not offer carlos apps list yet (it answered 404). The console needs upgrading first")           // C11.18
)

// sentinelError pairs a message meant for a person with a sentinel meant for
// errors.Is: Error() returns ONLY msg, so a sentinel's own generic text
// (errTemporaryNameTaken's "that name is taken", errTemporaryNotConfirmed's
// "the console did not confirm an expiry") never leaks into what actually
// gets printed by being appended after an approved string or the console's
// own 409 reason (review round 1, finding 3). errors.Is still works: it
// unwraps to the sentinel and compares that.
type sentinelError struct {
	msg      string
	sentinel error
}

func (e *sentinelError) Error() string { return e.msg }
func (e *sentinelError) Unwrap() error { return e.sentinel }

// createTemporaryApp is POST /new-temporary. A 404 is an older console (or a
// switched-off one, or a wrong account) and nothing was created: the caller
// stops there (spec §3, astra 2.7). A 409 with code name_taken is
// errTemporaryNameTaken, which a generated name retries; what gets PRINTED
// for it is the console's own reason (apiErrorFromBody), existing console
// copy already reviewed in Task 5 — "that name is reserved", "a route in
// this account already serves …", and so on all say more than a flat "that
// name is taken" would (review round 1, finding 4). A 200 without a usable
// expires_at is a console that did not make the app temporary, and the
// caller must not ship.
//
// region and timezone are /new's optional fields, sent the same way.
func (s *apiSession) createTemporaryApp(ctx context.Context, a apiAcct, app string, ttl time.Duration, region, timezone string) (apiCreateTemporaryResult, error) {
	in := struct {
		Name       string `json:"name"`
		TTLSeconds int64  `json:"ttl_seconds"`
		Region     string `json:"region,omitempty"`
		Timezone   string `json:"timezone,omitempty"`
	}{app, int64(ttl / time.Second), region, timezone}
	status, body, err := s.postJSON(ctx, apiPath(a, "new-temporary", ""), in)
	if err != nil {
		return apiCreateTemporaryResult{}, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return apiCreateTemporaryResult{}, errTemporaryUnavailable
	case http.StatusConflict:
		var e struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &e) == nil && e.Code == "name_taken" {
			return apiCreateTemporaryResult{}, &sentinelError{msg: apiErrorFromBody(status, body).Error(), sentinel: errTemporaryNameTaken}
		}
		return apiCreateTemporaryResult{}, apiErrorFromBody(status, body)
	default:
		return apiCreateTemporaryResult{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Account   string `json:"account"`
		App       string `json:"app"`
		URL       string `json:"url"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiCreateTemporaryResult{}, fmt.Errorf("deploy: unreadable response from the console: %w", err)
	}
	var reg apiCreateAppResult
	_ = json.Unmarshal(body, &reg) // the same body; it just parsed
	if res.App == "" {
		res.App = app
	}
	exp, perr := time.Parse(time.RFC3339, res.ExpiresAt)
	if perr != nil || exp.Unix() <= 0 {
		return apiCreateTemporaryResult{App: res.App}, &sentinelError{
			msg: fmt.Sprintf("the console created %s but did not confirm it is temporary, so nothing was shipped. "+
				"If you do not want it, delete it with: carlos apps delete %s", res.App, res.App), // C11.19
			sentinel: errTemporaryNotConfirmed,
		}
	}
	return apiCreateTemporaryResult{Account: res.Account, App: res.App, URL: res.URL, ExpiresAt: exp, Region: reg}, nil
}

// appTTL is POST {app}/ttl: the new expiry, as the console set it.
func (s *apiSession) appTTL(ctx context.Context, a apiAcct, app string, ttl time.Duration) (time.Time, error) {
	in := struct {
		TTLSeconds int64 `json:"ttl_seconds"`
	}{int64(ttl / time.Second)}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/ttl"), in)
	if err != nil {
		return time.Time{}, err
	}
	if status != http.StatusOK {
		return time.Time{}, apiErrorFromBody(status, body)
	}
	var res struct {
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return time.Time{}, fmt.Errorf("apps ttl: unreadable response: %w", err)
	}
	return time.Parse(time.RFC3339, res.ExpiresAt)
}

// appKeep is POST {app}/keep.
func (s *apiSession) appKeep(ctx context.Context, a apiAcct, app string) error {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/keep"), struct{}{})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// appList is GET /api/cli/apps/{account}/list.
func (s *apiSession) appList(ctx context.Context, a apiAcct) ([]apiAppLife, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, "list", ""))
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, errListUnavailable
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var out []apiAppLife
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("apps list: unreadable response: %w", err)
	}
	return out, nil
}

// ---- object storage (issue #55) ---------------------------------------------
//
// apiStoreReply mirrors (*console.Server).storeReply's JSON exactly
// (internal/console/apistore.go): app, this DEPLOYMENT's backend (""
// unconfigured), the three record blocks (declared/grant/provisioned,
// null-or-present — a client reads them rather than testing for absence),
// the env names this store delivers, whether a rotation is only half
// finished, and which delivered variables have not reached the app's config
// yet.
//
// The three block types are redeclared here rather than imported from
// internal/objstore: this package (main, the CLI binary) does not otherwise
// import that package, and pulling it in for three struct shapes this client
// only ever decodes (never constructs server-side logic from) would be
// coupling this binary to the console's storage internals for no reason a
// wire client has. Field names and JSON tags are kept byte-for-byte
// identical to objstore.Declared/GrantBlock/Provisioned so a decode here can
// never silently drop a field the server sends.
type apiStoreDeclared struct {
	EnvPrefix string    `json:"env_prefix"`
	At        time.Time `json:"at"`
	By        string    `json:"by"`
}

type apiStoreGrantBlock struct {
	Backend string    `json:"backend"`
	Bucket  string    `json:"bucket,omitempty"` // the resolved bucket (minted or adopted; the record does not distinguish)
	At      time.Time `json:"at"`
	By      string    `json:"by"`
	Source  string    `json:"source"`
}

type apiStoreProvisioned struct {
	Bucket    string    `json:"bucket"`
	Region    string    `json:"region"`
	Endpoint  string    `json:"endpoint,omitempty"`
	IAMUser   string    `json:"iam_user"`
	UserARN   string    `json:"user_arn"`
	KeyID     string    `json:"key_id"`
	PrevKeyID string    `json:"prev_key_id,omitempty"`
	At        time.Time `json:"at"`
}

type apiStoreReply struct {
	App string `json:"app"`
	// Environment is the config environment this store belongs to, "" for the
	// app's own. Always sent by a console that knows about environment
	// stores; absent from an older one's reply, which decodes as "" — the
	// only store such a console has.
	Environment string `json:"environment"`
	// Environments names every environment this app has a store for, and is
	// sent ONLY on a reply about the app's own store. A reply aimed at one
	// environment answers about that environment and lists nothing.
	Environments  []string             `json:"environments,omitempty"`
	Backend       string               `json:"backend"`
	Declared      *apiStoreDeclared    `json:"declared"`
	Grant         *apiStoreGrantBlock  `json:"grant"`
	Provisioned   *apiStoreProvisioned `json:"provisioned"`
	EnvNames      []string             `json:"env_names"`
	PendingFinish bool                 `json:"pending_finish"`
	MissingVars   []string             `json:"missing_vars"`
	// Scanning is nil on every store that never opted in — which is all of
	// them by default — so an older console that does not send it renders
	// exactly as it always did.
	Scanning    *apiScanBlock         `json:"scanning,omitempty"`
	Entitlement *objstore.Entitlement `json:"entitlement"`
	// SelfServe says the account's plan lets `carlos store create`
	// provision the store with no operator approval (#1076). An older
	// console never sends it, which reads as false: the approval alone.
	SelfServe bool `json:"self_serve,omitempty"`
	// Size is the bucket's size from the console's daily storage sweep, nil
	// before a sweep has measured it (and from an older console).
	Size *apiStoreSize `json:"size"`
}

// apiStoreSize mirrors the console's storeSizeReply (internal/console/apistore.go).
type apiStoreSize struct {
	AsOf        string `json:"as_of"`
	StoreBytes  int64  `json:"store_bytes"`
	Unswept     bool   `json:"unswept,omitempty"`
	BucketBytes int64  `json:"bucket_bytes"`
}

const storeProvisionHTTPTimeout = 75 * time.Second

type apiStoreAccountReply struct {
	Account     string                `json:"account"`
	Entitlement *objstore.Entitlement `json:"entitlement"`
}

type apiStoreApprovalsReply struct {
	Applications []*objstore.Entitlement `json:"applications"`
}

func decodeStoreAccountReply(action string, status int, body []byte, err error) (apiStoreAccountReply, error) {
	if err != nil {
		return apiStoreAccountReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreAccountReply{}, storeOperatorError(status, body)
	}
	var out apiStoreAccountReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreAccountReply{}, fmt.Errorf("store %s: unreadable response: %w", action, err)
	}
	return out, nil
}

// ---- deployment-wide system settings (system.go) ----------------------

// apiSystemAntivirusReply reports WIRING and POLICY as separate fields on
// purpose: an engine can be wired with scanning off, and scanning can be on
// with the engine unreachable, and an operator debugging "nothing is scanning"
// needs to know which half is missing.
type apiSystemAntivirusReply struct {
	Wired             bool   `json:"wired"`
	Enabled           bool   `json:"enabled"`
	QueueAppsWithWork int    `json:"queue_apps_with_work"`
	Engine            string `json:"engine,omitempty"` // the engine the RECORD names
	At                string `json:"at,omitempty"`
	By                string `json:"by,omitempty"`
	// EngineWired is what the wired engine calls itself, which can differ from
	// the record's name — that difference is engine drift, and it is why the
	// two are separate fields rather than one.
	EngineWired            string `json:"engine_wired,omitempty"`
	EngineError            string `json:"engine_error,omitempty"`
	RecordError            string `json:"record_error,omitempty"`
	Signature              string `json:"signature,omitempty"`
	MaxSignatureAgeSeconds int64  `json:"max_signature_age_seconds,omitempty"`
}

func (s *apiSession) systemAntivirusStatus(ctx context.Context) (apiSystemAntivirusReply, error) {
	status, body, err := s.getJSON(ctx, "/api/cli/system/antivirus")
	if err != nil {
		return apiSystemAntivirusReply{}, err
	}
	if status != http.StatusOK {
		return apiSystemAntivirusReply{}, apiErrorFromBody(status, body)
	}
	var out apiSystemAntivirusReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSystemAntivirusReply{}, fmt.Errorf("system antivirus status: unreadable response: %w", err)
	}
	return out, nil
}

type systemPDFStatus struct {
	Configured  bool   `json:"configured"`
	Addr        string `json:"addr"`
	Healthy     bool   `json:"healthy"`
	Version     string `json:"version"`
	Error       string `json:"error"`
	Rendered24h int64  `json:"rendered_24h"`
	Refused24h  int64  `json:"refused_24h"`
	Failed24h   int64  `json:"failed_24h"`
}

func (a *apiSession) systemPDFStatus(ctx context.Context) (systemPDFStatus, error) {
	status, body, err := a.getJSON(ctx, "/api/cli/system/pdf")
	if err != nil {
		return systemPDFStatus{}, err
	}
	if status != http.StatusOK {
		return systemPDFStatus{}, apiErrorFromBody(status, body)
	}
	var out systemPDFStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return systemPDFStatus{}, err
	}
	return out, nil
}

func storeOperatorError(status int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	if status == http.StatusNotFound {
		return errors.New("not found: check the account sqid and that your login has object storage operator access")
	}
	return fmt.Errorf("unexpected response (status %d)", status)
}

func (s *apiSession) storeApply(ctx context.Context, a apiAcct, note string) (apiStoreAccountReply, error) {
	status, body, err := s.postJSON(ctx, apiAccountStorePath(a, "apply"), struct {
		Note string `json:"note,omitempty"`
	}{note})
	if err != nil {
		return apiStoreAccountReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreAccountReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreAccountReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreAccountReply{}, fmt.Errorf("store apply: unreadable response: %w", err)
	}
	return out, nil
}

// systemAntivirusSet sends enabled explicitly — never omitted. The door
// refuses a body that says neither, because there is no safe default for a
// switch that decides whether tenant bytes get read.
func (s *apiSession) systemAntivirusSet(ctx context.Context, on bool) (apiSystemAntivirusReply, error) {
	in := struct {
		Enabled bool `json:"enabled"`
	}{on}
	status, body, err := s.postJSON(ctx, "/api/cli/system/antivirus", in)
	if err != nil {
		return apiSystemAntivirusReply{}, err
	}
	if status != http.StatusOK {
		return apiSystemAntivirusReply{}, apiErrorFromBody(status, body)
	}
	var out apiSystemAntivirusReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSystemAntivirusReply{}, fmt.Errorf("system antivirus: unreadable response: %w", err)
	}
	return out, nil
}

func (s *apiSession) storeApprove(ctx context.Context, account string) (apiStoreAccountReply, error) {
	status, body, err := s.postJSON(ctx, "/api/cli/accounts/"+url.PathEscape(account)+"/store/approve", struct{}{})
	return decodeStoreAccountReply("approve", status, body, err)
}

func (s *apiSession) storeDecline(ctx context.Context, account, reason string) (apiStoreAccountReply, error) {
	status, body, err := s.postJSON(ctx, "/api/cli/accounts/"+url.PathEscape(account)+"/store/decline", struct {
		Reason string `json:"reason"`
	}{reason})
	return decodeStoreAccountReply("decline", status, body, err)
}

func (s *apiSession) storeApprovals(ctx context.Context) (apiStoreApprovalsReply, error) {
	status, body, err := s.getJSON(ctx, "/api/cli/store/approvals")
	if err != nil {
		return apiStoreApprovalsReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreApprovalsReply{}, storeOperatorError(status, body)
	}
	var out apiStoreApprovalsReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreApprovalsReply{}, fmt.Errorf("store approvals: unreadable response: %w", err)
	}
	return out, nil
}

type apiWebhookRotateReply struct {
	Rotated   int `json:"rotated"`
	Remaining int `json:"remaining"`
}

func (s *apiSession) systemWebhookRotate(ctx context.Context) (apiWebhookRotateReply, error) {
	status, body, err := s.postJSON(ctx, "/api/cli/system/antivirus/rotate-webhook-key", struct{}{})
	if err != nil {
		return apiWebhookRotateReply{}, err
	}
	if status != http.StatusOK {
		return apiWebhookRotateReply{}, apiErrorFromBody(status, body)
	}
	var out apiWebhookRotateReply
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("rotate webhook key: unreadable response: %w", err)
	}
	return out, nil
}

// ---- store scanning (scan.go) ----------------------------------------

// The scan reply's blocks, mirrored here rather than imported from
// internal/objstore, the way apiStoreProvisioned mirrors its own: this binary
// decodes what the console sent, and a shared struct would make a server-side
// field rename a client compile error instead of a wire question.

type apiScanRequested struct {
	At        time.Time `json:"at"`
	By        string    `json:"by"`
	Encrypted bool      `json:"encrypted,omitempty"`
}

type apiScanEnabled struct {
	Engine string    `json:"engine"`
	At     time.Time `json:"at"`
	By     string    `json:"by"`
}

type apiScanEnforce struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type apiScanBlock struct {
	Requested *apiScanRequested `json:"requested,omitempty"`
	Enabled   *apiScanEnabled   `json:"enabled,omitempty"`
	Enforce   *apiScanEnforce   `json:"enforce,omitempty"`
}

// apiSweep is one reconciliation pass. Scanned and Unscanned are NOT
// complements — skipped, denied and failed objects were never judged — which
// is why the status line has to name two numbers.
type apiSweep struct {
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at"`
	Engine    string    `json:"engine"`
	Signature string    `json:"signature,omitempty"`
	Objects   int64     `json:"objects"`
	Scanned   int64     `json:"scanned"`
	Infected  int64     `json:"infected"`
	Skipped   int64     `json:"skipped"`
	Denied    int64     `json:"denied"`
	Failed    int64     `json:"failed"`
	Unscanned int64     `json:"unscanned"`
	// Fresh and Reused split Scanned by WHEN the verdict was reached. A clean
	// tag is kept while the object's bytes do not change, so a rollup can be
	// built almost entirely from old judgements against an older database.
	Fresh  int64  `json:"fresh"`
	Reused int64  `json:"reused"`
	Bytes  int64  `json:"bytes"`
	After  string `json:"after,omitempty"`
}

type apiScanCoverage struct {
	NotApplicable bool      `json:"not_applicable,omitempty"`
	Current       *apiSweep `json:"current,omitempty"`
	LastComplete  *apiSweep `json:"last_complete,omitempty"`
}

type apiScanReply struct {
	App                    string           `json:"app"`
	Backend                string           `json:"backend"`
	Engine                 string           `json:"engine"`
	EngineError            string           `json:"engine_error,omitempty"`
	Signature              string           `json:"signature,omitempty"`
	MaxSignatureAgeSeconds int64            `json:"max_signature_age_seconds"`
	Scanning               *apiScanBlock    `json:"scanning"`
	Coverage               *apiScanCoverage `json:"coverage"`
	QueueDepth             int              `json:"queue_depth"`
}

// scanCall is every scan door's round trip: they all answer the same shape, so
// there is one decoder and one place a reply could be misread.
func (s *apiSession) scanCall(ctx context.Context, verb, path string, in any) (apiScanReply, error) {
	var status int
	var body []byte
	var err error
	if in == nil {
		status, body, err = s.getJSON(ctx, path)
	} else {
		status, body, err = s.postJSON(ctx, path, in)
	}
	if err != nil {
		return apiScanReply{}, err
	}
	if status != http.StatusOK {
		return apiScanReply{}, apiErrorFromBody(status, body)
	}
	var out apiScanReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiScanReply{}, fmt.Errorf("%s: unreadable response: %w", verb, err)
	}
	return out, nil
}

// scanStatus reads what is claimed about this store's objects.
func (s *apiSession) scanStatus(ctx context.Context, a apiAcct, app string) (apiScanReply, error) {
	return s.scanCall(ctx, "store scan status", apiPath(a, app, "/store/scan"), nil)
}

// scanRequest records the member's request AND their attestation. encrypted is
// sent explicitly, never omitted: the server refuses a body without it,
// because there is no safe default for "can a scanner read these bytes".
func (s *apiSession) scanRequest(ctx context.Context, a apiAcct, app string, encrypted bool) (apiScanReply, error) {
	in := struct {
		Encrypted bool `json:"encrypted"`
	}{encrypted}
	return s.scanCall(ctx, "store scan request", apiPath(a, app, "/store/scan"), in)
}

func (s *apiSession) scanGrant(ctx context.Context, a apiAcct, app string) (apiScanReply, error) {
	return s.scanCall(ctx, "store scan grant", apiPath(a, app, "/store/scan/grant"), struct{}{})
}

func (s *apiSession) scanRevoke(ctx context.Context, a apiAcct, app string) (apiScanReply, error) {
	return s.scanCall(ctx, "store scan revoke", apiPath(a, app, "/store/scan/revoke"), struct{}{})
}

func (s *apiSession) scanSweep(ctx context.Context, a apiAcct, app string) (apiScanReply, error) {
	return s.scanCall(ctx, "store scan sweep", apiPath(a, app, "/store/scan/sweep"), struct{}{})
}

func (s *apiSession) scanEnforce(ctx context.Context, a apiAcct, app string, on bool) (apiScanReply, error) {
	in := struct {
		On bool `json:"on"`
	}{on}
	return s.scanCall(ctx, "store scan enforce", apiPath(a, app, "/store/scan/enforce"), in)
}

func (s *apiSession) scanRotateCallbackKey(ctx context.Context, a apiAcct, app string) (apiScanReply, error) {
	return s.scanCall(ctx, "store scan rotate-webhook-key", apiPath(a, app, "/store/scan/callback-key/rotate"), struct{}{})
}

// storeCreate asks the console to declare (or re-declare) a store for app,
// under envPrefix ("" takes the console's own default — objstore.
// DefaultEnvPrefix). Mirrors restart's shape (apimode.go:438): postJSON, a
// 200 decodes, anything else is apiErrorFromBody's job.
//
// The request omits env_prefix entirely (json:",omitempty") when envPrefix
// is "", so a bare `carlos store create --app x` sends the literal `{}` body
// handleAPIStoreCreate documents as its own default case — never a
// zero-length body, which that door's readJSON would refuse as malformed.
func (s *apiSession) storeCreate(ctx context.Context, a apiAcct, app, env, envPrefix string) (apiStoreReply, error) {
	in := struct {
		EnvPrefix string `json:"env_prefix,omitempty"`
	}{envPrefix}
	status, body, err := s.postJSON(ctx, apiPath(a, app, storeEnvTail("/store", env)), in)
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store create: unreadable response: %w", err)
	}
	return out, nil
}

// storeProvision runs the account-approved provisioning walk. The server may
// spend its full 60-second storeGrantTimeout on backend work, so this one JSON
// door gets a scoped client with a slightly longer deadline; mutating the
// session's ordinary 30-second client would silently widen every later call.
func (s *apiSession) storeProvision(ctx context.Context, a apiAcct, app, env string) (apiStoreReply, error) {
	clone := *s
	client := *s.c
	httpc := *s.c.httpc
	httpc.Timeout = storeProvisionHTTPTimeout
	client.httpc = &httpc
	clone.c = &client

	status, body, err := clone.postJSON(ctx, apiPath(a, app, storeEnvTail("/store/provision", env)), struct{}{})
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store create: unreadable provision response: %w", err)
	}
	return out, nil
}

// storeGet asks the console for app's store record (`carlos store status`).
// A 404 here is a real diagnosis, not the byte-identical membership 404
// apiAccountApp gives — handleAPIStoreGet answers it with an actual
// {"error": "no store is declared..."} body once membership is already
// proven, so apiErrorFromBody's json-first decode surfaces it verbatim like
// any other server diagnosis; no special case is needed here.
func (s *apiSession) storeGet(ctx context.Context, a apiAcct, app, env string) (apiStoreReply, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, storeEnvTail("/store", env)))
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store status: unreadable response: %w", err)
	}
	return out, nil
}

// storeGrant asks the console to provision app's declared store and deliver
// its credentials (`carlos store grant`) — the one call in this file that
// spends money in the deployment's own cloud account, gated server-side on
// CARLOS_STORE_OPERATORS (a 403 for anyone else, member or not, surfaced
// verbatim by apiErrorFromBody like every other server diagnosis here: this
// client never pattern-matches the message, only prints it).
//
// bucket == "" mints a fresh bucket; a non-empty bucket asks the walk to
// ADOPT that existing one instead. Same omitempty shape as storeCreate's
// prefix: a bare `--app x` with no `--bucket` sends `{}`.
func (s *apiSession) storeGrant(ctx context.Context, a apiAcct, app, env, bucket string) (apiStoreReply, error) {
	in := struct {
		Bucket string `json:"bucket,omitempty"`
	}{bucket}
	status, body, err := s.postJSON(ctx, apiPath(a, app, storeEnvTail("/store/grant", env)), in)
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store grant: unreadable response: %w", err)
	}
	return out, nil
}

// storeRotate asks the console to cycle app's store credential
// (`carlos store rotate`), or — with finish — to delete the previous key and
// close the two-key window a rotation leaves open
// (`carlos store rotate --finish`). Two different doors
// (POST .../store/rotate vs POST .../store/rotate/finish), chosen here
// rather than by a body field, matching the server's own route table
// (internal/console/authcli.go) and restart's "no body, the whole request is
// which door you POST to" shape (handleAPIStoreRotate's doc comment).
func (s *apiSession) storeRotate(ctx context.Context, a apiAcct, app, env string, finish bool) (apiStoreReply, error) {
	tail := "/store/rotate"
	if finish {
		tail = "/store/rotate/finish"
	}
	status, body, err := s.postJSON(ctx, apiPath(a, app, storeEnvTail(tail, env)), struct{}{})
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store rotate: unreadable response: %w", err)
	}
	return out, nil
}

// ---- the STUN/TURN relay (relay.go's member and operator verbs) -----------
//
// The reply shapes mirror internal/console/apirelay.go's JSON exactly, and
// they are redeclared here rather than imported for apiStoreReply's own
// reason: this binary decodes what the console sent, and sharing a struct
// would turn a server-side field rename into a client compile error instead
// of the wire question it actually is.
//
// NOTHING KEY-SHAPED CROSSES THESE. The only identity in the reply is the
// username suffix the console issued per region — account, app, incarnation
// and kid — which is the same public half the app's own CARLOS_RELAY carries
// and the thing a member matches a failing call against. The key exists only
// sealed in the app's config bundle, and this CLI never sees it.

type apiRelayRoute struct {
	Host     string `json:"host"`
	Shape    string `json:"shape"` // unit | socket-exec | tcp-exec-file | no-delivery | unknown
	Delivery string `json:"delivery"`
	AckedAt  string `json:"acked_at,omitempty"`
	Cutover  bool   `json:"cutover"`
	// ConfigAckAt and ConfigAckShape echo config sync's own per-route
	// acknowledgement (spec §5, internal/appconfig/configack.go) when one
	// names the identities currently issued — distinct from AckedAt/Cutover
	// above, which are a MEMBER's own `carlos relay adopted`. Neither this
	// CLI's printRelayStatus nor anything else here reads these fields
	// today: Delivery already carries the full sentence either state earns
	// (see internal/console/apirelay.go's relayMatchingAck); they exist so
	// a future consumer of the wire reply is not left inventing the ack's
	// own timestamp out of Delivery's prose.
	ConfigAckAt    string `json:"config_acked_at,omitempty"`
	ConfigAckShape string `json:"config_ack_shape,omitempty"`
}

type apiRelayRegion struct {
	Region       string   `json:"region"`
	Box          string   `json:"box"`
	HeartbeatAge string   `json:"heartbeat_age"`
	Current      bool     `json:"current"`
	LeaseLive    bool     `json:"lease_live"`
	Listeners    []string `json:"listeners"`
	Kids         []string `json:"kids"`
	// kid -> RFC3339 retire_at, for the loaded masters that carry one.
	Retiring map[string]string `json:"retiring,omitempty"`
	Stale    bool              `json:"stale"`
	// The relay's own last two errors: why it stopped reading. Printed on a
	// stale row, because the state without the reason is not actionable.
	MastersError   string `json:"masters_error,omitempty"`
	AuthorityError string `json:"authority_error,omitempty"`
}

type apiRelayReply struct {
	App            string            `json:"app"`
	Enabled        bool              `json:"enabled"`
	Incarnation    string            `json:"incarnation,omitempty"`
	Regions        []string          `json:"regions,omitempty"`
	Op             int64             `json:"op"`
	Phase          string            `json:"phase,omitempty"`
	Issued         map[string]string `json:"issued,omitempty"`
	Routes         []apiRelayRoute   `json:"routes,omitempty"`
	RegionStatus   []apiRelayRegion  `json:"region_status,omitempty"`
	DisablePending []string          `json:"disable_pending,omitempty"`
}

// apiRelayRotateReply is rotate's own answer: a region and a kid, not an
// app's record.
type apiRelayRotateReply struct {
	Region              string `json:"region"`
	Kid                 string `json:"kid"`
	Apps                int    `json:"apps"`
	RetireNoEarlierThan string `json:"retire_no_earlier_than"`
}

// relayCall is the four app-scoped verbs' one round trip — they all answer
// with the same record shape, so writing the decode four times would only
// create four places for it to drift. in == nil is the GET.
func (s *apiSession) relayCall(ctx context.Context, verb, path string, in any) (apiRelayReply, error) {
	var (
		status int
		body   []byte
		err    error
	)
	if in == nil {
		status, body, err = s.getJSON(ctx, path)
	} else {
		status, body, err = s.postJSON(ctx, path, in)
	}
	if err != nil {
		return apiRelayReply{}, err
	}
	if status != http.StatusOK {
		return apiRelayReply{}, apiErrorFromBody(status, body)
	}
	var out apiRelayReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiRelayReply{}, fmt.Errorf("%s: unreadable response: %w", verb, err)
	}
	return out, nil
}

// relayEnable turns the relay on for app, in regions or — with none named —
// every region the deployment arms, in the console's own order. The list is
// omitted entirely when empty, so a bare `carlos relay enable` sends the
// literal `{}` the door documents as its default rather than a null the
// server would have to guess at.
func (s *apiSession) relayEnable(ctx context.Context, a apiAcct, app string, regions []string) (apiRelayReply, error) {
	in := struct {
		Regions []string `json:"regions,omitempty"`
	}{regions}
	return s.relayCall(ctx, "relay enable", apiPath(a, app, "/relay"), in)
}

// relayGet is `carlos relay status`. Its 404 is a real diagnosis ("the relay
// has never been enabled..."), not the membership gate's byte-identical one,
// and apiErrorFromBody surfaces it verbatim like any other server sentence.
func (s *apiSession) relayGet(ctx context.Context, a apiAcct, app string) (apiRelayReply, error) {
	return s.relayCall(ctx, "relay status", apiPath(a, app, "/relay"), nil)
}

func (s *apiSession) relayDisable(ctx context.Context, a apiAcct, app string) (apiRelayReply, error) {
	return s.relayCall(ctx, "relay disable", apiPath(a, app, "/relay/disable"), struct{}{})
}

// relayAdopted tells the console that host — a TCP-address route this
// platform cannot restart — now runs the identities it last issued.
func (s *apiSession) relayAdopted(ctx context.Context, a apiAcct, app, host string) (apiRelayReply, error) {
	in := struct {
		Host string `json:"host"`
	}{host}
	return s.relayCall(ctx, "relay adopted", apiPath(a, app, "/relay/adopted"), in)
}

// relayRotate is the operator's verb, and the ONE call in this file with no
// account or app in its path: it moves a REGION's issuer pointer. The path is
// therefore a literal, not an apiPath — there is no account segment for
// apiPath to escape into it. A caller who is not on CARLOS_RELAY_OPERATORS
// meets the mux's own 404 rather than a 403, so this client cannot tell
// "not allowed" from "no such console door", and does not try to.
func (s *apiSession) relayRotate(ctx context.Context, region string) (apiRelayRotateReply, error) {
	in := struct {
		Region string `json:"region"`
	}{region}
	status, body, err := s.postJSON(ctx, "/api/cli/relay/rotate", in)
	if err != nil {
		return apiRelayRotateReply{}, err
	}
	if status != http.StatusOK {
		// A 404 with no JSON body is either gate: a console too old to have
		// this door, or apiRelayOperator refusing an address that is not on
		// CARLOS_RELAY_OPERATORS — deliberately indistinguishable on the
		// wire, so the message states both possibilities rather than
		// notFoundErr()'s advice to check --account and --app, two flags this
		// verb does not have. Saying both leaks nothing: a caller who is on
		// the list finds out by the call succeeding.
		if status == http.StatusNotFound && !hasJSONError(body) {
			return apiRelayRotateReply{}, errors.New(
				"no such door on this console, or your address is not on CARLOS_RELAY_OPERATORS")
		}
		return apiRelayRotateReply{}, apiErrorFromBody(status, body)
	}
	var out apiRelayRotateReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiRelayRotateReply{}, fmt.Errorf("relay rotate: unreadable response: %w", err)
	}
	return out, nil
}

// ledgerAppend asks the console to CAS-append one entry to name's chain,
// stamping writer from the caller's own authenticated identity server-side
// (never client-supplied — apiledger.go). A 503 here is contention (too many
// writers accruing the same chain at once, ledger.ErrBusy) — retry-worthy,
// which is exactly what apiErrorFromBody's json-first decode surfaces, since
// ledgerStoreError answers it with a real "{"error": "..."}" body, not a bare
// status.
func (s *apiSession) ledgerAppend(ctx context.Context, a apiAcct, app, name string, payload json.RawMessage) (ledger.Appended, error) {
	var out ledger.Appended
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/ledgers/"+url.PathEscape(name)+"/append"),
		map[string]json.RawMessage{"payload": payload})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, json.Unmarshal(body, &out)
}

// ledgerHead reads name's HEAD.json through the console. Its 404 is answered
// with a dedicated message rather than apiErrorFromBody's generic membership
// text: an unknown LEDGER under an app the caller does belong to is a
// different, much more common case ("nothing appended yet") than "check
// --account and --app", and deserves to say so.
func (s *apiSession) ledgerHead(ctx context.Context, a apiAcct, app, name string) (ledger.Head, error) {
	var out ledger.Head
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/ledgers/"+url.PathEscape(name)+"/head"))
	if err != nil {
		return out, err
	}
	if status == http.StatusNotFound {
		return out, fmt.Errorf("no %q ledger yet for this app", name)
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, json.Unmarshal(body, &out)
}

// ledgerList reads an app's ledger names and its publish manifest through
// the console. The raw body is handed back rather than a decoded struct:
// {"manifest": Manifest|null, "ledgers": [...]} is the caller's shape to
// interpret (a null manifest means "never published" — a caller-side zero
// value would erase that distinction), and the CLI print path decodes it
// itself right where it decides what to show a human.
func (s *apiSession) ledgerList(ctx context.Context, a apiAcct, app string) ([]byte, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/ledgers"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	return body, nil
}

// ledgerPublish adds (or, with public:false, removes) named ledgers from the
// set an app serves publicly. The console applies it as a read-modify-write
// on the stored manifest, so the request says what to CHANGE and only the
// response says what is public NOW — a set that may well name ledgers this
// call never mentioned. That resulting manifest is the return value: without
// it the CLI could only echo the caller's own argument back at them, which
// is exactly how someone comes to believe they unpublished a chain they
// didn't.
func (s *apiSession) ledgerPublish(ctx context.Context, a apiAcct, app string, m ledger.Manifest) (ledger.Manifest, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/ledgers/publish"), m)
	if err != nil {
		return ledger.Manifest{}, err
	}
	if status != http.StatusOK {
		return ledger.Manifest{}, apiErrorFromBody(status, body)
	}
	var out ledger.Manifest
	if err := json.Unmarshal(body, &out); err != nil {
		return ledger.Manifest{}, fmt.Errorf("ledger publish: unreadable response: %w", err)
	}
	return out, nil
}

// ledgerBlob posts raw bytes (not JSON) to the ledger's blobs door — a
// content-addressed, create-only upload (ledger.PutBlob; a re-post of the
// same bytes is a no-op, matching ship's artifact semantics). It follows
// getJSON's own request plumbing exactly — same base URL field, same bearer
// header (apimode.go:212-230) — but with http.MethodPost and a
// bytes.Reader body in place of GET/nil, since the wire body here is the
// blob's raw bytes, never JSON.
func (s *apiSession) ledgerBlob(ctx context.Context, a apiAcct, app, name string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.c.base+apiPath(a, app, "/ledgers/"+url.PathEscape(name)+"/blobs"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if merr := consoleMoved(s.c.base, res.StatusCode, res.Header.Get("Location")); merr != nil {
		return "", offerConsoleMoved(merr)
	}
	respBody, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", apiErrorFromBody(res.StatusCode, respBody)
	}
	var out struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", fmt.Errorf("ledger blob: unreadable response: %w", err)
	}
	return out.SHA256, nil
}

// putJSON is sendJSON pinned to PUT: the config door's write route is PUT
// (`PUT /api/cli/apps/{account}/{app}/config`, handleAPIConfigPut) — "here is
// the state this bundle should carry", not an append.
func (s *apiSession) putJSON(ctx context.Context, path string, in any) (int, []byte, error) {
	return s.sendJSON(ctx, http.MethodPut, path, in)
}

// patchJSON is sendJSON pinned to PATCH: the instance upstream-repoint door
// is PATCH (`PATCH /api/cli/apps/{account}/{app}/instances/{host}`,
// handleAPIInstanceUpdate) — "here is what changed about this record", not
// the whole state (PUT) or a new one (POST).
func (s *apiSession) patchJSON(ctx context.Context, path string, in any) (int, []byte, error) {
	return s.sendJSON(ctx, http.MethodPatch, path, in)
}

// apiConfigVar is one row of a config bundle read back through the console —
// GET /api/cli/apps/{account}/{app}/config's "vars" entries. Value is only
// ever populated for Kind=="env": a secret row's value is structurally
// absent on the wire (the console couldn't read it if it wanted to), so
// Value simply decodes to "" for those rows, same as an env var's own empty
// string would. Digest is appconfig.Digest of the stored var, so a script
// can tell whether a key moved without seeing a secret; "" from a console
// that predates #522.
type apiConfigVar struct {
	Key, Kind, Value, Digest string
}

// apiConfig is one bundle's config read back through the console, mirroring
// the GET door's response shape exactly. ExecDelivery and SecretsPubkey
// decode to "" when the wire response omits them — exec_delivery for a
// named-environment read (app-level only) or an unset default bundle;
// secrets_pubkey when the console has no CARLOS_SECRETS_PUBKEY of its own
// (see secretsPubKey's API-mode resolution order in appconfig_cli.go).
// Environments is always present (possibly empty).
type apiConfig struct {
	Bundle string
	// Version names the bundle's stored bytes ("none" when it has no
	// object), the value --if-version takes; "" from a console that
	// predates #522, which is also how configApply tells such a console
	// apart before trusting it with a precondition.
	Version       string
	ExecDelivery  string
	SecretsPubkey string
	// SecretsAccount is the account sqid secrets for this app are sealed
	// for; "" from a console that predates bound envelopes (see
	// handleAPIConfigGet).
	SecretsAccount string
	// SecretsKeylessFleet names the fleet the app is placed on when that
	// fleet has no secrets key, and the console therefore serves none; ""
	// otherwise, and from an older console.
	SecretsKeylessFleet string
	Environments        []string
	Vars                []apiConfigVar
}

// configGet reads one app's config bundle through the console — the default
// bundle when environment=="", the named environment's own bundle
// otherwise (matching loadBundle's own environment=="" convention in
// appconfig_cli.go). The query parameter is sent ONLY when environment is
// non-empty: the server's own zero value for "no ?environment=" is an
// absent parameter, not one carrying "".
func (s *apiSession) configGet(ctx context.Context, a apiAcct, app, environment string) (apiConfig, error) {
	path := apiPath(a, app, "/config")
	if environment != "" {
		path = withQuery(path, "environment", environment)
	}
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return apiConfig{}, err
	}
	if status != http.StatusOK {
		return apiConfig{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Bundle         string   `json:"bundle"`
		Version        string   `json:"version"`
		ExecDelivery   string   `json:"exec_delivery"`
		SecretsPubkey  string   `json:"secrets_pubkey"`
		SecretsAccount string   `json:"secrets_account"`
		KeylessFleet   string   `json:"secrets_keyless_fleet"`
		Environments   []string `json:"environments"`
		Vars           []struct {
			Key    string `json:"key"`
			Kind   string `json:"kind"`
			Value  string `json:"value"`
			Digest string `json:"digest"`
		} `json:"vars"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiConfig{}, fmt.Errorf("config: unreadable response: %w", err)
	}
	out := apiConfig{
		Bundle:              res.Bundle,
		Version:             res.Version,
		ExecDelivery:        res.ExecDelivery,
		SecretsPubkey:       res.SecretsPubkey,
		SecretsAccount:      res.SecretsAccount,
		SecretsKeylessFleet: res.KeylessFleet,
		Environments:        res.Environments,
		Vars:                make([]apiConfigVar, len(res.Vars)),
	}
	for i, v := range res.Vars {
		out.Vars[i] = apiConfigVar{Key: v.Key, Kind: v.Kind, Value: v.Value, Digest: v.Digest}
	}
	return out, nil
}

// withQuery appends one query parameter to an apiPath result. apiPath's own
// invariant ("no tail carries a query string") still holds, but apiPath
// itself may have added ?exact=sqid for an --account-id call, so the
// separator has to be picked rather than assumed.
func withQuery(path, key, value string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + key + "=" + url.QueryEscape(value)
}

// apiConfigApply is one config write through the console's config door,
// mirroring PUT /api/cli/apps/{account}/{app}/config's body exactly. Set's
// values marshal through appconfig.Var's OWN json tags
// (`{"kind","value","envelope","sealed_to"}`, the last three omitempty) — the wire
// shape the spec pins for both env and secret vars, so no separate wire
// struct is needed here. ExecDelivery is a pointer because "absent" (no
// change requested) and "" are different requests on the wire, but the CLI
// itself never sends "": SetExecDelivery("off") is always spelled "off",
// the wire vocabulary handleAPIConfigPut maps onto SetExecDelivery("") —
// see runEnvExecDelivery.
type apiConfigApply struct {
	Environment  string                   `json:"environment"`
	Set          map[string]appconfig.Var `json:"set,omitempty"`
	Unset        []string                 `json:"unset,omitempty"`
	ExecDelivery *string                  `json:"exec_delivery,omitempty"`
	Message      string                   `json:"message,omitempty"`
	// IfVersion makes the set/unset write conditional on the bundle being
	// at this version (#522 §4.5): "none" for "only if it does not exist
	// yet", "" for no precondition. Last, and omitempty, so every request
	// without one is byte for byte what it was.
	IfVersion string `json:"if_version,omitempty"`
}

// configApply sends one PUT to the console's config door — a set, an unset,
// and an exec-delivery change all in one CAS write server-side
// (appconfig.Apply / ApplyEnvironment carry both halves of a mixed
// set+unset in one call; see internal/appconfig/generation.go). removed is
// the server's count of unsets ACTUALLY present, never the argument count —
// the same rule unsetVars already follows for direct mode (a count of
// arguments reads as success for a typo'd key).
//
// With IfVersion set it first reads the bundle: a console that predates
// #522 ignores a body field it does not know, so the precondition would be
// dropped and the write made unconditionally. Such a console sends no
// version on its GET, and is refused here before anything is written.
func (s *apiSession) configApply(ctx context.Context, a apiAcct, app string, req apiConfigApply) (apiConfigApplyResult, error) {
	if req.IfVersion != "" {
		cfg, err := s.configGet(ctx, a, app, req.Environment)
		if err != nil {
			return apiConfigApplyResult{}, err
		}
		if cfg.Version == "" {
			return apiConfigApplyResult{}, errors.New(ifVersionCopyOldConsole)
		}
	}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/config"), req)
	if err != nil {
		return apiConfigApplyResult{}, err
	}
	if status == http.StatusPreconditionFailed {
		return apiConfigApplyResult{}, versionMismatchFromBody(status, body)
	}
	if status != http.StatusOK {
		return apiConfigApplyResult{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Result  string            `json:"result"`
		Removed int               `json:"removed"`
		Restart *apiConfigRestart `json:"restart"`
		Receipt *apiConfigReceipt `json:"receipt"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiConfigApplyResult{}, fmt.Errorf("config: unreadable response: %w", err)
	}
	return apiConfigApplyResult{Removed: res.Removed, Restart: res.Restart, Receipt: res.Receipt}, nil
}

// ifVersionCopyOldConsole refuses --if-version against a console that
// cannot check it.
const ifVersionCopyOldConsole = "this console cannot check --if-version yet, so nothing was written. run the command without --if-version, or wait for the console to be updated"

// apiVersionMismatch is a conditional write the console refused with 412:
// the bundle was not at the version sent, and nothing was written. It is a
// type of its own so the verbs can exit with exitVersionMismatch, which a
// script tells apart from every other failure. Version is the version the
// console read after refusing, "" when it could not read one.
type apiVersionMismatch struct {
	Message, Version string
}

func (e *apiVersionMismatch) Error() string {
	if e.Version == "" {
		return e.Message
	}
	return e.Message + "\ncurrent version: " + e.Version
}

// versionMismatchFromBody decodes the 412 body {"error","version"}. A body
// without a message still means the same thing, so it gets the CLI's own.
func versionMismatchFromBody(status int, body []byte) error {
	var e struct {
		Error   string `json:"error"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error == "" {
		e.Error = fmt.Sprintf("the bundle is not at the version you sent, so nothing was written (status %d)", status)
	}
	return &apiVersionMismatch{Message: e.Error, Version: e.Version}
}

// apiConfigApplyResult is one config write's answer — a struct rather than
// a bare count for the reason apiPromoteResult is one: a second thing worth
// returning arrived, and growing a third return value would have meant
// touching every call site to ignore it.
type apiConfigApplyResult struct {
	// Removed is how many vars the unset half ACTUALLY removed, which is
	// not necessarily how many were asked for.
	Removed int
	// Restart is what the write landed on that will not read it, and it
	// has three states, all meaningful. NIL means the console never
	// mentioned it — a console older than this field, whose silence must
	// not be rendered as "nothing to restart", because it is not a claim
	// at all (the same precedent apiRetentionResult.Eligible sets for a
	// console that could not compute a number). Present with Known false
	// means the console looked and could not tell. Present with Known true
	// means these are the routes, and an empty Hosts there really does mean
	// none.
	Restart *apiConfigRestart
	// Receipt is what the set/unset write did to the bundle (#522 §4.6).
	// Nil from a console that predates receipts, and for an
	// exec_delivery-only write, which has none; either way the verbs print
	// nothing for it rather than a guess.
	Receipt *apiConfigReceipt
}

// apiConfigReceipt mirrors the console's receipt (internal/console
// apiconfig.go). Lists are sorted by the console; Unset is what was present
// and removed, UnsetAbsent what was asked for and not there, and Digests
// covers the keys just set so a caller can check what it sent.
type apiConfigReceipt struct {
	Bundle        string            `json:"bundle"`
	VersionBefore string            `json:"version_before"`
	VersionAfter  string            `json:"version_after"`
	Changed       bool              `json:"changed"`
	Set           []string          `json:"set"`
	Unset         []string          `json:"unset"`
	UnsetAbsent   []string          `json:"unset_absent"`
	Digests       map[string]string `json:"digests"`
	// Others is present for a write to a named environment that folds the
	// default bundle in: the default's version just before and just after.
	// They differ when somebody else wrote the default during this write,
	// and the pair is marked unavailable when the console could not read
	// the default on one side of it.
	Others map[string]apiConfigVersionPair `json:"others,omitempty"`
}

// apiConfigVersionPair is one of a receipt's others. Unavailable is set
// when the console could not read that layer on one side of the write or
// both; the half it did read is kept, the other is "".
type apiConfigVersionPair struct {
	Before      string `json:"before"`
	After       string `json:"after"`
	Unavailable bool   `json:"unavailable"`
}

// apiConfigEffective is GET .../config/effective?host=: what one route's
// stored config resolves to, layer by layer (#522 §4.4). The json tags are
// the wire's, so `carlos env effective --json` re-encodes the fields this
// CLI knows under the console's own names. A field a newer console adds is
// dropped, not passed through: the output is typed, by choice.
type apiConfigEffective struct {
	Host        string             `json:"host"`
	Environment string             `json:"environment"`
	Owned       bool               `json:"owned"`
	Layers      apiEffectiveLayers `json:"layers"`
	Vars        []apiEffectiveVar  `json:"vars"`
}

// apiEffectiveLayers: a layer that is no part of the route's merge is absent
// rather than empty (the default for an owned environment, the environment
// for a route bound to none), hence the pointers.
type apiEffectiveLayers struct {
	Default     *apiLayerVersion `json:"default,omitempty"`
	Environment *apiLayerVersion `json:"environment,omitempty"`
	Overlay     *apiLayerVersion `json:"overlay,omitempty"`
}

type apiLayerVersion struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version"`
}

// apiEffectiveVar is one key as the route gets it. Value is a pointer
// because an empty plain value and no value at all (a secret, or an
// overlay's plain var) are different answers.
type apiEffectiveVar struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"`
	Digest  string   `json:"digest"`
	From    string   `json:"from"`
	Value   *string  `json:"value,omitempty"`
	Shadows []string `json:"shadows"`
}

// configEffective reads one route's effective config. host must be a route
// of app; anything else is the gate's 404. That 404 is the same bytes an
// unknown account or app, a non-member and a console with no effective door
// at all get, so the message names --host and an older console as well as
// the membership riddle, as restart's 404 does.
func (s *apiSession) configEffective(ctx context.Context, a apiAcct, app, host string) (apiConfigEffective, error) {
	status, body, err := s.getJSON(ctx, withQuery(apiPath(a, app, "/config/effective"), "host", host))
	if err != nil {
		return apiConfigEffective{}, err
	}
	if status == http.StatusNotFound && !hasJSONError(body) {
		return apiConfigEffective{}, fmt.Errorf("%w. or %s is not one of this app's routes (check --host), or this console needs updating before carlos env effective can be used", notFoundErr(), host)
	}
	if status != http.StatusOK {
		return apiConfigEffective{}, apiErrorFromBody(status, body)
	}
	var out apiConfigEffective
	if err := json.Unmarshal(body, &out); err != nil {
		return apiConfigEffective{}, fmt.Errorf("config: unreadable response: %w", err)
	}
	// [] rather than null, so --json never prints a null where the console
	// meant "shadows nothing".
	if out.Vars == nil {
		out.Vars = []apiEffectiveVar{}
	}
	for i := range out.Vars {
		if out.Vars[i].Shadows == nil {
			out.Vars[i].Shadows = []string{}
		}
	}
	return out, nil
}

// apiConfigRestart mirrors the console's own restart notice across the wire
// (internal/console/apiconfig.go). Additive: an older console omits it
// entirely and a newer one may add fields this binary ignores.
type apiConfigRestart struct {
	Known      bool                   `json:"known"`
	Hosts      []apiConfigRestartHost `json:"hosts"`
	Unresolved []string               `json:"unresolved"`
	// Undelivered and Blocked are additive (spec §3.4): an older console
	// sends neither and this binary prints nothing for them.
	Undelivered []string               `json:"undelivered,omitempty"`
	Blocked     []apiConfigBlockedHost `json:"blocked,omitempty"`
	// Self, Yours, Starting and Unseen are the console's classifier
	// buckets, additive: an older console sends none of them, and this
	// binary then prints Hosts exactly as before. When any is present they
	// are printed instead of Hosts (Hosts ⊆ Yours).
	Self     []apiConfigReachHost `json:"self,omitempty"`
	Yours    []apiConfigReachHost `json:"yours,omitempty"`
	Starting []apiConfigReachHost `json:"starting,omitempty"`
	Unseen   []string             `json:"unseen,omitempty"`
	// UnresolvedRoutes is the classifier's whole Unresolved bucket,
	// additive: routes whose settings the console could not work out. When
	// present, a legacy Unresolved line for a host it names is not printed
	// again.
	UnresolvedRoutes []apiConfigReachHost `json:"unresolved_routes,omitempty"`
}

// apiConfigReachHost is one route in a bucket: How on Yours ("addr",
// "sidecar"), Why on Starting ("asleep", "not-running"). A value this
// binary does not know gets the bucket's general sentence.
type apiConfigReachHost struct {
	Host string `json:"host"`
	How  string `json:"how,omitempty"`
	Why  string `json:"why,omitempty"`
}

// apiConfigBlockedHost is a stamped route the root pass will refuse, with
// the door-side reason.
type apiConfigBlockedHost struct {
	Host   string `json:"host"`
	Reason string `json:"reason"`
}

// apiConfigRestartHost is one delivered-to route. Unit decides which remedy
// the renderer offers, so it is carried rather than derived: a plain
// TCP-addr route is one `carlos restart` cannot cycle at all.
type apiConfigRestartHost struct {
	Host string `json:"host"`
	Unit string `json:"unit"`
}

// configSync asks the console to touch app's generation object — the remote
// half of `carlos env sync` (appconfig.TouchGeneration is the direct-mode
// half; see runEnvSync in appconfig_cli.go). The response carries nothing
// this client needs beyond success/failure: {"result": "requested"} is the
// only body handleAPIConfigSync ever sends.
func (s *apiSession) configSync(ctx context.Context, a apiAcct, app string) error {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/config/sync"), struct{}{})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// ---- pipeline + pending (release pipelines v2, Task 10) -------------------

// apiPipelineChannel mirrors release.PipelineChannel/ChannelRules across the
// wire, but FLAT rather than nested — Passkey/PromoteApprovals/
// ChangeApprovals sit alongside Name/Bake here, one struct a `carlos
// pipeline` verb can build and mutate directly, rather than a Rules
// sub-struct every call site would have to reach through. MarshalJSON/
// UnmarshalJSON below fold that flat shape back onto the server's nested
// {"name","bake","rules":{"passkey","promote_approvals","change_approvals"}}
// wire shape (internal/release/pipeline.go) exactly, field for field and
// omitempty for omitempty — a template PUT (ruling: any template that sets a
// rule also sets change_approvals) depends on this producing exactly the
// same bytes handleAPIPipelinePut already accepts from the console's own
// settings form.
type apiPipelineChannel struct {
	Name             string
	Bake             string
	Passkey          bool
	PromoteApprovals int
	ChangeApprovals  int
}

func (c apiPipelineChannel) MarshalJSON() ([]byte, error) {
	type rules struct {
		Passkey          bool `json:"passkey,omitempty"`
		PromoteApprovals int  `json:"promote_approvals,omitempty"`
		ChangeApprovals  int  `json:"change_approvals,omitempty"`
	}
	type wire struct {
		Name  string `json:"name"`
		Bake  string `json:"bake,omitempty"`
		Rules *rules `json:"rules,omitempty"`
	}
	w := wire{Name: c.Name, Bake: c.Bake}
	if c.Passkey || c.PromoteApprovals != 0 || c.ChangeApprovals != 0 {
		w.Rules = &rules{Passkey: c.Passkey, PromoteApprovals: c.PromoteApprovals, ChangeApprovals: c.ChangeApprovals}
	}
	return json.Marshal(w)
}

func (c *apiPipelineChannel) UnmarshalJSON(b []byte) error {
	var w struct {
		Name  string `json:"name"`
		Bake  string `json:"bake"`
		Rules struct {
			Passkey          bool `json:"passkey"`
			PromoteApprovals int  `json:"promote_approvals"`
			ChangeApprovals  int  `json:"change_approvals"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	c.Name, c.Bake = w.Name, w.Bake
	c.Passkey, c.PromoteApprovals, c.ChangeApprovals = w.Rules.Passkey, w.Rules.PromoteApprovals, w.Rules.ChangeApprovals
	return nil
}

// apiPipeline is GET/PUT .../pipeline's whole-body shape: the ordered
// channel list, nothing else — Account/App/Actor/SetAt (release.Pipeline's
// own extra fields) are server bookkeeping this client has no use for and
// never sends back.
type apiPipeline struct {
	Channels []apiPipelineChannel `json:"channels"`
}

// pipelineGet reads an app's declared pipeline. A nil return (with a nil
// error) is spec §2's genuine "no pipeline.json" case — GET answers 200 with
// a null "pipeline" field for it (handleAPIPipelineGet) — never conflated
// with a read failure, which comes back as a non-nil error instead.
func (s *apiSession) pipelineGet(ctx context.Context, a apiAcct, app string) (*apiPipeline, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/pipeline"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Pipeline *apiPipeline `json:"pipeline"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("pipeline: unreadable response: %w", err)
	}
	return res.Pipeline, nil
}

// pipelinePut replaces an app's channel list. Three outcomes, and a
// `carlos pipeline` verb must tell them apart:
//
//   - 200: the edit landed. The returned *apiPipeline is the console's own
//     echo of what it stored (SetAt included server-side, though this
//     client only reads Channels back out of it).
//   - 202: the edit touched a channel the CURRENTLY STORED pipeline already
//     guards with change_approvals (guardedEdit, apipipeline.go) — it
//     becomes a proposal at zero confirmations rather than landing. Returned
//     as *apiProposedError, not folded into the generic error path, so the
//     caller can print the "proposed" line instead of failing outright.
//   - anything else: a genuine refusal — validation (422), a lost CAS race
//     (409), a passkey-only channel with no approvals to propose against
//     (403, via consoleRefusal), or a store failure (502).
func (s *apiSession) pipelinePut(ctx context.Context, a apiAcct, app string, channels []apiPipelineChannel) (*apiPipeline, error) {
	in := struct {
		Channels []apiPipelineChannel `json:"channels"`
	}{channels}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/pipeline"), in)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		var res struct {
			Pipeline apiPipeline `json:"pipeline"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			return nil, fmt.Errorf("pipeline: unreadable response: %w", err)
		}
		return &res.Pipeline, nil
	case http.StatusAccepted:
		return nil, proposedFromBody(body)
	}
	if refErr, ok := consoleRefusal(status, body); ok {
		return nil, refErr
	}
	return nil, apiErrorFromBody(status, body)
}

// apiPending is one row of `carlos pipeline`'s pending-changes list — the
// CLI's read-only window onto a quorum in progress, since the CLI itself can
// never confirm one (spec §4: confirmation is passkey-backed, browser-only).
type apiPending struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	Confirmed int    `json:"confirmed"`
	Needed    int    `json:"needed"`
}

// pendingList reads what an app is waiting on. Always read-only and
// Publish-reachable, like channels/releases (handleAPIPending's own doc
// comment) — a pending change names no secret.
func (s *apiSession) pendingList(ctx context.Context, a apiAcct, app string) ([]apiPending, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/pending"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Pending []apiPending `json:"pending"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("pending: unreadable response: %w", err)
	}
	return res.Pending, nil
}

// deleteJSON runs one DELETE and hands back the status and raw body without
// interpreting a non-200 as an error itself — getJSON's plumbing with the
// method swapped, for the instance-record retire door (issue #66), the one
// DELETE this client speaks.
func (s *apiSession) deleteJSON(ctx context.Context, path string, messages ...string) (int, []byte, error) {
	message := firstMutationMessage(messages)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.c.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	if message != "" {
		req.Header.Set("X-Carlos-Message", message)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	if merr := consoleMoved(s.c.base, res.StatusCode, res.Header.Get("Location")); merr != nil {
		return res.StatusCode, nil, offerConsoleMoved(merr)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	return res.StatusCode, body, nil
}

// apiInstanceManifest is the instances-manifest door's response — the
// manifest as the console now holds it, echoed so the CLI prints the domain
// the SERVER pinned (the account's platform subdomain), never one this side
// guessed.
type apiInstanceManifest struct {
	App     string   `json:"app"`
	Domain  string   `json:"domain"`
	Pool    string   `json:"pool"`
	Channel string   `json:"channel"`
	Regions []string `json:"regions"`
	Seed    []string `json:"seed"`
	// PrivateStorage is the app's standing policy that every instance it
	// creates gets a config environment of its own and an object store
	// bound to it (issue #412). Echoed by the door so `carlos instances
	// enable` can print the policy in force rather than the one just
	// asked for.
	PrivateStorage bool `json:"private_storage"`
}

// enableError carries the instances-manifest door's STATUS alongside its
// message. apiErrorFromBody collapses a refusal to its sentence, which is
// right for a message a member reads and wrong for a decision a caller has
// to make: the deploy mint must tell "this deployment has no platform host
// to give" from "your credential just lost authority", and reading English
// to do it is the mistake errAmbiguousChannel's comment records. Same shape
// as domainListError, for the same reason.
type enableError struct {
	status int
	msg    string
}

func (e *enableError) Error() string { return e.msg }

// enableUnavailable reports whether the deployment simply has no platform
// host for this app: no apps domain configured at all (503), or an
// instance domain an operator pinned elsewhere in store mode (409), which
// this door refuses to speak for. Both mean "ask the member for a hostname
// instead"; every other status is a real failure and must not be swallowed.
//
// The 409 is deliberately imprecise: the door also answers 409 for a lost
// CAS race ("instance settings changed while this request was in flight"),
// which is transient and would be better retried than fallen back from.
// Telling the two apart needs the message, and reading English to make a
// control-flow decision is the mistake this type exists to avoid — so both
// take the fallback, and the caller PRINTS the door's own sentence, which
// says "try again" in the transient case. A wrong branch here costs one
// re-run, never a wrong record.
func enableUnavailable(err error) bool {
	var ee *enableError
	return errors.As(err, &ee) &&
		(ee.status == http.StatusServiceUnavailable || ee.status == http.StatusConflict)
}

// instancesEnable asks the console to write (or update) the app's instances
// manifest under the account's own platform subdomain — the member-facing
// half of `carlos instances enable` (issue #66). channel and seed are
// pointers for the same reason apiConfigApply's ExecDelivery is: absent
// means "preserve what the manifest carries", and seed's explicit empty
// slice means "clear" — three requests the wire must keep apart.
func (s *apiSession) instancesEnable(ctx context.Context, a apiAcct, app string, channel *string, seed *[]string, privateStorage *bool) (apiInstanceManifest, error) {
	in := struct {
		Channel        *string   `json:"channel,omitempty"`
		Seed           *[]string `json:"seed,omitempty"`
		PrivateStorage *bool     `json:"private_storage,omitempty"`
	}{channel, seed, privateStorage}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/instances-manifest"), in)
	if err != nil {
		return apiInstanceManifest{}, err
	}
	if status != http.StatusOK {
		return apiInstanceManifest{}, &enableError{status: status, msg: apiErrorFromBody(status, body).Error()}
	}
	var out apiInstanceManifest
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceManifest{}, fmt.Errorf("instances enable: unreadable response: %w", err)
	}
	return out, nil
}

// apiInstanceRecord mirrors provision.Record's wire shape — redeclared here
// rather than imported because this client renders records, never writes
// them, and the fields it renders are the contract worth pinning.
type apiInstanceRecord struct {
	// Restore is true when the create door accepted the request as a restore
	// (#658); false from an older console that ignored the field.
	Restore bool   `json:"restore"`
	Host    string `json:"host"`
	// PublicHost is the host as the platform shows it: the name host
	// (<app>.<name>.<apps-domain>) where the account has a subdomain
	// (account subdomains spec §4.8). The console omits it when it would be
	// Host. Host stays the identity every match, door and probe uses;
	// PublicHost is only ever printed (shown).
	PublicHost string `json:"public_host,omitempty"`
	Slug       string `json:"slug"`
	Pool       string `json:"pool"`
	Region     string `json:"region"`
	Channel    string `json:"channel"`
	CreatedAt  string `json:"created_at"`
	CreatedBy  string `json:"created_by"`
	// Kind is the record's route class ("instance" | "service" | "static";
	// empty means instance — provision.Record's own contract). The wire has
	// carried it since the route-records design (the list embeds the whole
	// record); the client decodes it so deploy can tell a first-route
	// STATIC record (#82's attach writes one) from a real instance — a
	// static record is a static-deploy target, not an instance to adopt.
	Kind string `json:"kind"`
	// Runtime and Hibernate are the record's runtime ("" binary,
	// "rootfs-v1") and its hibernation, fixed when the create door minted
	// it (rootfs spec §5.0). Hibernate is nil on a binary record and from an
	// older console; the RUNTIME column and create's rootfs line read both
	// (instances_rootfs.go).
	Runtime   string `json:"runtime"`
	Hibernate *bool  `json:"hibernate"`
	// StagedVersion is the console's additive staged_version join (Task 8,
	// issue #78): whichever version a box's adopt pass last reported for
	// this host, via status/boxes/<label>.json. Fresh-ish for as long as
	// some box keeps reporting the host, but the console drops it from the
	// join the moment that box goes stale (status.BoxStale) rather than
	// going on serving a dark box's last-known version as if it were
	// current — so empty here means EITHER no box has ever reported this
	// host, or the one that did has gone silent. Always empty on a create
	// response, since no box has adopted the record before this call
	// returns it.
	StagedVersion string `json:"staged_version"`
	// Health is the console's best-effort read of the instance's live state
	// (Task 9) — "running", "serving", "setting-up", "asleep", "no-readings",
	// "not-responding", "failed", or empty when talking to a console that
	// predates the field. Always empty on a create response, same reason
	// StagedVersion is.
	Health string `json:"health"`
	// Upstreams is the console's per-upstream probe join (Task 8's
	// instanceListRecord.Upstreams, apiinstances.go) — what lets the LIST's
	// UPSTREAMS column say "2/3" without a box session. Nil for the
	// overwhelming majority of records (single upstream, never probed) and
	// always nil on a create or set-upstreams response: the join is a
	// list-only best-effort read of the fleet's own snapshots, not something
	// either write path computes.
	Upstreams []apiUpstreamState `json:"upstreams,omitempty"`
	// Steering is the record's DNS steering opt-in (multi-region-steering
	// plan, Task 3): "" (today's static per-host answer) or "latency". Empty
	// on a pre-steering console's response too — the field predates it, not
	// a proof steering is off.
	Steering string `json:"steering"`
	// Environment is the named config bundle this route binds to ("" = the
	// app's default bundle). The list door has always carried it — the row
	// embeds provision.Record — but nothing on this side decoded it until
	// the binding became something a member could set (2026-09-04), and a
	// column the CLI cannot read is a column the CLI cannot show is wrong.
	Environment string `json:"environment"`
	// Gated says whether the host has a password gate (spec
	// 2026-09-07-password-gate-design §5.4). The hash itself never leaves
	// the console. A POINTER because absent and false are different facts
	// here: nil means the console predates the field and has told us
	// nothing, while false is its word that the host is open. Decoding the
	// silence as "open" would have `carlos gate list` print a reassuring
	// OPEN for hosts it knows nothing about — the one wrong answer this
	// column can give, since the person reading it is checking whether
	// something private is exposed.
	Gated *bool `json:"gated"`
	// DBBytes is the instance's SQLite database size as its box last
	// measured it (instanceListRecord.DBBytes). nil when unknown, or from a
	// console that predates the field — the DB column prints a dash.
	DBBytes *int64 `json:"db_bytes,omitempty"`
	// PrivateStoreBucket is the bucket the CREATE door provisioned for this
	// instance under the app's private-storage policy (issue #412). Set on
	// exactly one response — the create that minted it — and empty
	// everywhere else, including on a list, because it is a fact about what
	// one request did rather than a column of the record. What names the
	// store afterwards is Environment, and `carlos store status` is what
	// reads it.
	PrivateStoreBucket string `json:"private_store_bucket"`
	// Seed is the record's seed (seeded-instances spec §3.2); nil on an
	// unseeded record and on an older console.
	Seed *apiSeed `json:"seed,omitempty"`
	// RegionName and RegionFrom say where the create put the record and how
	// that was chosen (nearest-region §9). Empty from a console that predates
	// them, and then the CLI prints today's line. RegionName is the label on
	// list and get (region labels spec §4), the full C23 place on create.
	RegionName string `json:"region_name,omitempty"`
	RegionFrom string `json:"region_from,omitempty"`
	// RegionLabel is a create's region label and MovePhrase a listed
	// record's move phrase (region labels spec §3.3, §4); "" from an older
	// console.
	RegionLabel string `json:"region_label,omitempty"`
	MovePhrase  string `json:"move_phrase,omitempty"`
	// Rollout is the instance's rollout state from its box (zero-downtime
	// spec §9.1; the console's rollout join). nil from an older console, and
	// for a host whose box reports none (CARLOS_SWAP off, or a dark box):
	// the deploy watch then watches the URL as it always did.
	Rollout *apiRollout `json:"rollout"`
	// Updates is the box's update report for the instance (the console's
	// update_report join); UpdatesSetting is the record's own "updates"
	// setting. The two keys differ because the list record already owns
	// "updates". SettingsDefault says the record and the app's policy ask
	// for today's behaviour, so a box that ignores settings is only worth a
	// word when something was asked for.
	Updates         *apiUpdatesJoin `json:"update_report"`
	UpdatesSetting  string          `json:"updates"`
	SettingsDefault bool            `json:"settings_default"`
	// Egress is the instance's egress read-back from its box (#328). The
	// console sends no conflicts on this member-visible list. nil from an
	// older console and for a host no fresh box reports: the EGRESS column
	// prints a dash.
	Egress *apiEgress `json:"egress,omitempty"`
	// ConfigRefusal is the box's config guard refusal of this host, and
	// RefusalsCapped says a box this instance is on refused more hosts than
	// it lists (the console's config_refusal and refusals_capped). Both are
	// absent from an older console and for an instance no box refuses.
	ConfigRefusal  *apiConfigRefusal `json:"config_refusal,omitempty"`
	RefusalsCapped bool              `json:"refusals_capped,omitempty"`
	// RouteHeld is the console's held-host sentence (FPR-C08): the record
	// is placed on a fleet and another route on the hub holds its host, so
	// requests do not reach the fleet. Absent from an older console and for
	// every other instance.
	RouteHeld string `json:"route_held,omitempty"`
	// DeployStatus is the console's one-line state of a replicated deploy
	// (release, then one box at a time). Absent from an older console and
	// for an instance without a copy assignment.
	DeployStatus string `json:"deploy_status,omitempty"`
	// DesiredCopies and Copies are the console's live view of an instance
	// with more than one copy (replicaViews): one entry per assigned box,
	// then one "missing" entry per slot no box holds. Absent from an older
	// console and for an instance with one copy. The record stays one host:
	// copies expand only when printed (instances_copies.go), so set and
	// delete still name the host.
	DesiredCopies int             `json:"desired_copies,omitempty"`
	Copies        []replicas.Copy `json:"copies,omitempty"`
}

// apiConfigRefusal mirrors the console's configRefusalView
// (internal/console/apiinstances.go).
type apiConfigRefusal struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// apiUpdatesJoin mirrors the console's updatesJoinView
// (internal/console/apiinstances.go).
type apiUpdatesJoin struct {
	Desired         string `json:"desired"`
	Reason          string `json:"reason"`
	Detail          string `json:"detail"`
	Major           *int   `json:"major"`
	Baking          string `json:"baking"`
	Pending         uint64 `json:"pending"`
	CompletedFailed bool   `json:"completed_failed"`
	Enforced        bool   `json:"enforced"`
}

// apiRollout mirrors the console's rolloutView (internal/console/apiinstances.go).
type apiRollout struct {
	Box           string `json:"box"`
	Installed     string `json:"installed"`
	Serving       string `json:"serving"`
	Good          string `json:"good"`
	Awake         bool   `json:"awake"`
	Attempt       string `json:"attempt"`
	AttemptBuild  string `json:"attempt_build"`
	HeldBy        string `json:"held_by"`
	Reason        string `json:"reason"`
	ConfigPending bool   `json:"config_pending"`
	// Transient: the box's process for this host is starting or stopping, so
	// it is neither asleep nor swapped and the deploy watch keeps it pending.
	Transient     bool `json:"transient,omitempty"`
	SchedulerIdle bool `json:"scheduler_idle"`
	// Unavailable is the box's reason code for being unable to arm its
	// rollout scheduler. When set the box reports no per-host state: awake
	// and scheduler_idle are meaningless false.
	Unavailable string `json:"unavailable,omitempty"`
	// Workers is a rootfs instance's workers as its box reports them,
	// sorted by name; absent for a binary instance, an asleep one, one that
	// declares none, and from an older console. The WORKERS column reads it.
	Workers []apiWorker `json:"workers,omitempty"`
}

// apiWorker mirrors the console's workerView: one worker's name, its
// box's state word (running, restarting, crash-loop or stopped) and its
// restarts since it was last declared.
type apiWorker struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Restarts int    `json:"restarts,omitempty"`
}

// apiUpstreamState mirrors status.UpstreamState's wire shape (internal/status)
// — redeclared here for the same reason apiInstanceRecord is: this client
// renders the join, never writes it, and Addr/Up are the only fields the
// UPSTREAMS column reads. Since/Fails/LastError exist on the wire but have no
// CLI reader yet, so they are left off rather than pinning a contract nothing
// here uses.
type apiUpstreamState struct {
	Addr string `json:"addr"`
	Up   bool   `json:"up"`
}

// instanceProbeReq is the CLI's request-side spelling of provision.Health —
// redeclared for the same reason apiInstanceRecord is (this client never
// imports internal/provision): only the two fields `carlos instances
// create`/`set-upstreams` expose (--health-path, --health-status) cross the
// wire. Everything else the server-side Health struct carries keeps its
// platform default, exactly as an omitted probe block always has.
type instanceProbeReq struct {
	Path   string `json:"path,omitempty"`
	Status int    `json:"status,omitempty"`
}

// instanceReplicaReq is the #162 replica slice of an instances-create body:
// the role ("" or "replica") and, for a home record, the account's replica
// placement set. role() keeps the wire clean for the overwhelmingly common
// no-replica create: a nil request sends neither key, byte-identical to
// every body before the field existed.
type instanceReplicaReq struct {
	Role string
	Set  []string
}

func (rq *instanceReplicaReq) role() string {
	if rq == nil {
		return ""
	}
	return rq.Role
}

// set returns the placement set, nil-safe — a nil request sends no key.
func (rq *instanceReplicaReq) set() []string {
	if rq == nil {
		return nil
	}
	return rq.Set
}

// instanceCreate asks the console to create one instance record — the
// create-only write whose materialization (provision.Reconcile, on the box)
// is what brings the host live. The console stamps pool from the manifest
// and validates host against the manifest's domain; this side sends only
// what a caller may choose.
//
// addrs and probe are the route-shape fields handleAPIInstanceCreate accepts
// alongside host/region/channel (Task 8's --addr/--health-path/--health-status
// on `carlos instances create`): addrs nil means the platform's own default
// upstream (kind defaults to "instance", which needs no addr at all), and
// probe nil means unprobed — the same "absent, not zero" contract the wire
// carries for every optional field on this door.
func (s *apiSession) instanceCreate(ctx context.Context, a apiAcct, app, host, region, channel, kind, environment string, addrs []string, probe *instanceProbeReq, replicas *instanceReplicaReq, messages ...string) (apiInstanceRecord, error) {
	return s.instanceCreateScoped(ctx, a, app, host, region, channel, kind, environment, "", addrs, probe, replicas, false, messages...)
}

// instanceCreateScoped is instanceCreate with the person's explicit scope
// for binding into an environment a team scope owns (`--scope`,
// team-scoped credentials §3); "" for every other create. restore asks the
// console to bring back a deleted instance on host (#658) and is omitted from
// the body when false.
func (s *apiSession) instanceCreateScoped(ctx context.Context, a apiAcct, app, host, region, channel, kind, environment, scope string, addrs []string, probe *instanceProbeReq, replicas *instanceReplicaReq, restore bool, messages ...string) (apiInstanceRecord, error) {
	message := firstMutationMessage(messages)
	in := struct {
		Host        string            `json:"host"`
		Region      string            `json:"region,omitempty"`
		Channel     string            `json:"channel,omitempty"`
		Kind        string            `json:"kind,omitempty"`
		Environment string            `json:"environment,omitempty"`
		Scope       string            `json:"scope,omitempty"`
		Addrs       []string          `json:"addrs,omitempty"`
		Probe       *instanceProbeReq `json:"probe,omitempty"`
		Role        string            `json:"role,omitempty"`
		Replicas    []string          `json:"replicas,omitempty"`
		Message     string            `json:"message,omitempty"`
		Restore     bool              `json:"restore,omitempty"`
	}{host, region, channel, kind, environment, scope, addrs, probe, replicas.role(), replicas.set(), message, restore}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/instances"), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusCreated {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances create: unreadable response: %w", err)
	}
	return out, nil
}

// instanceSetChannel moves one route onto a different release channel —
// `carlos instances set-channel`, the CLI front over
// handleAPIInstanceChannel. A gated move comes back as a 202 the same way a
// gated promote does, so the caller gets an *apiProposedError naming where
// to finish rather than a refusal that reads like a failure.
func (s *apiSession) instanceSetChannel(ctx context.Context, a apiAcct, app, host, channel string) (apiInstanceRecord, error) {
	in := struct {
		Channel string `json:"channel"`
	}{channel}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)+"/channel"), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status == http.StatusAccepted {
		return apiInstanceRecord{}, proposedFromBody(body)
	}
	if status != http.StatusOK {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances set-channel: unreadable response: %w", err)
	}
	return out, nil
}

// instanceSetUpstreams asks the console to repoint one instance's upstream
// set and/or its probe — `carlos instances set-upstreams`, the CLI front
// over handleAPIInstanceUpdate's PATCH (Task 7, issue #152).
//
// addrs and probe are independently optional, exactly as the door documents
// (apiinstances.go): a nil addrs leaves the record's upstream set alone, and
// a nil probe leaves its probe config alone — the caller may repoint one
// without touching the other. addrs is a POINTER, not a plain slice, so
// "flag not given" (nil, omitted from the wire) and an explicitly empty
// --addrs (a pointer to an empty slice, sent as `"addrs":[]`, which clears
// the set) stay two
// different requests the way the door's own *[]string distinguishes them —
// the same precedent apiConfigApply's optional fields set. This client has
// no way to spell `"probe":null` (an explicit probe CLEAR): nothing here
// exposes it, since set-upstreams' only probe-side flags ADD or replace a
// probe, never retract one.
func (s *apiSession) instanceSetUpstreams(ctx context.Context, a apiAcct, app, host string, addrs *[]string, probe *instanceProbeReq) (apiInstanceRecord, error) {
	in := struct {
		Addrs *[]string         `json:"addrs,omitempty"`
		Probe *instanceProbeReq `json:"probe,omitempty"`
	}{addrs, probe}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances set-upstreams: unreadable response: %w", err)
	}
	return out, nil
}

// instanceSetSteering asks the console to repoint one instance's DNS
// steering opt-in — `carlos steering`, the CLI front over
// handleAPIInstanceUpdate's PATCH (Task 3, multi-region-steering plan).
// steering is always sent (never omitted): unlike addrs/probe there is no
// "leave it alone" spelling this verb needs — every invocation states the
// value the caller wants, "latency" or "" (off).
// instanceSetEnvironment rebinds one route to a named config bundle —
// `carlos instances set-environment`, over the same PATCH door
// set-upstreams and set-steering use.
//
// environment is always sent, never omitted, for the same reason steering
// is: every invocation states the value the caller wants. "" is a real
// request — return this route to the app's default bundle — and not a
// "leave it alone", which is why the field carries no omitempty and why
// this signature takes a plain string rather than a pointer. The CLI's own
// flag handling is what refuses an invocation that named nothing.
//
// This is the door that closes the gap `carlos canary` opened. Config is
// per-app, so a canary route created without it inherits the default bundle
// — including the single origin the app's framework compares against — and
// every POST to the canary host fails closed while every GET looks fine.
func (s *apiSession) instanceSetEnvironment(ctx context.Context, a apiAcct, app, host, environment string) (apiInstanceRecord, error) {
	return s.instanceSetEnvironmentScoped(ctx, a, app, host, environment, "")
}

// instanceSetEnvironmentScoped is instanceSetEnvironment with the person's
// explicit scope for rebinding into an owned environment (`--scope`).
func (s *apiSession) instanceSetEnvironmentScoped(ctx context.Context, a apiAcct, app, host, environment, scope string) (apiInstanceRecord, error) {
	in := struct {
		Environment string `json:"environment"`
		Scope       string `json:"scope,omitempty"`
	}{environment, scope}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status == http.StatusAccepted {
		return apiInstanceRecord{}, proposedFromBody(body)
	}
	if status != http.StatusOK {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances set-environment: unreadable response: %w", err)
	}
	return out, nil
}

func (s *apiSession) instanceSetSteering(ctx context.Context, a apiAcct, app, host, steering string) (apiInstanceRecord, error) {
	in := struct {
		Steering string `json:"steering"`
	}{steering}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("steering: unreadable response: %w", err)
	}
	return out, nil
}

// instanceSetGate sets ("" clears) one instance's password gate through
// the console, which hashes it; the plaintext crosses the wire once, over
// TLS. A console older than the field answers 400 "nothing to update",
// which is reported as exactly that.
func (s *apiSession) instanceSetGate(ctx context.Context, a apiAcct, app, host, password string) (apiInstanceRecord, error) {
	in := struct {
		Gate string `json:"gate"`
	}{password}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusBadRequest && strings.Contains(string(body), "nothing to update") {
			return apiInstanceRecord{}, fmt.Errorf("this console does not know about password gates yet — it needs a newer carlos")
		}
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("gate: unreadable response: %w", err)
	}
	return out, nil
}

// apiRateLimit is the console's answer for one instance's rate limit
// (internal/console/apiinstances_ratelimit.go): what the owner set, the
// defaults and plan ceiling those resolve against, the result the edge
// enforces, and the last day's refusals. Ceiling is nil when the plan
// has none.
type apiRateLimit struct {
	Host      string              `json:"host"`
	Settings  ratelimit.Settings  `json:"settings"`
	Defaults  ratelimit.Settings  `json:"defaults"`
	Ceiling   *ratelimit.Rule     `json:"ceiling"`
	Effective ratelimit.Effective `json:"effective"`
	Counts    struct {
		Shed    int64  `json:"shed"`
		Ceiling int64  `json:"ceiling"`
		Since   string `json:"since"`
	} `json:"counts"`
}

// instanceRateLimit reads one instance's rate limit through the console.
func (s *apiSession) instanceRateLimit(ctx context.Context, a apiAcct, app, host string) (apiRateLimit, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)+"/rate-limit"))
	if err != nil {
		return apiRateLimit{}, err
	}
	if status != http.StatusOK {
		return apiRateLimit{}, apiErrorFromBody(status, body)
	}
	var out apiRateLimit
	if err := json.Unmarshal(body, &out); err != nil {
		return apiRateLimit{}, fmt.Errorf("rate limit: unreadable response: %w", err)
	}
	return out, nil
}

// instanceRateLimitSettings reads one instance's own rate-limit settings
// from its record (GET …/instances/{host}), which carries rate_limit as
// stored. It is what set overlays, so a change never waits on the counts
// the rate-limit GET sums over every box's usage objects: an unreadable one
// there must not block a settings change here. A record without the field
// is the defaults.
func (s *apiSession) instanceRateLimitSettings(ctx context.Context, a apiAcct, app, host string) (ratelimit.Settings, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)))
	if err != nil {
		return ratelimit.Settings{}, err
	}
	if status != http.StatusOK {
		return ratelimit.Settings{}, apiErrorFromBody(status, body)
	}
	var out struct {
		RateLimit *ratelimit.Settings `json:"rate_limit"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return ratelimit.Settings{}, fmt.Errorf("rate limit: unreadable response: %w", err)
	}
	if out.RateLimit == nil {
		return ratelimit.Settings{}, nil
	}
	return *out.RateLimit, nil
}

// instanceSetRateLimit replaces one instance's rate-limit settings whole;
// the zero Settings clears them. A console older than the field answers 400
// "nothing to update", which is reported as the approved older-console text.
func (s *apiSession) instanceSetRateLimit(ctx context.Context, a apiAcct, app, host string, set ratelimit.Settings) (apiInstanceRecord, error) {
	in := struct {
		RateLimit ratelimit.Settings `json:"rate_limit"`
	}{set}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusBadRequest && strings.Contains(string(body), "nothing to update") {
			return apiInstanceRecord{}, errors.New(ratelimitConsoleOld)
		}
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("rate limit: unreadable response: %w", err)
	}
	return out, nil
}

// instanceList reads the app's instance records through the console, honest
// about the server's 500-record cap. match and health are the server-side
// filters Task 9 added (q and health query params) — empty strings send
// neither, and the console applies no filter. total is the server's count
// of ALL matching records (not just the page returned here); a console that
// predates Task 9 sends no "total" field at all, which decodes as 0 — the
// CLI printer treats that as "unknown" rather than "zero matches", since a
// non-empty recs slice from the same response proves it isn't really zero.
type apiInstancesMissing struct{ error }

// apiInstancesRefused is instanceList's 403: the console won't list this
// app's instances to this credential (a role the list route's gate does
// not admit). Its text is the console's own; a verb that can say what to
// do instead recognises it with errors.As.
type apiInstancesRefused struct{ error }

func (s *apiSession) instanceList(ctx context.Context, a apiAcct, app, match, health string) ([]apiInstanceRecord, bool, int, error) {
	tail := "/instances"
	v := url.Values{}
	if match != "" {
		v.Set("q", match)
	}
	if health != "" {
		v.Set("health", health)
	}
	if enc := v.Encode(); enc != "" {
		tail += "?" + enc
	}
	status, body, err := s.getJSON(ctx, apiPath(a, app, tail))
	if err != nil {
		return nil, false, 0, err
	}
	if status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		switch status {
		case http.StatusNotFound:
			err = &apiInstancesMissing{err}
		case http.StatusForbidden:
			err = &apiInstancesRefused{err}
		}
		return nil, false, 0, err
	}
	var res struct {
		Instances []apiInstanceRecord `json:"instances"`
		Truncated bool                `json:"truncated"`
		Total     int                 `json:"total"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, false, 0, fmt.Errorf("instances list: unreadable response: %w", err)
	}
	return res.Instances, res.Truncated, res.Total, nil
}

// errGateOpen is instanceGatePass's answer for a host with no gate left on it.
var errGateOpen = errors.New("no password gate is set on this host")

// gatePassRefused is instanceGatePass's answer when the console will not
// issue a pass at all, as distinct from failing to.
type gatePassRefused struct{ err error }

func (e *gatePassRefused) Error() string { return e.err.Error() }
func (e *gatePassRefused) Unwrap() error { return e.err }

// instanceGatePass asks the console for a short-lived gate cookie for one
// gated host (handleAPIInstanceGatePass), so the deploy watch can read the
// version through the password page instead of timing out on it
// (discussion #164). The answer is the whole Cookie header value,
// name=value, ready to send.
//
// Two answers are typed, because the watch treats them differently from a
// failure: a 409 is errGateOpen (the gate was cleared after the deploy
// listed its hosts, so the host needs no pass), and a 404 or 403 is a
// *gatePassRefused (a console that predates the door, or a credential it
// will not give one to). Anything else, a 429 or a 502 or a network error,
// is returned as it came.
func (s *apiSession) instanceGatePass(ctx context.Context, a apiAcct, app, host string) (string, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)+"/gate-pass"), struct{}{})
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
	case http.StatusConflict:
		return "", errGateOpen
	case http.StatusNotFound, http.StatusForbidden:
		return "", &gatePassRefused{apiErrorFromBody(status, body)}
	default:
		return "", apiErrorFromBody(status, body)
	}
	var pass struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &pass); err != nil || pass.Name == "" || pass.Value == "" {
		return "", fmt.Errorf("gate pass: unreadable response")
	}
	return (&http.Cookie{Name: pass.Name, Value: pass.Value}).String(), nil
}

// shown is the record's host as printed: PublicHost, or Host.
func (r apiInstanceRecord) shown() string {
	if r.PublicHost != "" {
		return r.PublicHost
	}
	return r.Host
}

// shown is the route's host as printed: PublicHost, or Host.
func (r apiRouteRow) shown() string {
	if r.PublicHost != "" {
		return r.PublicHost
	}
	return r.Host
}

// apiRouteRow is one row of the console's routes answer
// (internal/console/apiroutes.go). Every field is additive on the wire: a
// console that predates one sends nothing and it decodes as the zero
// value, which is why an empty Environment must be printed as "takes the
// app default" rather than as a binding this client failed to read.
type apiRouteRow struct {
	Host string `json:"host"`
	// PublicHost is as apiInstanceRecord's: printed, never matched.
	PublicHost  string `json:"public_host,omitempty"`
	Kind        string `json:"kind"`
	Upstream    string `json:"upstream"`
	App         string `json:"app"`
	Channel     string `json:"channel"`
	Environment string `json:"environment"`
	Status      string `json:"status"`
	Health      string `json:"health"`
	Hibernate   bool   `json:"hibernate"`
	Unit        string `json:"unit"`
	Backing     string `json:"backing"`
	Provisioned bool   `json:"provisioned"`
	Replication string `json:"replication"`
	DBBytes     *int64 `json:"db_bytes,omitempty"` // nil = unknown, printed as a dash
	// PlatformCanary is a route the domains reconciler owns whole; a console
	// that predates the field sends nothing and this reads false.
	PlatformCanary bool `json:"platform_canary,omitempty"`
	// Region and RegionName are the row's placement code and label (region
	// labels spec §4); "" from an older console.
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
}

// apiRoutePathRow is one path route of the same answer: a leading URL
// segment on Host served by the route at Target rather than by Host's own
// route. Additive like every field above — a console that predates path
// routing sends no `paths` key and this decodes as an empty list, which is
// the same thing it means on a console that has one and no rows in it.
type apiRoutePathRow struct {
	Host   string `json:"host"`
	Prefix string `json:"prefix"`
	Target string `json:"target"`
}

// routeList reads one app's routes on the console's own box (issue #64), and
// the path routes hanging off them. Two returns rather than one joined
// structure: a path row is a pointer at a route, not a kind of route, and
// flattening them into one list would make every existing caller's loop
// start having to ask which it was looking at.
func (s *apiSession) routeList(ctx context.Context, a apiAcct, app string) ([]apiRouteRow, []apiRoutePathRow, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/routes"))
	if err != nil {
		return nil, nil, err
	}
	if status != http.StatusOK {
		return nil, nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Routes []apiRouteRow     `json:"routes"`
		Paths  []apiRoutePathRow `json:"paths"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, nil, fmt.Errorf("routes: unreadable response: %w", err)
	}
	return res.Routes, res.Paths, nil
}

// apiLogsResponse is the console's logs answer (internal/console/apilogs.go)
// — records are applog's own wire shape, decoded as-is.
type apiLogsResponse struct {
	Records   []applog.Record `json:"records"`
	Truncated bool            `json:"truncated"`
	Cursor    string          `json:"cursor"`
}

// logsGet reads one window (or one follow increment) of an app's merged log
// timeline. query carries the filter params exactly as the endpoint speaks
// them; apiPath may already hold a query (exact=sqid), hence the separator
// dance.
func (s *apiSession) logsGet(ctx context.Context, a apiAcct, app string, query url.Values) (apiLogsResponse, error) {
	path := apiPath(a, app, "/logs")
	if enc := query.Encode(); enc != "" {
		if strings.Contains(path, "?") {
			path += "&" + enc
		} else {
			path += "?" + enc
		}
	}
	var res apiLogsResponse
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return res, err
	}
	if status != http.StatusOK {
		return res, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return res, fmt.Errorf("logs: unreadable response: %w", err)
	}
	return res, nil
}

// apiErrorsResponse is the console's errors and availability answer (spec
// 2026-09-07-errors-and-analytics-design.md §3.6) — groups and records are
// apperr's own wire shapes, decoded as-is.
type apiErrorsResponse struct {
	Groups    []apperr.Group  `json:"groups"`
	Records   []apperr.Record `json:"records"`
	Truncated bool            `json:"truncated"`
	LogLevel  string          `json:"log_level"`
	Sources   []string        `json:"sources"`
}

// errorsGet reads one window of an app's error groups (or, with
// query["fp"] set, one group's occurrences). query carries the filter
// params exactly as the endpoint speaks them; apiPath may already hold a
// query (exact=sqid), hence the separator dance.
func (s *apiSession) errorsGet(ctx context.Context, a apiAcct, app string, query url.Values) (apiErrorsResponse, error) {
	return s.errorFamilyGet(ctx, a, app, "errors", query)
}

// availabilityGet is errorsGet for the Availability half (the console's
// /availability): the same shape, with no log level.
func (s *apiSession) availabilityGet(ctx context.Context, a apiAcct, app string, query url.Values) (apiErrorsResponse, error) {
	return s.errorFamilyGet(ctx, a, app, "availability", query)
}

func (s *apiSession) errorFamilyGet(ctx context.Context, a apiAcct, app, family string, query url.Values) (apiErrorsResponse, error) {
	path := apiPath(a, app, "/"+family)
	if enc := query.Encode(); enc != "" {
		if strings.Contains(path, "?") {
			path += "&" + enc
		} else {
			path += "?" + enc
		}
	}
	var res apiErrorsResponse
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return res, err
	}
	if status != http.StatusOK {
		return res, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return res, fmt.Errorf("%s: unreadable response: %w", family, err)
	}
	return res, nil
}

// apiAnalyticsResponse is the console's analytics answer — days, pages,
// referers, and events are the wire shapes decoded as-is.
type apiAnalyticsResponse struct {
	Range          string                 `json:"range"`
	From           string                 `json:"from"`
	To             string                 `json:"to"`
	On             bool                   `json:"on"`
	Count          string                 `json:"count"`
	CountFrom      string                 `json:"count_from"`
	PV             int64                  `json:"pv"`
	Visitors       int64                  `json:"visitors"`
	Bytes          int64                  `json:"bytes"`
	Bots           int64                  `json:"bots"`
	Pages          map[string]int64       `json:"pages"`
	Referers       map[string]int64       `json:"referers"`
	Events         map[string]int64       `json:"events"`
	Countries      map[string]int64       `json:"countries"`
	GeoSources     map[string]int64       `json:"geo_sources"`
	PagesApprox    bool                   `json:"pages_approx"`
	ReferersApprox bool                   `json:"referers_approx"`
	EventsApprox   bool                   `json:"events_approx"`
	Days           []analytics.DaySummary `json:"days"`
	Dropped        analytics.Dropped      `json:"dropped"`
}

// analyticsGet reads an app's analytics for the given range. query carries
// the filter params exactly as the endpoint speaks them.
func (s *apiSession) analyticsGet(ctx context.Context, a apiAcct, app string, query url.Values) (apiAnalyticsResponse, error) {
	path := apiPath(a, app, "/analytics")
	if enc := query.Encode(); enc != "" {
		if strings.Contains(path, "?") {
			path += "&" + enc
		} else {
			path += "?" + enc
		}
	}
	var res apiAnalyticsResponse
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return res, err
	}
	if status != http.StatusOK {
		return res, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return res, fmt.Errorf("analytics: unreadable response: %w", err)
	}
	return res, nil
}

// telemetryPut sets an app's telemetry settings: the errors log level and
// the analytics switches, either or both in one body — PUT
// /api/cli/apps/{account}/{app}/telemetry.
func (s *apiSession) telemetryPut(ctx context.Context, a apiAcct, app string, body any) error {
	status, resp, err := s.putJSON(ctx, apiPath(a, app, "/telemetry"), body)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, resp)
	}
	return nil
}

// telemetryGet reads an app's stored telemetry settings, as set on the app
// itself (nothing inherited) — GET /api/cli/apps/{account}/{app}/telemetry.
func (s *apiSession) telemetryGet(ctx context.Context, a apiAcct, app string) (telemetry.Settings, error) {
	var st telemetry.Settings
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/telemetry"))
	if err != nil {
		return st, err
	}
	if status != http.StatusOK {
		return st, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return st, fmt.Errorf("telemetry: unreadable response: %w", err)
	}
	return st, nil
}

// instanceDelete retires one instance record. Idempotent server-side (the
// caller's goal is "not there"), so a 200 is the only success shape.
func (s *apiSession) instanceDelete(ctx context.Context, a apiAcct, app, host string, messages ...string) error {
	status, body, err := s.deleteJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), messages...)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// instanceGet reads ONE instance record (GET …/instances/{host}). found is
// false only on a 404, the console's answer for a host with no record; any
// other failure is an error, never "absent" (canary --region relies on
// that, nearest-region plan-R3 1).
func (s *apiSession) instanceGet(ctx context.Context, a apiAcct, app, host string) (apiInstanceRecord, bool, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)))
	if err != nil {
		return apiInstanceRecord{}, false, err
	}
	if status == http.StatusNotFound {
		return apiInstanceRecord{}, false, nil
	}
	if status != http.StatusOK {
		return apiInstanceRecord{}, false, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, false, fmt.Errorf("instance: unreadable response: %w", err)
	}
	return out, true, nil
}

// importBegin is the import door's begin (seeded-instances spec §5.1): the
// ordinary create body plus "import". The verify token comes back once and
// is returned, never stored or logged. Begin may provision a private store,
// which can take the console up to a minute, so it gets storeProvision's
// scoped client rather than the session's 30-second one (a cut begin would
// lose the only copy of the token).
func (s *apiSession) importBegin(ctx context.Context, a apiAcct, app, host, environment, sha string, bytes int64, replaces string, messages ...string) (apiInstanceRecord, string, error) {
	in := struct {
		Host        string `json:"host"`
		Environment string `json:"environment,omitempty"`
		Message     string `json:"message,omitempty"`
		Import      struct {
			SHA256   string `json:"sha256"`
			Bytes    int64  `json:"bytes"`
			Replaces string `json:"replaces"`
		} `json:"import"`
	}{Host: host, Environment: environment, Message: firstMutationMessage(messages)}
	in.Import.SHA256, in.Import.Bytes, in.Import.Replaces = sha, bytes, replaces
	clone := *s
	client := *s.c
	httpc := *s.c.httpc
	httpc.Timeout = storeProvisionHTTPTimeout
	client.httpc = &httpc
	clone.c = &client
	status, body, err := clone.postJSON(ctx, apiPath(a, app, "/instances"), in)
	if err != nil {
		return apiInstanceRecord{}, "", err
	}
	if status != http.StatusCreated {
		return apiInstanceRecord{}, "", apiErrorFromBody(status, body)
	}
	var out struct {
		apiInstanceRecord
		VerifyToken string `json:"verify_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, "", fmt.Errorf("instances import: unreadable response: %w", err)
	}
	if out.VerifyToken == "" {
		return apiInstanceRecord{}, "", errors.New("instances import: unreadable response")
	}
	return out.apiInstanceRecord, out.VerifyToken, nil
}

// importUploadDeadline bounds the upload: the console reads the body for
// up to 60 minutes and answers 202 straight after the last byte.
const importUploadDeadline = 65 * time.Minute

// importDoor is the path of host's import door, or of its verb, naming
// seed id: the console acts only on the import the caller means (final
// review F1), so a delayed request cannot land on a later import of the
// same host.
func importDoor(host, verb, id string) string {
	p := "/instances/" + url.PathEscape(host) + "/import"
	if verb != "" {
		p += "/" + verb
	}
	return p + "?seed=" + url.QueryEscape(id)
}

// importUpload streams the snapshot (spec §5.2) on doStream's client, which
// has no overall timeout, under importUploadDeadline. Expect: 100-continue
// lets a refusal (busy scratch, wrong state) arrive before gigabytes are
// sent. A 202 means the console checks and stores it on its own; the
// caller follows the record to "uploaded".
func (s *apiSession) importUpload(ctx context.Context, a apiAcct, app, host, id string, f *os.File, size int64) error {
	ctx, cancel := context.WithTimeout(ctx, importUploadDeadline)
	defer cancel()
	res, err := s.c.doStream(ctx, http.MethodPut, apiPath(a, app, importDoor(host, "", id)), f, size,
		http.Header{"Content-Type": {"application/octet-stream"}, "Expect": {"100-continue"}})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusAccepted {
		return apiErrorFromBody(res.StatusCode, raw)
	}
	return nil
}

// importVerb is the import's stopped, commit or abort (spec §5.3, §5.4,
// §5.6): a bodiless POST that answers 200.
func (s *apiSession) importVerb(ctx context.Context, a apiAcct, app, host, id, verb string) error {
	status, body, err := s.postJSON(ctx, apiPath(a, app, importDoor(host, verb, id)), struct{}{})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// apiSidecarManifest mirrors the console's sidecars-manifest response
// (handleAPISidecarEnable's writeJSON, internal/console/apisidecars.go) —
// read back after a write so the confirmation prints what the console
// actually stored, not just what the caller asked for.
type apiSidecarManifest struct {
	App           string   `json:"app"`
	Pool          string   `json:"pool"`
	Channel       string   `json:"channel"`
	Args          []string `json:"args"`
	Placement     string   `json:"placement"`
	Regions       []string `json:"regions"`
	IdleSeconds   int      `json:"idle_seconds"`
	MaxRunSeconds int      `json:"max_run_seconds"`
	Hibernate     bool     `json:"hibernate"`
}

// sidecarsEnable asks the console to write (or update) the app's sidecars
// manifest — the member-facing half of `carlos sidecars enable`. Every
// field is a POINTER for the same reason instancesEnable's channel/seed
// are: absent means "preserve what the manifest already carries", and an
// explicit empty slice on args means "clear" — three requests the wire
// must keep apart (handleAPISidecarEnable's own doc, apisidecars.go).
func (s *apiSession) sidecarsEnable(ctx context.Context, a apiAcct, app string,
	channel *string, args *[]string, placement *string, idleSeconds, maxRunSeconds *int, hibernate *bool,
) (apiSidecarManifest, error) {
	in := struct {
		Channel       *string   `json:"channel,omitempty"`
		Args          *[]string `json:"args,omitempty"`
		Placement     *string   `json:"placement,omitempty"`
		IdleSeconds   *int      `json:"idle_seconds,omitempty"`
		MaxRunSeconds *int      `json:"max_run_seconds,omitempty"`
		Hibernate     *bool     `json:"hibernate,omitempty"`
	}{channel, args, placement, idleSeconds, maxRunSeconds, hibernate}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/sidecars-manifest"), in)
	if err != nil {
		return apiSidecarManifest{}, err
	}
	if status != http.StatusOK {
		return apiSidecarManifest{}, apiErrorFromBody(status, body)
	}
	var out apiSidecarManifest
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSidecarManifest{}, fmt.Errorf("sidecars enable: unreadable response: %w", err)
	}
	return out, nil
}

// apiSidecarRecord mirrors provision.SidecarRecord's wire shape plus the
// console's running-version join (sidecarListRecord, apisidecars.go) —
// redeclared here rather than imported because this client renders
// records, never writes them. RunningVersion is empty for a sidecar that
// has never called /v1/ready, and MUST be rendered "unknown" rather than
// the record's own Channel — a stamp that overclaims is worse than an
// absent one (design §9.2, the honesty rule this branch was built around).
type apiSidecarRecord struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	App       string `json:"app"`
	Account   string `json:"account"`
	Pool      string `json:"pool"`
	Region    string `json:"region"`
	Channel   string `json:"channel"`
	Placement string `json:"placement"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by"`
	// RunningVersion is the console's best-effort join from the fleet's own
	// box snapshots (sidecarListRecord.RunningVersion) — see the doc above.
	RunningVersion string `json:"running_version"`
	// RegionName is the sidecar's region label (region labels spec §4).
	RegionName string `json:"region_name"`
}

// sidecarCreate asks the console to create one sidecar record — the
// create-only write whose materialization (the sidecar reconcile pass, on
// the box) is what spawns the process. name is the sidecar's short label;
// region and channel are the caller's requests, both subject to the
// manifest's policy and a fleet-placed app's own placement, which
// overrides either (handleAPISidecarCreate, apisidecars.go).
func (s *apiSession) sidecarCreate(ctx context.Context, a apiAcct, app, name, region, channel string) (apiSidecarRecord, error) {
	in := struct {
		Name    string `json:"name"`
		Region  string `json:"region,omitempty"`
		Channel string `json:"channel,omitempty"`
	}{name, region, channel}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/sidecars"), in)
	if err != nil {
		return apiSidecarRecord{}, err
	}
	if status != http.StatusCreated {
		return apiSidecarRecord{}, apiErrorFromBody(status, body)
	}
	var out apiSidecarRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSidecarRecord{}, fmt.Errorf("sidecars create: unreadable response: %w", err)
	}
	return out, nil
}

// sidecarList reads the app's sidecar records through the console, honest
// about the server's 500-record cap (sidecarListMax, apisidecars.go).
func (s *apiSession) sidecarList(ctx context.Context, a apiAcct, app string) ([]apiSidecarRecord, bool, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/sidecars"))
	if err != nil {
		return nil, false, err
	}
	if status != http.StatusOK {
		return nil, false, apiErrorFromBody(status, body)
	}
	var res struct {
		Sidecars  []apiSidecarRecord `json:"sidecars"`
		Truncated bool               `json:"truncated"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, false, fmt.Errorf("sidecars list: unreadable response: %w", err)
	}
	return res.Sidecars, res.Truncated, nil
}

// sidecarGet reads one sidecar record by name — what `carlos sidecars
// logs` uses to resolve a short name into the synthetic host `carlos logs`
// itself needs, without this client ever computing that host locally.
func (s *apiSession) sidecarGet(ctx context.Context, a apiAcct, app, name string) (apiSidecarRecord, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/sidecars/"+url.PathEscape(name)))
	if err != nil {
		return apiSidecarRecord{}, err
	}
	if status != http.StatusOK {
		return apiSidecarRecord{}, apiErrorFromBody(status, body)
	}
	var out apiSidecarRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSidecarRecord{}, fmt.Errorf("sidecars get: unreadable response: %w", err)
	}
	return out, nil
}

// sidecarDelete retires one sidecar's provisioning authorization.
// Idempotent server-side (the caller's goal is "not there"), so a 200 is
// the only success shape.
func (s *apiSession) sidecarDelete(ctx context.Context, a apiAcct, app, name string) error {
	status, body, err := s.deleteJSON(ctx, apiPath(a, app, "/sidecars/"+url.PathEscape(name)))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// apiSidecarWakeResult mirrors handleAPISidecarWake's response body — only
// the field this client renders (the sidecar's own host, in the confirmation
// line) is decoded; "result"/"name" carry nothing this side doesn't already
// know from the request it just made.
type apiSidecarWakeResult struct {
	Host string `json:"host"`
}

// sidecarWake asks every box serving this sidecar to wake it — pull-based,
// design §7.4: nothing is pushed at a box, which is what lets it live in a
// private subnet.
func (s *apiSession) sidecarWake(ctx context.Context, a apiAcct, app, name string) (apiSidecarWakeResult, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/sidecars/"+url.PathEscape(name)+"/wake"), struct{}{})
	if err != nil {
		return apiSidecarWakeResult{}, err
	}
	if status != http.StatusOK {
		return apiSidecarWakeResult{}, apiErrorFromBody(status, body)
	}
	var out apiSidecarWakeResult
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSidecarWakeResult{}, fmt.Errorf("sidecars wake: unreadable response: %w", err)
	}
	return out, nil
}

// apiDomainRecord mirrors the domains door's per-row wire shape
// (domainListItem, internal/console/apidomains.go) — DNSStatus and
// CertExpiresAt are the box-stamped reading columns and stay their zero
// value ("" / 0) for a claim no live box has reported on yet ("pending"),
// the same absent-stays-absent convention status.AliasReading uses.
// Wildcard/Catchall are always present (true or false, never omitted — the
// door knows both for every claim); DelegationStatus is "delegated"/
// "missing", empty when the deployment has no delegation zone configured or
// the claim doesn't have Wildcard. Guidance is the point-your-DNS-here text
// (the console Settings page's own wording), present only while DNSStatus
// is not "pointing" — additive, so a console that predates it simply never
// sends it.
type apiDomainRecord struct {
	Host             string `json:"host"`
	Route            string `json:"route"`
	Status           string `json:"status"`
	DNSStatus        string `json:"dns_status,omitempty"`
	CertExpiresAt    int64  `json:"cert_expires_at,omitempty"`
	Wildcard         bool   `json:"wildcard"`
	Catchall         bool   `json:"catchall"`
	DelegationStatus string `json:"delegation_status,omitempty"`
	Guidance         string `json:"guidance,omitempty"`
	// State is the door's single derived lifecycle word (#299): checking,
	// pending-dns, misdirected, issuing-cert, failed, live or unknown, with
	// Reason (a stable
	// machine slug) and Detail (a human sentence). Every first-party surface
	// reads THIS, not Status.
	//
	// Status above is legacy and frozen: it only ever meant "some non-stale
	// box reported ANY reading", so a row can carry status "live" while its
	// state is "misdirected". Empty from a console that predates the field —
	// callers must treat "" as "this console does not derive state" and fall
	// back, never as a state in its own right.
	State   string               `json:"state,omitempty"`
	Reason  string               `json:"reason,omitempty"`
	Detail  string               `json:"detail,omitempty"`
	Records []apiDomainDNSRecord `json:"records,omitempty"`
	// Instances marks an instance catch-all ("*.<parent>"); Via names the
	// catch-all a derived row came from. Both absent from an older console.
	Instances bool   `json:"instances,omitempty"`
	Via       string `json:"via,omitempty"`
	Reserves  string `json:"reserves,omitempty"`
	// Verified is false while the claim waits for proof that this account
	// controls the hostname (#215); Records then carries the TXT record that
	// proves it. nil is a console that predates proof, where every claim
	// was live — read it as verified (see domainVerified).
	Verified *bool `json:"verified,omitempty"`
}

// domainVerified reads a list row's Verified, treating an absent field as
// verified: a console that predates proof of control has no other kind of
// claim.
func domainVerified(d apiDomainRecord) bool { return d.Verified == nil || *d.Verified }

// apiDomainDNSRecord is one record the member must create (#299 §2b) — the
// structured form of Guidance. Records sharing a Set are ONE alternative
// (with steering the door offers a CNAME or a set of A records); a client
// picks one set per name and creates every record in it. Required marks a
// record needed whichever alternative is chosen.
type apiDomainDNSRecord struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Value    string `json:"value"`
	TTL      int    `json:"ttl"`
	Set      string `json:"set"`
	Required bool   `json:"required,omitempty"`
}

// domainListError wraps a domainList failure with the one extra fact its
// own signature has no room for: the HTTP status (0 when the request never
// got an HTTP response at all — a transport failure). deploy.go's callers
// need to tell apart three meanings a bare error string cannot carry: "this
// console predates the /domains door" (404), "this credential is not
// allowed to see it" (401/403 — a real problem, must stay fatal), and "the
// door exists but is unwell right now" (a transport failure, or any other
// 5xx — worth a warning, not aborting an otherwise-successful deploy over).
// Error()/Unwrap() make it a transparent drop-in wherever domainList's
// error was already being printed or compared.
type domainListError struct {
	status int
	err    error
}

func (e *domainListError) Error() string { return e.err.Error() }
func (e *domainListError) Unwrap() error { return e.err }

// domainAttach asks the console to claim host for app, pointed at route (a
// route hostname, or "" to let the console default it to the app's single
// instance record). wildcard/catchall are the Task 5 capability flips — nil
// means "leave unchanged" and is never sent on the wire (omitempty), so a
// bare attach cannot clear a capability the caller never mentioned; the
// caller (runDomainsAttach) is responsible for turning a bare, unset CLI
// flag into nil rather than a pointer to false. created is the caller's own
// answer — false on a re-attach that changed nothing or only repointed the
// route — and resolvedRoute is always the route the claim actually carries,
// whatever this call sent: a caller that omitted --route learns what the
// server defaulted it to. A 409 (another account or app already holds the
// hostname) surfaces as "hostname unavailable" verbatim, and a 422 (bad
// wildcard/catchall request) surfaces its own message verbatim too —
// apiErrorFromBody's json-first decode doing the work either way.
//
// kind and channel are `carlos deploy`'s first-route extras (#82): kind
// "static" tells a console holding no ready route for this app to mint the
// host AS the app's first route (a declared static record) instead of
// refusing to default an alias target, and channel names the channel that
// record follows. Both empty is the plain alias attach, and empty strings
// are omitted from the body, so a console that predates the fields never
// sees them. route and kind together are the door's 400 — an alias target
// and a first-route mint are two different instructions.
func (s *apiSession) domainAttach(ctx context.Context, a apiAcct, app, host, route, kind, channel string, wildcard, catchall *bool, messages ...string) (created bool, resolvedRoute string, err error) {
	res, err := s.domainAttachFull(ctx, a, app, host, route, kind, channel, wildcard, catchall, messages...)
	return res.Created, res.Route, err
}

// domainAttachFull is domainAttach returning the whole answer, for the
// callers that must tell a member their hostname still needs proving.
func (s *apiSession) domainAttachFull(ctx context.Context, a apiAcct, app, host, route, kind, channel string, wildcard, catchall *bool, messages ...string) (apiDomainAttachResult, error) {
	return s.postDomainAttachFull(ctx, a, app, domainAttachIn{
		Host: host, Route: route, Kind: kind, Channel: channel,
		Wildcard: wildcard, Catchall: catchall, Message: firstMutationMessage(messages),
	})
}

// domainAttachIn is the attach door's request body. Platform asks for the
// operator's door (#209): a hostname in the deployment's own zones, which
// the console grants only to an ops account owner or a system operator.
type domainAttachIn struct {
	Host     string `json:"host"`
	Route    string `json:"route,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Channel  string `json:"channel,omitempty"`
	Wildcard *bool  `json:"wildcard,omitempty"`
	Catchall *bool  `json:"catchall,omitempty"`
	Message  string `json:"message,omitempty"`
	Platform bool   `json:"platform,omitempty"`
}

// apiDomainAttachResult is the attach door's whole answer. Verified false
// means the claim is stored but not served until the TXT record in Verify
// is published and the attach repeated (#215). A console that predates
// proof sends neither field and every attach it makes is live, so an absent
// verified decodes as true.
type apiDomainAttachResult struct {
	Created  bool
	Route    string
	Verified bool
	Verify   *apiDomainDNSRecord
}

func (s *apiSession) postDomainAttach(ctx context.Context, a apiAcct, app string, in domainAttachIn) (created bool, resolvedRoute string, err error) {
	res, err := s.postDomainAttachFull(ctx, a, app, in)
	return res.Created, res.Route, err
}

func (s *apiSession) postDomainAttachFull(ctx context.Context, a apiAcct, app string, in domainAttachIn) (apiDomainAttachResult, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/domains"), in)
	if err != nil {
		return apiDomainAttachResult{}, err
	}
	if status != http.StatusOK {
		return apiDomainAttachResult{}, apiErrorFromBody(status, body)
	}
	var out struct {
		Host     string              `json:"host"`
		Route    string              `json:"route"`
		Created  bool                `json:"created"`
		Verified *bool               `json:"verified"`
		Verify   *apiDomainDNSRecord `json:"verify"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return apiDomainAttachResult{}, fmt.Errorf("domains attach: unreadable response: %w", err)
	}
	return apiDomainAttachResult{Created: out.Created, Route: out.Route,
		Verified: out.Verified == nil || *out.Verified, Verify: out.Verify}, nil
}

type domainQuoteResp struct {
	Domain    string `json:"domain"`
	Available bool   `json:"available"`
	Price     int64  `json:"price"`
	Currency  string `json:"currency"`
}

type domainPurchaseResp struct {
	ID          string `json:"id"`
	CheckoutURL string `json:"checkout_url"`
	Domain      string `json:"domain"`
	App         string `json:"app"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	DomainState string `json:"domain_state"`
}

type domainContactError struct{ error }

type domainPriceChangedError struct {
	error
	Quote domainQuoteResp
}

func (e *domainPriceChangedError) Unwrap() error { return e.error }

func (e *domainContactError) Unwrap() error { return e.error }

func domainBuyAPIPath(acct apiAcct, tail string) string {
	path := "/api/cli/accounts/" + url.PathEscape(acct.Seg) + "/domains" + tail
	if acct.Exact {
		path += "?exact=sqid"
	}
	return path
}

func (s *apiSession) postDomainCheck(ctx context.Context, acct apiAcct, name, country string) (domainQuoteResp, error) {
	var out domainQuoteResp
	status, body, err := s.postJSON(ctx, domainBuyAPIPath(acct, "/check"), struct {
		Name    string `json:"name"`
		Country string `json:"country,omitempty"`
	}{name, country})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsBuyCopy["unreadableCheck"], err)
	}
	return out, nil
}

func (s *apiSession) postDomainPurchase(ctx context.Context, acct apiAcct, name, app string, contact *registrar.Contact, confirmed domainQuoteResp) (domainPurchaseResp, error) {
	var out domainPurchaseResp
	status, body, err := s.postJSON(ctx, domainBuyAPIPath(acct, "/purchases"), struct {
		Name     string             `json:"name"`
		App      string             `json:"app"`
		Contact  *registrar.Contact `json:"contact,omitempty"`
		Currency string             `json:"currency"`
		Price    int64              `json:"price"`
	}{name, app, contact, confirmed.Currency, confirmed.Price})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		var refusal struct {
			Code string `json:"code"`
			domainQuoteResp
		}
		if status == http.StatusConflict && json.Unmarshal(body, &refusal) == nil && refusal.Code == "price_changed" && refusal.Currency != "" && refusal.Price > 0 {
			return out, &domainPriceChangedError{err, refusal.domainQuoteResp}
		}
		if status == http.StatusUnprocessableEntity && json.Unmarshal(body, &refusal) == nil && refusal.Code == "contact" {
			return out, &domainContactError{err}
		}
		return out, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsBuyCopy["unreadablePurchase"], err)
	}
	return out, nil
}

func (s *apiSession) getDomainPurchase(ctx context.Context, acct apiAcct, id string) (domainPurchaseResp, error) {
	var out domainPurchaseResp
	status, body, err := s.getJSON(ctx, domainBuyAPIPath(acct, "/purchases/"+url.PathEscape(id)))
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsBuyCopy["unreadablePurchase"], err)
	}
	return out, nil
}

// domainDetach releases a hostname claim. Always 200 on a live console
// (handleAPIDomainDetach's own contract): removed is false for a hostname
// this app never held, one it no longer holds, or one another account
// holds — the door's own quiet-in-both-directions neutrality (spec §5), not
// distinguished here either.
func (s *apiSession) domainDetach(ctx context.Context, a apiAcct, app, host string) (removed bool, err error) {
	status, body, err := s.deleteJSON(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)), "")
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, apiErrorFromBody(status, body)
	}
	var out struct {
		Removed bool `json:"removed"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false, fmt.Errorf("domains detach: unreadable response: %w", err)
	}
	return out.Removed, nil
}

// domainList reads the app's hostname claims, each joined to the fleet's
// readings sweep for status/dns_status/cert_expires_at. Failures come back
// wrapped in *domainListError so deploy's degrade paths can read the HTTP
// status; the wrapper is transparent (Error/Unwrap) everywhere else.
func (s *apiSession) domainList(ctx context.Context, a apiAcct, app string) ([]apiDomainRecord, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/domains"))
	if err != nil {
		return nil, &domainListError{err: err}
	}
	if status != http.StatusOK {
		return nil, &domainListError{status: status, err: apiErrorFromBody(status, body)}
	}
	var res struct {
		Domains []apiDomainRecord `json:"domains"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("domains list: unreadable response: %w", err)
	}
	return res.Domains, nil
}

// domainPaths reads ONE hostname's published prefix map off the per-host
// claim door. Published, not derived: this is the map the owning platform
// PUT, which is a different fact from the route_paths rows `carlos routes`
// prints. The reconcile pass drops an entry whose target is not a
// same-account route on the box, so a prefix present here and absent there is
// a refused flip — the one thing an operator debugging a migration needs to
// see, and invisible everywhere else.
//
// A console that predates path routing sends no `paths` key, which decodes as
// an empty map: "this hostname splits no traffic" is the same answer such a
// deployment would give if asked, so there is nothing to distinguish.
func (s *apiSession) domainPaths(ctx context.Context, a apiAcct, app, host string) (map[string]string, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Paths map[string]string `json:"paths"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("domains paths: unreadable response: %w", err)
	}
	return res.Paths, nil
}

// apiPlacementBox is one box serving a placement's target
// (internal/console/apiplacements.go placementBox). Counted: the box counts
// toward the region's readiness.
type apiPlacementBox struct {
	Box       string `json:"box"`
	EIP       string `json:"eip"`
	AWSRegion string `json:"aws_region"`
	Release   string `json:"release"`
	Counted   bool   `json:"counted"`
}

// apiPlacement is one region's entry of the placements GET.
type apiPlacement struct {
	Region string            `json:"region"`
	Target string            `json:"target"`
	Ready  bool              `json:"ready"`
	Reason string            `json:"reason"`
	Boxes  []apiPlacementBox `json:"boxes"`
}

// apiPlacements is the placements GET's body (#447).
type apiPlacements struct {
	Host       string         `json:"host"`
	Mode       string         `json:"mode"`
	Route      string         `json:"route"`
	Wildcard   bool           `json:"wildcard"`
	Catchall   bool           `json:"catchall"`
	Placements []apiPlacement `json:"placements"`
}

// domainPlacements reads one hostname's placements: per region, the
// instance that serves it, the boxes serving that instance and whether the
// region is ready.
func (s *apiSession) domainPlacements(ctx context.Context, a apiAcct, app, host string) (apiPlacements, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)+"/placements"))
	if err != nil {
		return apiPlacements{}, err
	}
	if status != http.StatusOK {
		return apiPlacements{}, apiErrorFromBody(status, body)
	}
	var res apiPlacements
	if err := json.Unmarshal(body, &res); err != nil {
		return apiPlacements{}, fmt.Errorf("domains placements: unreadable response: %w", err)
	}
	return res, nil
}

// apiPlacementIn is one binding the placements PUT sends: a region as the
// member named it and the instance hostname that serves the domain there.
type apiPlacementIn struct {
	Region string `json:"region"`
	Host   string `json:"host"`
}

// placementsOldConsoleMsg (RD-16) is the placements PUT's answer from
// a console without the door: the mux's bare 404, no JSON error.
const placementsOldConsoleMsg = "this console does not support regional domains yet."

// placementsProofError is the placements PUT's 409 when the hostname's
// proof of control is pending: the console wrote nothing and sent the TXT
// record to publish (Verify) instead of an error sentence.
type placementsProofError struct {
	Host   string
	Verify *apiDomainDNSRecord
}

// Error is RD-43; the CLI prints the record after it.
func (e *placementsProofError) Error() string {
	return fmt.Sprintf("prove you control %s first. add this TXT record, then run the same command again.", e.Host)
}

// domainSetPlacements is the placements PUT (#447): the whole set, in the
// order given and as typed, and the two capabilities only when named
// (nil is not sent). The answer is the placements GET's body. A bare 404 is
// a console that predates the door (RD-16); a 409 carrying "verify" is
// proof pending, as *placementsProofError.
func (s *apiSession) domainSetPlacements(ctx context.Context, a apiAcct, app, host string, set []apiPlacementIn, wildcard, catchall *bool) (apiPlacements, error) {
	in := struct {
		Placements []apiPlacementIn `json:"placements"`
		Wildcard   *bool            `json:"wildcard,omitempty"`
		Catchall   *bool            `json:"catchall,omitempty"`
	}{set, wildcard, catchall}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)+"/placements"), in)
	if err != nil {
		return apiPlacements{}, err
	}
	switch {
	case status == http.StatusNotFound && !hasJSONError(body):
		return apiPlacements{}, errors.New(placementsOldConsoleMsg)
	case status == http.StatusConflict && !hasJSONError(body):
		var proof struct {
			Verified *bool               `json:"verified"`
			Verify   *apiDomainDNSRecord `json:"verify"`
		}
		if json.Unmarshal(body, &proof) == nil && proof.Verified != nil && !*proof.Verified && proof.Verify != nil {
			return apiPlacements{}, &placementsProofError{Host: host, Verify: proof.Verify}
		}
		return apiPlacements{}, apiErrorFromBody(status, body)
	case status != http.StatusOK:
		return apiPlacements{}, apiErrorFromBody(status, body)
	}
	var res apiPlacements
	if err := json.Unmarshal(body, &res); err != nil {
		return apiPlacements{}, fmt.Errorf("domains placements: unreadable response: %w", err)
	}
	return res, nil
}

// shipTimeout bounds ship's own context — generous on purpose. The console
// gives itself up to 10 minutes to read the request body and 2 minutes to
// store it (internal/console/apicli.go), well past the 30s absolute Timeout
// the JSON verbs' shared client carries; ship must never inherit that 30s
// cap (doMultipart, auth.go, uses its own client for exactly this reason),
// but it still needs SOME bound of its own rather than running forever.
const shipTimeout = 15 * time.Minute

// ship uploads one release's artifacts as a multipart POST: the meta part
// ({"version","kind"[,"capabilities"]}) first, then one file part per entry
// in files (partName -> local path), in map-key-sorted order — sorted so the
// wire bytes are deterministic, since Go's map iteration order is not.
//
// capsSet rides in the meta part rather than a part of its own, so the
// server reads the whole declaration before it reads a single artifact byte
// and can refuse the upload at its first part. It is the CANONICAL
// re-marshal of the decoded Set, not the operator's file verbatim: the same
// bytes that will land in the manifest, bounded (a few hundred) and
// deterministic, which matters because the server reads meta under an
// io.LimitReader(first, 8<<10) that a whitespace-heavy file could otherwise
// blow. Nothing is lost — the fields a re-marshal drops are exactly the
// unknown-inside-a-known ones the strict decoder already reported and
// ignored. nil (no --capabilities) omits the key entirely, so the meta part's
// bytes stay byte-identical to what this verb sent yesterday.
//
// programChange rides in the meta part too (`program_change`, omitted when
// false so the bytes match what this verb sent before the flag): it is the
// operator's --program-change, and only `carlos ship` ever passes true.
func (s *apiSession) ship(ctx context.Context, a apiAcct, app, version, kind, label, notes string, files map[string]string, capsSet *caps.Set, programChange bool, messages ...string) (apiShipResult, error) {
	message := firstMutationMessage(messages)
	ctx, cancel := context.WithTimeout(ctx, shipTimeout)
	defer cancel()

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	status, body, err := s.c.doMultipart(ctx, apiPath(a, app, "/releases"), func(mw *multipart.Writer) error {
		var capsRaw json.RawMessage
		if capsSet != nil {
			b, err := json.Marshal(capsSet)
			if err != nil {
				return err
			}
			capsRaw = b
		}
		metaJSON, err := json.Marshal(struct {
			Version       string          `json:"version"`
			Kind          string          `json:"kind"`
			Label         string          `json:"label,omitempty"`
			Notes         string          `json:"notes,omitempty"`
			Message       string          `json:"message,omitempty"`
			Capabilities  json.RawMessage `json:"capabilities,omitempty"`
			ProgramChange bool            `json:"program_change,omitempty"`
			Swap          string          `json:"swap,omitempty"`
			Stateless     bool            `json:"stateless,omitempty"`
			Assets        *release.Assets `json:"assets,omitempty"`
			Mail          string          `json:"mail,omitempty"`
		}{version, kind, label, notes, message, capsRaw, programChange, s.shipSwap, s.shipStateless, shipAssetsBlock(s.shipAssets), s.shipMail})
		if err != nil {
			return err
		}
		metaPart, err := mw.CreateFormField("meta")
		if err != nil {
			return err
		}
		if _, err := metaPart.Write(metaJSON); err != nil {
			return err
		}
		for _, name := range names {
			if err := writeFilePart(mw, name, files[name]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return apiShipResult{}, err
	}
	// handleAPIShip (internal/console/apicli.go) sends "result": "shipped"
	// on BOTH paths — status is the only signal that distinguishes them: 201
	// for bytes actually written, 200 when the request matched an identical
	// version already on record and nothing new was stored.
	switch status {
	case http.StatusCreated, http.StatusOK:
		if err := checkCapabilitiesEcho(capsSet, body); err != nil {
			return apiShipResult{}, err
		}
		if err := checkStatelessEcho(s.shipStateless, body); err != nil {
			return apiShipResult{}, err
		}
		if err := checkMailEcho(s.shipMail, body); err != nil {
			return apiShipResult{}, err
		}
		if err := checkSwapEcho(s.shipSwap, body); err != nil {
			return apiShipResult{}, err
		}
		// Decoded from the response, not echoed back from the version this
		// call sent: a minted ship (empty version in) has no other way to
		// learn what the console actually shipped it as.
		var out struct {
			Version    string          `json:"version"`
			BuildProbe string          `json:"build_probe"`
			Assets     *release.Assets `json:"assets"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return apiShipResult{}, fmt.Errorf("ship: malformed response: %w", err)
		}
		if err := checkAssetsEcho(s.shipAssets, out.Assets); err != nil {
			return apiShipResult{}, err
		}
		return apiShipResult{NoOp: status == http.StatusOK, Version: out.Version, BuildProbe: out.BuildProbe}, nil
	default:
		return apiShipResult{}, apiErrorFromBody(status, body)
	}
}

// checkCapabilitiesEcho is the client half of the removal signal (2026-08-03
// review, I3), and it is checked on a SUCCESSFUL response because that is the
// dangerous case.
//
// `capabilities` is an unknown JSON key to any console built before the field
// existed, and Go's decoder ignores unknown keys — so shipping a
// capability-bearing release through an un-upgraded console succeeds, stores a
// manifest that declares NOTHING, and says 201. That manifest is not inert on
// a box: a manifest that resolves and declares nothing is the REMOVAL
// instruction, so the next converge pass deletes the drop-ins and the app
// loses its port or its host role. Deploy order (spec §3b: platform binaries —
// the CONSOLE binary among them — before capability-bearing releases) is what
// prevents it; this is what makes breaking that order fail loudly at the
// terminal, before a promote, instead of quietly on a box an hour later.
//
// Only when this client SENT a block. A ship with no --capabilities expects no
// echo, and demanding one would refuse every ordinary ship against a console
// that has nothing to echo — the exact opposite of failing in the direction
// that changes nothing.
//
// The comparison is between CANONICAL re-marshals, not raw bytes: what matters
// is whether the console understood the declaration and stored the same one,
// not how it spaced its JSON.
func checkCapabilitiesEcho(sent *caps.Set, body []byte) error {
	if sent == nil {
		return nil
	}
	const updateFirst = "this console does not understand capability declarations — update the console binary first, or ship without --capabilities"
	var echo struct {
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := json.Unmarshal(body, &echo); err != nil || len(echo.Capabilities) == 0 {
		// The version is already in the bucket WITHOUT its declaration
		// (immutable, so a same-version re-ship after the update meets the
		// 409) — name the whole fix here, not just the console half.
		return fmt.Errorf("ship: the console accepted this release but its response did not echo the capability block back — "+
			"the stored manifest carries no capabilities and must not be promoted: %s, then ship again under a new version", updateFirst)
	}
	var got *caps.Set
	if err := json.Unmarshal(echo.Capabilities, &got); err != nil || got == nil {
		return fmt.Errorf("ship: the console echoed a capability block this binary cannot read (%s): %s", strings.TrimSpace(string(echo.Capabilities)), updateFirst)
	}
	want, werr := json.Marshal(sent)
	have, herr := json.Marshal(got)
	if werr != nil || herr != nil || !bytes.Equal(want, have) {
		return fmt.Errorf("ship: the console stored a capability block that differs from the one this command sent — sent %s, stored %s. "+
			"The stored block is what boxes converge onto, so the release must not be promoted; update the console binary and ship again under a new version",
			want, have)
	}
	return nil
}

const shipSwapNoEcho = "ship: this console predates --swap and stored the release without it, so it would swap in overlap mode. Nothing was promoted. Upgrade the console, then ship under a new version"

// checkSwapEcho is checkCapabilitiesEcho's twin for the swap demand: a
// console from before the field accepts the ship and drops the demand, and a
// release stored without it swaps in overlap. Checked only when one was sent.
func checkSwapEcho(sent string, body []byte) error {
	if sent == "" {
		return nil
	}
	var echo struct {
		Swap string `json:"swap"`
	}
	if err := json.Unmarshal(body, &echo); err != nil || echo.Swap != sent {
		return errors.New(shipSwapNoEcho)
	}
	return nil
}

// checkAssetsEcho is checkSwapEcho's twin for the asset folders (copy row
// EAC-22): a console from before the field accepts the ship and stores a
// release that declares none, so nothing would be kept near visitors. Checked
// only when folders were sent; dropping an empty list loses nothing. The
// echo is the stored block, so the folders are compared as a set: a re-ship
// that named them in another order is answered with the first ship's order.
func checkAssetsEcho(sent []string, echoed *release.Assets) error {
	if len(sent) == 0 {
		return nil
	}
	if echoed == nil || !sameAssetPaths(sent, echoed.Paths) {
		return errors.New("this console is older than --assets and stored the release without your asset folders, so nothing would be kept near your visitors. nothing was promoted. update the console, then ship again under a new version.")
	}
	return nil
}

// sameAssetPaths reports whether two folder lists name the same folders,
// in any order. The grammar refuses duplicates, so a sorted compare is exact.
func sameAssetPaths(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// writeFilePart streams one local file into a multipart part named name, so
// a 30MiB artifact is read a chunk at a time rather than buffered whole
// before it starts crossing the wire.
func writeFilePart(mw *multipart.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	part, err := mw.CreateFormFile(name, filepath.Base(path))
	if err != nil {
		return err
	}
	_, err = io.Copy(part, f)
	return err
}

// ---- customer fleets (fleets.go's `carlos fleets` verbs + apps place) -----

// fleetPath builds one /api/cli/fleets/{account}... path — the fleets
// family's account-scoped door (internal/console/fleets.go), sibling to
// apiPath's /api/cli/apps/{account}/{app} shape but with no app segment: a
// fleet's identity is account + name, never account + app + anything. tail
// is a bare path (any fleet/label segments the caller needs already
// url.PathEscape'd into it) with no query string of its own — exactly
// apiPath's own contract, for the same reason: --account-id's exact=sqid
// switch is appended by plain concatenation below.
func fleetPath(a apiAcct, tail string) string {
	p := "/api/cli/fleets/" + url.PathEscape(a.Seg) + tail
	if a.Exact {
		p += "?exact=sqid"
	}
	return p
}

// apiFleetBox and apiFleetView are the wire shapes handleAPIFleetList and
// handleAPIFleetNew send (internal/console/fleets.go's fleetBoxView /
// fleetView) — deliberately distinct types from anything in internal/registry:
// this client never sees a token hash, only ever a label and a status.
type apiFleetBox struct {
	Label  string `json:"label"`
	Status string `json:"status"`
	Tags   string `json:"tags,omitempty"`
	// Draining is present for a box `carlos fleets drain` has begun
	// draining (managed fleets 1b).
	Draining bool `json:"draining,omitempty"`
}

type apiFleetView struct {
	Name   string        `json:"name"`
	Bucket string        `json:"bucket"`
	Boxes  []apiFleetBox `json:"boxes"`
	// SecretsKeyFP is the fleet's registered secrets key fingerprint and
	// StaleSecrets the count of its apps' sealed values that key cannot
	// open; both are absent from the wire for a fleet with no key, and the
	// count when nothing is stale.
	SecretsKeyFP string `json:"secrets_key_fp,omitempty"`
	StaleSecrets int    `json:"stale_secrets,omitempty"`
	// LabelsPaused is "paused" while the console has stopped moving the
	// fleet's instances between boxes because a box runs a release below
	// the floor (managed fleets 1b, rule 8), "unknown" when the console
	// could not read every box's report, and absent otherwise.
	LabelsPaused string `json:"labels_paused,omitempty"`
}

// fleetKeyStale is one app's line of the secrets key door's stale report:
// the sealed vars the fleet's key cannot open, Minted being the ones the
// console minted (internal/console's staleApp).
type fleetKeyStale struct {
	App    string   `json:"app"`
	Vars   []string `json:"vars"`
	Minted []string `json:"minted"`
}

// fleetKeyAnswer is the secrets key door's answer. Changed is false for the
// same key registered again. Stale is nil when the console could not list it
// after a registration that did commit (the key is registered; running the
// verb again reports it).
type fleetKeyAnswer struct {
	Fleet       string          `json:"fleet"`
	Fingerprint string          `json:"fingerprint"`
	Changed     bool            `json:"changed"`
	Stale       []fleetKeyStale `json:"stale"`
}

// errFleetKeyNoFleet is setFleetSecretsKey's answer to the door's bare 404:
// the fleet is not one of this account's.
var errFleetKeyNoFleet = errors.New("no such fleet")

// setFleetSecretsKey registers pub (base64, already parsed by the caller) as
// fleet's secrets key — `carlos fleets secrets-key`. The console computes the
// fingerprint itself and the answer carries it.
func (s *apiSession) setFleetSecretsKey(ctx context.Context, a apiAcct, fleet, pub string) (fleetKeyAnswer, error) {
	in := struct {
		Pubkey string `json:"pubkey"`
	}{pub}
	status, body, err := s.putJSON(ctx, fleetPath(a, "/"+url.PathEscape(fleet)+"/secrets-key"), in)
	if err != nil {
		return fleetKeyAnswer{}, err
	}
	if status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		if errors.Is(err, errMembershipNotFound) {
			return fleetKeyAnswer{}, errFleetKeyNoFleet
		}
		return fleetKeyAnswer{}, err
	}
	var res fleetKeyAnswer
	if err := json.Unmarshal(body, &res); err != nil {
		return fleetKeyAnswer{}, fmt.Errorf("fleets secrets-key: unreadable response: %w", err)
	}
	return res, nil
}

// createFleet mints one account-owned fleet record — `carlos fleets create`.
func (s *apiSession) createFleet(ctx context.Context, a apiAcct, name, bucket string) (apiFleetView, error) {
	in := struct {
		Name   string `json:"name"`
		Bucket string `json:"bucket"`
	}{name, bucket}
	status, body, err := s.postJSON(ctx, fleetPath(a, "/new"), in)
	if err != nil {
		return apiFleetView{}, err
	}
	if status != http.StatusOK {
		return apiFleetView{}, apiErrorFromBody(status, body)
	}
	var res struct {
		Fleet apiFleetView `json:"fleet"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return apiFleetView{}, fmt.Errorf("fleets create: unreadable response: %w", err)
	}
	return res.Fleet, nil
}

// listFleets asks the console for every fleet the caller's account owns —
// `carlos fleets ls`.
func (s *apiSession) listFleets(ctx context.Context, a apiAcct) ([]apiFleetView, error) {
	status, body, err := s.getJSON(ctx, fleetPath(a, ""))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Fleets []apiFleetView `json:"fleets"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("fleets ls: unreadable response: %w", err)
	}
	return res.Fleets, nil
}

// addFleetBox mints a box and its bearer token — `carlos fleets add-box`.
// The plaintext is in the return value exactly once; RunFleets prints it
// exactly once and it must never be logged or retried into a second print.
func (s *apiSession) addFleetBox(ctx context.Context, a apiAcct, fleet, label string) (token string, err error) {
	in := struct {
		Label string `json:"label"`
	}{label}
	status, body, err := s.postJSON(ctx, fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes"), in)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", apiErrorFromBody(status, body)
	}
	var res struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("fleets add-box: unreadable response: %w", err)
	}
	return res.Token, nil
}

// rotateFleetBoxToken mints a fresh token for a box that already exists —
// `carlos fleets rotate-token`. Per handleAPIFleetRotateBox's doc comment
// (internal/console/fleets.go): this refuses the box's NEXT dial-in attempt
// with the OLD token, but does NOT evict a channel that is already
// connected — a box whose credential may be compromised needs detach-box,
// not this. RunFleets repeats that warning in this verb's own output.
func (s *apiSession) rotateFleetBoxToken(ctx context.Context, a apiAcct, fleet, label string) (token string, err error) {
	status, body, err := s.postJSON(ctx,
		fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/rotate"), struct{}{})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", apiErrorFromBody(status, body)
	}
	var res struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("fleets rotate-token: unreadable response: %w", err)
	}
	return res.Token, nil
}

// tagFleetBox replaces a box's tag list IN FULL — `carlos fleets tag-box`.
// tags "" clears every tag; there is no merge form.
func (s *apiSession) tagFleetBox(ctx context.Context, a apiAcct, fleet, label, tags string) error {
	in := struct {
		Tags string `json:"tags"`
	}{tags}
	status, body, err := s.postJSON(ctx,
		fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/tags"), in)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// detachFleetBox flips a box to "detached" — the hard revocation rotation is
// not: the edge closes an already-connected channel too
// (handleAPIFleetDetachBox). `carlos fleets detach-box`. terminated confirms
// the box's machine is gone, which a box that has run instances needs
// (managed fleets 1b, rule 5).
func (s *apiSession) detachFleetBox(ctx context.Context, a apiAcct, fleet, label string, terminated bool) ([]string, error) {
	in := struct {
		Terminated bool `json:"terminated,omitempty"`
	}{terminated}
	status, body, err := s.postJSON(ctx,
		fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/detach"), in)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var out struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out.Warnings, nil
}

// drainFleetBox asks the console to move every instance off a box and give
// it no new ones: `carlos fleets drain`. A refusal names the apps whose
// instances have nowhere to go (handleAPIFleetDrainBox).
func (s *apiSession) drainFleetBox(ctx context.Context, a apiAcct, fleet, label string) error {
	status, body, err := s.postJSON(ctx,
		fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/drain"), struct{}{})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// place asks the console to repoint where app's routes — and its
// already-provisioned instances — should run: `carlos apps place`. target ""
// clears placement back to platform-served/unconstrained; any other value
// must be "fleet/<name>" naming a fleet the caller's own account owns
// (handleAPIPlace, internal/console/fleets.go).
func (s *apiSession) place(ctx context.Context, a apiAcct, app, target string) error {
	in := struct {
		Target string `json:"target"`
	}{target}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/place"), in)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// setBuildProbe stamps (or, with "", clears) an existing app's build-probe
// path — the path `carlos deploy` polls INSTEAD of the X-Carlos-Version
// header, which reports the adopted release rather than the running process.
//
// It returns what the console echoes back, which is what the store actually
// holds: this is the field the deploy watch trusts, so a write that silently
// failed has to be a loud error rather than a quiet lie. Same discipline the
// claim door's own echo has.
func (s *apiSession) setBuildProbe(ctx context.Context, a apiAcct, app, probe string) (string, error) {
	in := struct {
		BuildProbe string `json:"build_probe"`
	}{probe}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/build-probe"), in)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return "", fmt.Errorf("not found — either %s is not an app in this account, "+
				"or this console predates `carlos apps build-probe` (deploy a console built from current main)", app)
		}
		return "", apiErrorFromBody(status, body)
	}
	var out struct {
		BuildProbe string `json:"build_probe"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("apps build-probe: unreadable response: %w", err)
	}
	return out.BuildProbe, nil
}

// ---- service credentials (services.go's `carlos services` verbs) ---------

// servicePath builds one /api/cli/services/{account}... path — the service
// credential family's account-scoped door (internal/console/apiservices.go),
// the same sibling-of-apiPath shape fleetPath already established: identity
// here is account + (name or listing id), never account + app. tail is a
// bare path (any name/id segment the caller needs already
// url.PathEscape'd into it) with no query string of its own — exactly
// fleetPath's own contract, for the same reason: --account-id's exact=sqid
// switch is appended by plain concatenation below.
func servicePath(a apiAcct, tail string) string {
	p := "/api/cli/services/" + url.PathEscape(a.Seg) + tail
	if a.Exact {
		p += "?exact=sqid"
	}
	return p
}

// apiServiceView is one listed credential's wire shape — deliberately the
// same field set as serviceView (internal/console/apiservices.go): the
// listing id (a sha256 hex, never a secret), name, role, app/label scope,
// the created/rotated/last-used timestamps, and who minted it. There is
// deliberately no "revoked" field — the door only ever lists live rows.
type apiServiceView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Label    string `json:"label"`
	App      string `json:"app"`
	Created  string `json:"created"`
	Rotated  string `json:"rotated"`
	LastUsed string `json:"last_used"`
	MintedBy string `json:"minted_by"`
	// Rungs is a deploy credential's rungs, canonical order; empty for every
	// other role (the console never sends null).
	Rungs []string `json:"rungs"`
	// Commands is a run credential's granted command prefixes, each a list
	// of words; empty for every other role.
	Commands [][]string `json:"commands"`
	// CommandsUnreadable is a run row whose stored list the console cannot
	// read; it is refused at sign-in.
	CommandsUnreadable bool `json:"commands_unreadable"`
	// Scope is a team credential's scope name; empty for every other role.
	Scope string `json:"scope"`
}

// createService mints one account-owned service credential, optionally
// scoped to a single app — `carlos services create`. The plaintext secret is
// in the return value exactly once; RunServices prints it exactly once and
// it must never be logged or retried into a second print (only its hash is
// stored server-side, so there is no second copy to hand out later). doors
// is the sorted list of /api/cli/ patterns the granted role reaches
// (handleAPIServiceCreate's doorsFor) — read at print time, not
// hand-maintained here, so this client cannot drift from what the
// credential will actually be admitted to.
func (s *apiSession) createService(ctx context.Context, a apiAcct, name, role, app string, rungs []string, commands [][]string, scope string) (token string, doors []string, gotRungs []string, gotCommands [][]string, gotScope string, err error) {
	in := struct {
		Name     string     `json:"name"`
		Role     string     `json:"role"`
		App      string     `json:"app"`
		Rungs    []string   `json:"rungs,omitempty"`
		Commands [][]string `json:"commands,omitempty"`
		Scope    string     `json:"scope,omitempty"`
	}{name, role, app, rungs, commands, scope}
	status, body, err := s.postJSON(ctx, servicePath(a, ""), in)
	if err != nil {
		return "", nil, nil, nil, "", err
	}
	if status != http.StatusCreated {
		return "", nil, nil, nil, "", apiErrorFromBody(status, body)
	}
	var res struct {
		Token    string     `json:"token"`
		Doors    []string   `json:"doors"`
		Rungs    []string   `json:"rungs"`
		Commands [][]string `json:"commands"`
		Scope    string     `json:"scope"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		// The 201 already happened: the credential exists server-side and
		// its ONLY plaintext copy — never stored anywhere, only its hash is
		// — was in this unreadable body. Silence here would leave the
		// operator not knowing the mint even landed. Point at the one way
		// to recover a working secret for it.
		return "", nil, nil, nil, "", fmt.Errorf("services create %s: minted, but the response was unreadable (%v) — "+
			"the credential exists and its only plaintext copy is lost; check `carlos services ls` "+
			"and rotate it", name, err)
	}
	return res.Token, res.Doors, res.Rungs, res.Commands, res.Scope, nil
}

// listServices asks the console for every LIVE credential the caller's
// account owns — `carlos services ls`. Never a secret and never a hash;
// apiServiceView carries only what serviceView puts on the wire.
func (s *apiSession) listServices(ctx context.Context, a apiAcct) ([]apiServiceView, error) {
	status, body, err := s.getJSON(ctx, servicePath(a, ""))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Services []apiServiceView `json:"services"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("services ls: unreadable response: %w", err)
	}
	return res.Services, nil
}

// rotateService mints a fresh secret for a credential that already exists,
// addressed by NAME only (handleAPIServiceRotate takes no listing-id form) —
// `carlos services rotate`. This refuses the credential's NEXT call with the
// OLD secret but does not stop anything already in flight; a credential that
// may be compromised needs revokeService, not this. RunServices repeats that
// distinction in its own output, the way printFleetToken does for fleets.
func (s *apiSession) rotateService(ctx context.Context, a apiAcct, name string) (token string, err error) {
	status, body, err := s.postJSON(ctx, servicePath(a, "/"+url.PathEscape(name)+"/rotate"), struct{}{})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", apiErrorFromBody(status, body)
	}
	var res struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("services rotate: unreadable response: %w", err)
	}
	return res.Token, nil
}

// revokeService is the hard stop rotation is not: the credential's next call
// fails, whatever secret it holds — `carlos services revoke`, addressed by
// name or by listing id (serviceHandle, internal/console/apiservices.go).
//
// Idempotent server-side: an unknown name, an unknown id, an
// already-revoked credential and a live one all answer 200. matched is the
// field that says which it was (C41) — false means nothing was actually
// revoked, most often a typo'd name, and RunServices must never render that
// as plain success. This method's own signature deliberately deviates from
// the task brief's guessed `error`-only shape: the brief predates knowing
// the wire carries "matched" at all, and dropping that bit here would leave
// no way for the verb above to tell a real revoke from a no-op one.
func (s *apiSession) revokeService(ctx context.Context, a apiAcct, name string) (matched bool, err error) {
	status, body, err := s.postJSON(ctx, servicePath(a, "/"+url.PathEscape(name)+"/revoke"), struct{}{})
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, apiErrorFromBody(status, body)
	}
	var res struct {
		Matched bool `json:"matched"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return false, fmt.Errorf("services revoke: unreadable response: %w", err)
	}
	return res.Matched, nil
}

type apiAuthorizePlan struct {
	Version        string                      `json:"version"`
	ManifestDigest string                      `json:"manifest_digest"`
	Artifacts      map[string]release.Artifact `json:"artifacts"`
}

func (s *apiSession) authorizePlan(ctx context.Context, a apiAcct, app, version string) (apiAuthorizePlan, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/releases/"+version+"/authorize"))
	if err != nil {
		return apiAuthorizePlan{}, err
	}
	if status != http.StatusOK {
		return apiAuthorizePlan{}, apiErrorFromBody(status, body)
	}
	var p apiAuthorizePlan
	if err := json.Unmarshal(body, &p); err != nil || p.ManifestDigest == "" {
		return apiAuthorizePlan{}, fmt.Errorf("authorize: unreadable response")
	}
	return p, nil
}

func (s *apiSession) authorizeSign(ctx context.Context, a apiAcct, app, version, digest string) (already bool, err error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/releases/"+version+"/authorize"), map[string]string{"manifest_digest": digest})
	if err != nil {
		return false, err
	}
	if status == http.StatusConflict {
		return false, errors.New(fmt.Sprintf(updatewords.Text("settings.authorize.changed"), version))
	}
	if status != http.StatusOK {
		return false, apiErrorFromBody(status, body)
	}
	var res struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(body, &res)
	return res.Result == "already", nil
}

// instanceSetAssets turns one instance's asset copying on or off through the
// console (edge asset cache design §3.2): "on" follows the release's
// declaration, "off" catches nothing. The word is always sent, since the verb
// has no leave-it-alone spelling. A console older than the field answers 400
// "nothing to update" to a body of only this key, reported as exactly that.
func (s *apiSession) instanceSetAssets(ctx context.Context, a apiAcct, app, host string, on bool, messages ...string) (apiInstanceRecord, error) {
	word := "off"
	if on {
		word = "on"
	}
	in := struct {
		Assets  string `json:"assets"`
		Message string `json:"message,omitempty"`
	}{word, firstMutationMessage(messages)}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusBadRequest && strings.Contains(string(body), "nothing to update") {
			return apiInstanceRecord{}, fmt.Errorf("this console predates `carlos instances set-assets` (deploy a console built from current main)")
		}
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("set-assets: unreadable response: %w", err)
	}
	return out, nil
}

// instanceSetPages turns one instance's page caching on or off through the
// console, as instanceSetAssets does for asset copying. A console older than
// the field answers 400 "nothing to update" to a body of only this key,
// reported as EPC-5.
func (s *apiSession) instanceSetPages(ctx context.Context, a apiAcct, app, host string, on bool, messages ...string) (apiInstanceRecord, error) {
	word := "off"
	if on {
		word = "on"
	}
	in := struct {
		Pages   string `json:"pages"`
		Message string `json:"message,omitempty"`
	}{word, firstMutationMessage(messages)}
	status, body, err := s.patchJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), in)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusBadRequest && strings.Contains(string(body), "nothing to update") {
			return apiInstanceRecord{}, fmt.Errorf("this console predates `carlos instances set-pages` (deploy a console built from current main)")
		}
		return apiInstanceRecord{}, apiErrorFromBody(status, body)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("set-pages: unreadable response: %w", err)
	}
	return out, nil
}

// apiAssetsPurgeResult mirrors the purge door's reply (internal/console
// handleAPIAssetsPurge): one line per instance, and Complete true only when
// every write landed.
type apiAssetsPurgeResult struct {
	Instances []struct {
		Host  string `json:"host"`
		Gen   string `json:"gen"`
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"instances"`
	Complete bool `json:"complete"`
}

// apiAssetsStatus mirrors the status door's reply (assetStatusView).
type apiAssetsStatus struct {
	Instances []struct {
		Host         string   `json:"host"`
		Paths        []string `json:"paths"`
		Assets       string   `json:"assets"`
		Gen          string   `json:"gen"`
		PublishedGen string   `json:"published_gen"`
		PublishedAt  string   `json:"published_at"`
		// PublishedUnknown: the console could not read the edges files, so
		// the published columns are unknown, not empty. Absent from a
		// console that predates it.
		PublishedUnknown bool `json:"published_unknown"`
	} `json:"instances"`
	Truncated bool `json:"truncated"`
}

// assetsOlderConsole widens the byte-identical 404 of a console with no assets
// door the way restart does: the mux answers an old console, an unknown
// account and an app that is not there with the same bytes, so the message
// names all three, shortest fix first.
func assetsOlderConsole(status int, body []byte) error {
	if status == http.StatusNotFound {
		return fmt.Errorf("%w, or this console predates `carlos assets` "+
			"(deploy a console built from current main)", apiErrorFromBody(status, body))
	}
	return apiErrorFromBody(status, body)
}

// assetsPurge asks the console to draw a fresh asset generation for every
// instance of the app. The reply says per instance whether its write landed;
// a purge that stopped part way is a 200 with complete false, not an error.
func (s *apiSession) assetsPurge(ctx context.Context, a apiAcct, app string, messages ...string) (apiAssetsPurgeResult, error) {
	in := struct {
		Message string `json:"message,omitempty"`
	}{firstMutationMessage(messages)}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/assets/purge"), in)
	if err != nil {
		return apiAssetsPurgeResult{}, err
	}
	if status != http.StatusOK {
		return apiAssetsPurgeResult{}, assetsOlderConsole(status, body)
	}
	var res apiAssetsPurgeResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiAssetsPurgeResult{}, fmt.Errorf("assets purge: unreadable response: %w", err)
	}
	return res, nil
}

// assetsStatus reads each instance's folders, opt-out, generation and the
// generation its home published.
func (s *apiSession) assetsStatus(ctx context.Context, a apiAcct, app string) (apiAssetsStatus, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/assets"))
	if err != nil {
		return apiAssetsStatus{}, err
	}
	if status != http.StatusOK {
		return apiAssetsStatus{}, assetsOlderConsole(status, body)
	}
	var res apiAssetsStatus
	if err := json.Unmarshal(body, &res); err != nil {
		return apiAssetsStatus{}, fmt.Errorf("assets status: unreadable response: %w", err)
	}
	return res, nil
}

// apiEnvOwnership is what the three ownership doors answer (team-scoped
// credentials §5): the environment and scope acted on, and for adopt and
// fork the platform-managed keys left out.
type apiEnvOwnership struct {
	Environment string   `json:"environment"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Scope       string   `json:"scope"`
	Stripped    []string `json:"stripped"`
}

// envAdopt is `carlos env adopt`: POST .../environments/{name}/adopt.
func (s *apiSession) envAdopt(ctx context.Context, a apiAcct, app, environment, scope string) (apiEnvOwnership, error) {
	return s.envOwnership(ctx, apiPath(a, app, "/environments/"+url.PathEscape(environment)+"/adopt"), map[string]string{"scope": scope})
}

// envRelease is `carlos env release`: POST .../environments/{name}/release.
func (s *apiSession) envRelease(ctx context.Context, a apiAcct, app, environment string) (apiEnvOwnership, error) {
	return s.envOwnership(ctx, apiPath(a, app, "/environments/"+url.PathEscape(environment)+"/release"), map[string]string{})
}

// envFork is `carlos env fork`: POST .../environments/fork.
func (s *apiSession) envFork(ctx context.Context, a apiAcct, app, from, to, scope string) (apiEnvOwnership, error) {
	return s.envOwnership(ctx, apiPath(a, app, "/environments/fork"), map[string]string{"from": from, "to": to, "scope": scope})
}

func (s *apiSession) envOwnership(ctx context.Context, path string, in map[string]string) (apiEnvOwnership, error) {
	status, body, err := s.postJSON(ctx, path, in)
	if err != nil {
		return apiEnvOwnership{}, err
	}
	if status != http.StatusOK {
		return apiEnvOwnership{}, apiErrorFromBody(status, body)
	}
	var out apiEnvOwnership
	if err := json.Unmarshal(body, &out); err != nil {
		return apiEnvOwnership{}, fmt.Errorf("env: unreadable response: %w", err)
	}
	return out, nil
}

// setCopies uses the console's app-wide admission and echoes its requested count.
func (s *apiSession) setCopies(ctx context.Context, a apiAcct, app string, n int, message string) (int, error) {
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/copies"), struct {
		Copies  int    `json:"copies"`
		Message string `json:"message,omitempty"`
	}{n, message})
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, apiErrorFromBody(status, body)
	}
	var out apiCopies
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf(appsCopiesMismatch, n)
	}
	return out.Copies, nil
}

// The home console's link doors (internal/console/homelink.go) and the
// serving console's links read (internal/console/accountlinks.go), for
// `carlos link` and `carlos links` (link_cli.go). The wire shapes mirror
// homeLinkWire, homeLinkAppWire, homeLinkStartWire and linkWire; none of
// them carries the link credential.

// apiHomeLink is GET /api/cli/link.
type apiHomeLink struct {
	Linked     bool             `json:"linked"`
	Console    string           `json:"console"`
	Account    string           `json:"account"`
	Name       string           `json:"name"` // "" when the serving console could not be asked
	Box        string           `json:"box"`
	State      string           `json:"state"`
	Apps       []apiHomeLinkApp `json:"apps"`
	Revocation string           `json:"revocation"`
	// KeyRevocation is "pending" while the last rotation waits for the
	// serving console's hub to stop accepting the old key.
	KeyRevocation string            `json:"key_revocation"`
	ServingError  string            `json:"serving_error"`
	Start         *apiHomeLinkStart `json:"start"`
}

type apiHomeLinkApp struct {
	App         string `json:"app"`
	HomeAccount string `json:"home_account"`
	HomeApp     string `json:"home_app"`
	URL         string `json:"url"`
}

// apiHomeLinkStart is a link request the home console has not saved yet:
// "pending", or "failed" with the refusal it ended with.
type apiHomeLinkStart struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}

// apiLinkStarted is POST /api/cli/link/start's answer.
type apiLinkStarted struct {
	VerificationURI string `json:"verification_uri"`
	UserCode        string `json:"user_code"`
}

// apiLinkPublication is the publish and unpublish answers.
type apiLinkPublication struct {
	App string `json:"app"`
	URL string `json:"url"`
}

// apiLinkRemoved is DELETE /api/cli/link's answer: 200 {account, console,
// local}, or 202 {revocation: "pending", message} while the serving console
// has not cut the connection yet (Pending).
type apiLinkRemoved struct {
	Account string `json:"account"`
	Console string `json:"console"`
	Local   bool   `json:"local"`
	Message string `json:"message"`
	Pending bool   `json:"-"`
}

// apiLinkView and apiLinkViewApp are GET /api/cli/links/{account}.
type apiLinkView struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	CreatedBy  string           `json:"created_by"`
	CreatedAt  time.Time        `json:"created_at"`
	Reachable  *bool            `json:"reachable"` // nil: not known
	LastSeen   *time.Time       `json:"last_seen"` // nil: never seen
	Removing   bool             `json:"removing"`
	Revocation string           `json:"revocation"`
	Apps       []apiLinkViewApp `json:"apps"`
}

type apiLinkViewApp struct {
	App string `json:"app"`
	URL string `json:"url"`
}

// linkDecodeError is a complete 2xx answer this CLI could not decode: a
// console speaking another shape, which waiting will not change.
type linkDecodeError struct{ err error }

func (e *linkDecodeError) Error() string { return copyLinkUnreadable + ": " + e.err.Error() }
func (e *linkDecodeError) Unwrap() error { return e.err }

// decodeLinkAnswer reads a 2xx answer into out.
func decodeLinkAnswer(body []byte, out any) error {
	if err := json.Unmarshal(body, out); err != nil {
		return &linkDecodeError{err}
	}
	return nil
}

// homeLinkStart is POST /api/cli/link/start {"to", "name"}.
func (s *apiSession) homeLinkStart(ctx context.Context, to, name string) (apiLinkStarted, error) {
	var out apiLinkStarted
	status, body, err := s.postJSON(ctx, "/api/cli/link/start", map[string]string{"to": to, "name": name})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, decodeLinkAnswer(body, &out)
}

// homeLinkStatus is GET /api/cli/link. It hands back the status as
// getJSON gave it (0 when there was no answer; set beside an error for a
// console-moved redirect or a body that could not be read), so the
// create's wait can tell a hiccup from a refusal.
func (s *apiSession) homeLinkStatus(ctx context.Context) (apiHomeLink, int, error) {
	var out apiHomeLink
	status, body, err := s.getJSON(ctx, "/api/cli/link")
	if err != nil {
		return out, status, err
	}
	if status != http.StatusOK {
		return out, status, apiErrorFromBody(status, body)
	}
	return out, status, decodeLinkAnswer(body, &out)
}

// homeLinkPublish is POST /api/cli/link/publications {"account", "app",
// "name"}: 201 when published, 200 when it already was.
func (s *apiSession) homeLinkPublish(ctx context.Context, account, app, name string) (apiLinkPublication, error) {
	var out apiLinkPublication
	status, body, err := s.postJSON(ctx, "/api/cli/link/publications",
		map[string]string{"account": account, "app": app, "name": name})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return out, apiErrorFromBody(status, body)
	}
	return out, decodeLinkAnswer(body, &out)
}

// homeLinkUnpublish is DELETE /api/cli/link/publications/{name}.
func (s *apiSession) homeLinkUnpublish(ctx context.Context, name string) (apiLinkPublication, error) {
	var out apiLinkPublication
	status, body, err := s.deleteJSON(ctx, "/api/cli/link/publications/"+url.PathEscape(name))
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, decodeLinkAnswer(body, &out)
}

// apiLinkRotated is POST /api/cli/link/rotate's answer: {"rotated": true},
// with "revocation": "pending" and the serving console's address while that
// console's hub may still accept the old key.
type apiLinkRotated struct {
	Rotated    bool   `json:"rotated"`
	Revocation string `json:"revocation"`
	Console    string `json:"console"`
}

// homeLinkRotate is POST /api/cli/link/rotate.
func (s *apiSession) homeLinkRotate(ctx context.Context) (apiLinkRotated, error) {
	var out apiLinkRotated
	status, body, err := s.postJSON(ctx, "/api/cli/link/rotate", struct{}{})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, decodeLinkAnswer(body, &out)
}

// homeLinkRemove is DELETE /api/cli/link, with ?local=1 to forget the link
// here without asking the serving console.
func (s *apiSession) homeLinkRemove(ctx context.Context, local bool) (apiLinkRemoved, error) {
	var out apiLinkRemoved
	path := "/api/cli/link"
	if local {
		path += "?local=1"
	}
	status, body, err := s.deleteJSON(ctx, path)
	if err != nil {
		return out, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusAccepted:
		out.Pending = true
	default:
		return out, apiErrorFromBody(status, body)
	}
	return out, decodeLinkAnswer(body, &out)
}

// listLinks is GET /api/cli/links/{account} on the serving console.
func (s *apiSession) listLinks(ctx context.Context, a apiAcct) ([]apiLinkView, error) {
	p := "/api/cli/links/" + url.PathEscape(a.Seg)
	if a.Exact {
		p += "?exact=sqid"
	}
	status, body, err := s.getJSON(ctx, p)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var out struct {
		Links []apiLinkView `json:"links"`
	}
	if err := decodeLinkAnswer(body, &out); err != nil {
		return nil, err
	}
	return out.Links, nil
}
