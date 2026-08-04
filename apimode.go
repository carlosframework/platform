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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/milestones"
)

// apiSession is the resolved API mode: which console, as whom. console and
// address are carried for messages (Task 5's "logged in to X as Y" lines),
// not used by the calls below.
type apiSession struct {
	c       *consoleClient
	console string // origin, for messages
	address string
}

// resolveMode decides which mode the CLI is in. (nil, nil) means direct mode
// — the store env is set, and the caller proceeds exactly as it does today,
// straight against the bucket. A non-nil session means API mode: every call
// goes through the console named in the credential loggedInCredential
// resolved, as the address that credential belongs to.
//
// consoleFlag is the verb's -console value ("" meaning "the only one" —
// pick's ordinary disambiguation rule, unchanged here).
//
// An explicit -console alongside either store env is refused outright
// (design ruling, review round 2026-08-03) rather than silently winning as
// direct mode: the spec's "the two modes never mix in one invocation" intent
// (§1) would otherwise be violated invisibly — someone who typed -console
// meaning it gets bucket access instead, with no signal that their flag was
// ignored. A BARE env with no -console still wins silently, unchanged: that
// half of §1 (operators, CI, box-side scripts) is deliberately untouched.
func resolveMode(consoleFlag string) (*apiSession, error) {
	bucketSet := os.Getenv("CARLOS_DEPLOYMENT_BUCKET") != ""
	dirSet := os.Getenv("CARLOS_DEPLOYMENT_DIR") != ""
	if consoleFlag != "" && (bucketSet || dirSet) {
		return nil, errors.New("-console conflicts with CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR " +
			"— unset the env to use the console, or drop -console")
	}
	if bucketSet || dirSet {
		return nil, nil
	}
	cred, err := loggedInCredential(consoleFlag)
	if err != nil {
		// loggedInCredential's own errors already name their own fix (log in
		// to the right console, re-log in, disambiguate with -console) —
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
				return nil, fmt.Errorf("the credential for %s expired — run: carlos auth login -console %s",
					expired.Console, expired.Console)
			}
			return nil, fmt.Errorf("no deployment target configured: " +
				"set CARLOS_DEPLOYMENT_BUCKET (or CARLOS_DEPLOYMENT_DIR) for direct bucket access, " +
				"or run carlos auth login -console <url> to work through a console")
		}
		return nil, err
	}
	return &apiSession{
		c:       newConsoleClient(cred.Console, cred.Token),
		console: cred.Console,
		address: cred.Address,
	}, nil
}

// noCredentialsMsg is (*credentialFile).pick's exact wording (auth.go) for
// "no -console given (and no CARLOS_CONSOLE either) and there is nothing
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
const noCredentialsMsg = "not logged in — run: carlos auth login -console <url>"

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
}

// apiPromoteResult and apiShipResult carry the one fact Task 5 needs to
// print a parity message: whether the console did nothing because the
// request already matched what's live (a promote of a version already on
// that channel; a re-ship of bytes already shipped under that version).
// Every other field of the console's response (rung names, artifact
// hashes) is deliberately not modelled here — the CLI already knows the
// version/channel it asked for and prints those, never the server's echo of
// them.
type apiPromoteResult struct {
	NoOp bool
}

type apiShipResult struct {
	NoOp bool
}

// apiPath builds one /api/cli/apps/{account}/{app}/... path. account is
// passed through verbatim (sqid or name, exactly what -account carried,
// default "ops") — the console resolves it against the caller's own
// memberships; this client must never resolve it against a local registry.
func apiPath(account, app, tail string) string {
	return "/api/cli/apps/" + url.PathEscape(account) + "/" + url.PathEscape(app) + tail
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
	return errors.New("not found: check -account and -app, and that your token's address is a member")
}

// chainVerificationFailedMsg IS ledger.ChainVerificationFailedMsg — not a
// second copy of the sentence, but the same constant expression, so a
// producer/consumer drift is a compile error rather than a silently
// unmatched string comparison at runtime. This client never sees the
// server's typed error, only the JSON body it sent back, so string-matching
// this one known message is the only way to bridge the boundary: it lets
// apiErrorFromBody re-wrap the message with ledger.ErrChain, so every
// console-API caller downstream (starting with `carlos ledger check`'s
// unknown-line wording) can tell chain corruption from an unreachable
// console the same way a direct-Walk caller (ledger verify) already can,
// via errors.Is.
//
// It reads from internal/ledger rather than internal/console (Plan 4 Task 1):
// the console package is the whole web server, and this CLI imported it for
// this sentence and nothing else.
const chainVerificationFailedMsg = ledger.ChainVerificationFailedMsg

// chainVerificationFailedErr wraps chainVerificationFailedMsg with
// ledger.ErrChain the way noLedgerHeadErrWithName (above) wraps
// errNoLedgerHead: Error() is exactly the console's own wording, with no
// extra tail appended — a bare fmt.Errorf("%w") here would give every
// ledger verb a duplicated "...: ledger: chain integrity failure" suffix on
// top of a sentence that already says the chain failed verification.
// Unwrap() is what makes errors.Is(err, ledger.ErrChain) true past the HTTP
// boundary.
type chainVerificationFailedErr struct{}

func (chainVerificationFailedErr) Error() string { return chainVerificationFailedMsg }
func (chainVerificationFailedErr) Unwrap() error { return ledger.ErrChain }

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
		if e.Error == chainVerificationFailedMsg {
			return chainVerificationFailedErr{}
		}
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
	return s.getJSONLimit(ctx, path, 1<<20)
}

// getJSONLimit is getJSON with the response ceiling named by the caller. The
// 1 MiB every summary door reads under is plenty for a channel list or a
// manifest and nowhere near enough for a page of chain entries, and a body
// cut short by a limit decodes as a parse error rather than as the
// truncation it is — so the one door that can legitimately answer with
// megabytes says so explicitly instead of the ceiling being a surprise.
func (s *apiSession) getJSONLimit(ctx context.Context, path string, max int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.c.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, max))
	if err != nil {
		return res.StatusCode, nil, err
	}
	return res.StatusCode, body, nil
}

// postJSON runs one JSON POST and hands back the status and raw body
// without interpreting a non-200 as an error itself. Unlike
// (*consoleClient).do, which keeps only a bare "error" string, promote and
// rollback need the FULL body on a stable refusal — its console_url would
// otherwise be discarded before the caller ever sees it.
func (s *apiSession) postJSON(ctx context.Context, path string, in any) (int, []byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.c.base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	return res.StatusCode, body, nil
}

// stableRefusal decodes handleAPIPromote/handleAPIRollback's 403 shape
// ({"error", "console_url"}) and, when it matches, returns the error the
// caller should see: the console's own refusal text plus where to finish
// the job — a passkey step-up has no bearer-token equivalent, so stable
// promotion/rollback always ends here, never on this machine.
func stableRefusal(status int, body []byte) (error, bool) {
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

// promote asks the console to promote version onto channel. The response's
// "result" is the one field read here — "noop" when the ladder already had
// this version on this channel — because everything else the response
// carries (RUNG names in From/To) is not what the caller prints: the CLI
// already knows the version/channel it asked for and prints those, never
// res.From/res.To.
func (s *apiSession) promote(ctx context.Context, account, app, version, channel string) (apiPromoteResult, error) {
	in := struct {
		Version string `json:"version"`
		Channel string `json:"channel"`
	}{version, channel}
	status, body, err := s.postJSON(ctx, apiPath(account, app, "/promote"), in)
	if err != nil {
		return apiPromoteResult{}, err
	}
	if status == http.StatusOK {
		var res struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			return apiPromoteResult{}, fmt.Errorf("promote: unreadable response: %w", err)
		}
		return apiPromoteResult{NoOp: res.Result == "noop"}, nil
	}
	if refErr, ok := stableRefusal(status, body); ok {
		return apiPromoteResult{}, refErr
	}
	return apiPromoteResult{}, apiErrorFromBody(status, body)
}

// rollback asks the console to roll channel back to its previous version.
// There is no noop case for a rollback — it either has a previous version to
// land on (409 if not) or it doesn't — so this stays error-only.
func (s *apiSession) rollback(ctx context.Context, account, app, channel string) error {
	in := struct {
		Channel string `json:"channel"`
	}{channel}
	status, body, err := s.postJSON(ctx, apiPath(account, app, "/rollback"), in)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if refErr, ok := stableRefusal(status, body); ok {
		return refErr
	}
	return apiErrorFromBody(status, body)
}

// channels reads one app's channel ladder through the console.
func (s *apiSession) channels(ctx context.Context, account, app string) ([]apiChannel, error) {
	status, body, err := s.getJSON(ctx, apiPath(account, app, "/channels"))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Channels []struct {
			Channel    string `json:"channel"`
			Version    string `json:"version"`
			PromotedAt string `json:"promoted_at"`
			Rung       string `json:"rung"`
			Error      string `json:"error"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("channels: unreadable response: %w", err)
	}
	out := make([]apiChannel, len(res.Channels))
	for i, ch := range res.Channels {
		out[i] = apiChannel{
			Channel: ch.Channel, Version: ch.Version,
			PromotedAt: ch.PromotedAt, Rung: ch.Rung, Err: ch.Error,
		}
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
func (s *apiSession) ledgerAppend(ctx context.Context, account, app, name string, payload json.RawMessage) (ledger.Appended, error) {
	var out ledger.Appended
	status, body, err := s.postJSON(ctx, apiPath(account, app, "/ledgers/"+url.PathEscape(name)+"/append"),
		map[string]json.RawMessage{"payload": payload})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, json.Unmarshal(body, &out)
}

// errNoLedgerHead is the sentinel behind every "nothing appended yet" 404 the
// read door gives back — an unknown LEDGER under an app the caller does
// belong to, which is a different, much more common case than "check
// -account and -app" and deserves a dedicated answer rather than
// apiErrorFromBody's generic membership text. Producers (ledgerHead,
// ledgerEntries, via noLedgerHeadErr) fold the ledger name into the
// user-visible text while staying errors.Is-matchable against this sentinel
// through Unwrap; consumers use errors.Is rather than comparing error
// strings.
var errNoLedgerHead = errors.New("no ledger yet for this app")

// noLedgerHeadErrWithName is errNoLedgerHead named for one ledger. Its
// Error() text is exactly what every caller printed before the sentinel
// existed ("no %q ledger yet for this app"); Unwrap lets
// errors.Is(err, errNoLedgerHead) match without that text growing a
// duplicated tail.
type noLedgerHeadErrWithName struct{ name string }

func (e noLedgerHeadErrWithName) Error() string {
	return fmt.Sprintf("no %q ledger yet for this app", e.name)
}

func (e noLedgerHeadErrWithName) Unwrap() error { return errNoLedgerHead }

func noLedgerHeadErr(name string) error {
	return noLedgerHeadErrWithName{name: name}
}

// ledgerHead reads name's HEAD.json through the console. Its 404 is answered
// with a dedicated message rather than apiErrorFromBody's generic membership
// text: an unknown LEDGER under an app the caller does belong to is a
// different, much more common case ("nothing appended yet") than "check
// -account and -app", and deserves to say so.
func (s *apiSession) ledgerHead(ctx context.Context, account, app, name string) (ledger.Head, error) {
	var out ledger.Head
	status, body, err := s.getJSON(ctx, apiPath(account, app, "/ledgers/"+url.PathEscape(name)+"/head"))
	if err != nil {
		return out, err
	}
	if status == http.StatusNotFound {
		return out, noLedgerHeadErr(name)
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	return out, json.Unmarshal(body, &out)
}

// ledgerPage is one answer from the chain read door: entries newest first,
// the cursor to resume from (nil at genesis — a POINTER, so "the walk
// reached the end" is not the same value as a zero cursor a caller might
// have built themselves), and how many entries came back.
//
// raw is the response's verbatim bytes, kept so `ledger log -json` can print
// what the console actually said instead of a re-marshal of this struct. A
// re-marshal would silently drop any field a newer console adds — and the
// whole point of a script-facing flag is that the script sees the wire.
type ledgerPage struct {
	Entries []ledger.Step  `json:"entries"`
	Next    *ledger.Cursor `json:"next"`
	Count   int            `json:"count"`
	raw     []byte
}

// ledgerEntriesMax bounds the read door's response body. Every other JSON
// answer this client reads is a summary; a chain page is CONTENT, so
// getJSON's 1 MiB ceiling would silently truncate a page of large payloads
// into an "unreadable response".
//
// It is derived from ledger.MaxWalkBytes rather than from MaxWalk×MaxPayload
// because the SERVER now pages by that budget: 200 entries at the payload
// cap can no longer come back in one response, and a client ceiling of
// ~13 MiB would be a buffer sized for a body the door will never send.
// Plus 1 MiB for the JSON envelope — keys, shas and the one entry that is
// allowed to cross the budget because a page must always make progress.
const ledgerEntriesMax = ledger.MaxWalkBytes + 1<<20

// ledgerEntries reads one bounded, VERIFIED page of a chain through the
// console — the read door accrual tools dedup against. Both halves of the
// cursor travel or neither: the console refuses a key with no sha, because
// bytes with nothing to check them against are exactly what that walk never
// returns.
//
// A 404 is answered like ledgerHead's, with the ledger-shaped message rather
// than apiErrorFromBody's generic membership text: an unwritten chain under
// an app the caller does belong to is the common case here, and it is the
// one an accrual tool must be able to read as "nothing appended yet".
func (s *apiSession) ledgerEntries(ctx context.Context, account, app, name string,
	from ledger.Cursor, limit int) (ledgerPage, error) {
	q := url.Values{}
	if from.Key != "" || from.SHA256 != "" {
		q.Set("from", from.Key)
		q.Set("from_sha256", from.SHA256)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := apiPath(account, app, "/ledgers/"+url.PathEscape(name)+"/entries")
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	status, body, err := s.getJSONLimit(ctx, path, ledgerEntriesMax)
	if err != nil {
		return ledgerPage{}, err
	}
	if status == http.StatusNotFound {
		return ledgerPage{}, noLedgerHeadErr(name)
	}
	if status != http.StatusOK {
		return ledgerPage{}, apiErrorFromBody(status, body)
	}
	var out ledgerPage
	if err := json.Unmarshal(body, &out); err != nil {
		return ledgerPage{}, fmt.Errorf("ledger entries: unreadable response: %w", err)
	}
	out.raw = body
	return out, nil
}

// ledgerEntriesFunc adapts ledgerEntries into milestones.EntriesFunc — the
// seam that lets the milestones package's SeenIDs walk a whole chain
// through the console's read door without importing apiSession, which lives
// in this package (main) and can't be imported by internal/ledger/milestones
// without a cycle.
//
// A 404 becomes an empty page with no more pages ONLY when it answers the
// very FIRST request of a walk (from is the zero cursor): that is the
// unwritten-chain case, matching every other read-door caller in this file
// (ledgerHead, runLedgerRoadmapPublish's own head check). A 404 on any
// LATER page — from naming a cursor the previous page handed back — is a
// hard error, never silently treated as "the chain ends here".
// The console only 404s an in-progress walk if the cursor's object went
// missing (ledger.Walk wraps os.ErrNotExist) or the route itself vanished
// out from under it (a stale console: adoption swaps a symlink without
// restarting a long-running process) — both are exactly the "chain we
// cannot fully account for" case Idempotency #1 forbids silently deduping
// against. Even the first-page case isn't fully trusted here on its
// own — ledgerScan below cross-checks the walked count against HEAD's own
// count, which is what catches a stale console 404ing on page one too.
func (s *apiSession) ledgerEntriesFunc(account, app, name string) milestones.EntriesFunc {
	return s.ledgerPageFunc(account, app, name, ledger.Cursor{})
}

// ledgerPageFunc is the same adapter with the tolerated-404 case pinned to
// an explicit SEED — the one cursor a given walk starts from. For a walk
// that starts at the zero cursor (ledgerEntriesFunc above) that is the
// unwritten-chain case; for ledgerScan, which seeds from HEAD's own cursor,
// it is the stale-console case, and the count cross-check below turns it
// into an error naming both counts rather than the vaguer mid-walk one.
// Every OTHER page's 404 stays a hard error either way.
func (s *apiSession) ledgerPageFunc(account, app, name string, seed ledger.Cursor) ledger.PageFunc {
	return func(ctx context.Context, from ledger.Cursor, limit int) ([]ledger.Step, *ledger.Cursor, error) {
		page, err := s.ledgerEntries(ctx, account, app, name, from, limit)
		if err != nil {
			if errors.Is(err, errNoLedgerHead) && from == seed {
				return nil, nil, nil
			}
			if errors.Is(err, errNoLedgerHead) {
				return nil, nil, fmt.Errorf("ledger %s: entries door 404d mid-walk resuming from %s — the chain is unreadable past this point, not empty", name, from.Key)
			}
			return nil, nil, err
		}
		return page.Entries, page.Next, nil
	}
}

// ledgerScan is THE accrual chain-scan helper (the "chain-scan helper on
// apiSession" this package's callers use instead of walking a chain
// themselves): it reads HEAD, then walks the whole chain FROM HEAD'S OWN
// CURSOR, hands every entry to visit, and refuses to trust the walk unless
// it accounted for exactly as many entries as that HEAD claimed.
//
// Seeding from the cursor rather than the zero cursor is what makes the
// count check honest. The zero cursor means "start at whatever HEAD says
// NOW", so a chain that grew between the HEAD read and the walk would be
// walked from a NEWER head, account for more entries than the HEAD it is
// checked against claimed, and be refused with "the chain read is
// incomplete" — about a read that was, if anything, too complete.
//
// Both checks matter and neither alone is enough:
//   - No HEAD at all means genuinely nothing has been appended — the ONLY
//     case that skips the walk and visits nothing.
//   - HEAD present but the walk comes up short (a stale console whose
//     /entries route 404s even on page one, or a page that broke partway)
//     is a hard error naming both counts — never a partial scan. Dedup
//     against a partial scan re-appends everything older than the break,
//     which is the exact duplicate-append accrual exists to prevent.
//
// visit sees entries newest-first and may accumulate whatever the feed
// dedups on: a set of ids (milestones), a set of periods (carbon), the head
// snapshot (contributors). What it accumulates is only safe to use if this
// function returns nil.
func (s *apiSession) ledgerScan(ctx context.Context, account, app, name string, maxWalk int,
	visit func(ledger.Step) error) error {
	head, err := s.ledgerHead(ctx, account, app, name)
	if err != nil {
		if errors.Is(err, errNoLedgerHead) {
			return nil
		}
		return err
	}
	from := ledger.Cursor{Key: head.HeadKey, SHA256: head.HeadSHA256}
	walked, err := ledger.ScanAll(ctx, s.ledgerPageFunc(account, app, name, from), from, maxWalk, visit)
	if err != nil {
		return err
	}
	if walked != head.Count {
		return fmt.Errorf("ledger %s: walked %d entries but HEAD claims %d — the chain read is incomplete, refusing to dedup against a partial scan", name, walked, head.Count)
	}
	return nil
}

// ledgerSeenIDs is milestones' shape of that scan: the set of payload ids,
// with the empty-id refusal that is milestones' own (an entry it cannot
// identify is an entry it cannot dedup). Everything else — paging, the
// maxWalk bound, the HEAD cross-check, the no-partial-state guarantee —
// belongs to ledgerScan and milestones.SeenIDs' visit.
func (s *apiSession) ledgerSeenIDs(ctx context.Context, account, app, name string, maxWalk int) (map[string]bool, error) {
	seen := map[string]bool{}
	if err := s.ledgerScan(ctx, account, app, name, maxWalk, milestones.CollectID(seen)); err != nil {
		return nil, err
	}
	return seen, nil
}

// ledgerList reads an app's ledger names and its publish manifest through
// the console. The raw body is handed back rather than a decoded struct:
// {"manifest": Manifest|null, "ledgers": [...]} is the caller's shape to
// interpret (a null manifest means "never published" — a caller-side zero
// value would erase that distinction), and the CLI print path decodes it
// itself right where it decides what to show a human.
func (s *apiSession) ledgerList(ctx context.Context, account, app string) ([]byte, error) {
	status, body, err := s.getJSON(ctx, apiPath(account, app, "/ledgers"))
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
func (s *apiSession) ledgerPublish(ctx context.Context, account, app string, m ledger.Manifest) (ledger.Manifest, error) {
	status, body, err := s.postJSON(ctx, apiPath(account, app, "/ledgers/publish"), m)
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
func (s *apiSession) ledgerBlob(ctx context.Context, account, app, name string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.c.base+apiPath(account, app, "/ledgers/"+url.PathEscape(name)+"/blobs"), bytes.NewReader(body))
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

// shipTimeout bounds ship's own context — generous on purpose. The console
// gives itself up to 10 minutes to read the request body and 2 minutes to
// store it (internal/console/apicli.go), well past the 30s absolute Timeout
// the JSON verbs' shared client carries; ship must never inherit that 30s
// cap (doMultipart, auth.go, uses its own client for exactly this reason),
// but it still needs SOME bound of its own rather than running forever.
const shipTimeout = 15 * time.Minute

// ship uploads one release's artifacts as a multipart POST: the meta part
// ({"version","kind"}) first, then one file part per entry in files (partName
// -> local path), in map-key-sorted order — sorted so the wire bytes are
// deterministic, since Go's map iteration order is not.
func (s *apiSession) ship(ctx context.Context, account, app, version, kind string, files map[string]string) (apiShipResult, error) {
	ctx, cancel := context.WithTimeout(ctx, shipTimeout)
	defer cancel()

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	status, body, err := s.c.doMultipart(ctx, apiPath(account, app, "/releases"), func(mw *multipart.Writer) error {
		metaJSON, err := json.Marshal(struct {
			Version string `json:"version"`
			Kind    string `json:"kind"`
		}{version, kind})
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
	case http.StatusCreated:
		return apiShipResult{NoOp: false}, nil
	case http.StatusOK:
		return apiShipResult{NoOp: true}, nil
	default:
		return apiShipResult{}, apiErrorFromBody(status, body)
	}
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
