// The CLI's ledger API: the ONLY write path to ledgers/ from outside a
// box. Contributor machines hold no bucket credentials — the console
// performs the CAS append server-side and stamps the writer from the
// authenticated identity. Member-level, same gate as promote: publishing
// an app's ledger is ordinary member work.
//
// Every route here begins with apiAccountApp, so an unknown account and one
// the caller doesn't belong to are the same 404 on the WRITE doors too, and
// none of them consult the manifest's public flag — opt-in gates serving,
// not writing (spec §2.3).
//
// `publish` and `head` are effectively reserved ledger names: they are
// literal path segments in this API's URL space, and Go 1.22's mux prefers a
// literal segment over a {ledger} wildcard. ValidName allows both, so a
// ledger so named can still be written and read at its own sub-routes, but
// nothing in this API should ever grow a route where the two would collide.
// Acceptable: they are our own API's words.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §2.3.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// ledgerStoreTimeout bounds every store round trip these handlers make, the
// same 15s its siblings in apicli.go use: a wedged bucket must cost one
// request 15 seconds, not a console goroutine forever. Each handler derives
// its own context from the request's, so a client that hangs up still
// cancels immediately — this only adds a ceiling.
const ledgerStoreTimeout = 15 * time.Second

// ledgerWriteAllowed is the write budget every ledger WRITE door passes, in
// the same shape and with the same key as promote/rollback/new-account: the
// principal a write budget belongs to is the PERSON, not the terminal they
// happen to be typing on. The two GET doors below are unlimited, matching
// their read-only siblings (channels, apps).
func (s *Server) ledgerWriteAllowed(w http.ResponseWriter, addr string) bool {
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return false
	}
	return true
}

// ChainVerificationFailedMsg is the exact 500 body ledgerStoreError sends
// when errors.Is(err, ledger.ErrChain) — a chain that answered and answered
// wrong. Exported so the console-API CLIENT (apimode.go, which only ever
// sees this JSON body and never the typed Go error that produced it) can
// pin its own re-wrapping to the SAME string a producer/consumer test
// checks byte-for-byte, rather than two copies of this sentence drifting
// apart silently.
const ChainVerificationFailedMsg = "this ledger's chain failed verification — its stored bytes do not match what the chain claims"

// ledgerStoreError answers a failure that is NOT the caller's fault. Two
// things matter here. First, contention is retry-worthy and a broken bucket
// is not, so they must not share a status: a 503 tells a CLI to try again,
// a 500 tells it to stop. Second, the store's own error text — bucket names,
// key paths, AWS request ids — never reaches the client; it goes to the log,
// where the operator who can act on it will see it.
func (s *Server) ledgerStoreError(w http.ResponseWriter, what string, err error) {
	log.Printf("console: %s: %v", what, err)
	if errors.Is(err, ledger.ErrBusy) || errors.Is(err, release.ErrCASConflict) {
		jsonError(w, http.StatusServiceUnavailable,
			"the ledger is busy right now — try again in a moment")
		return
	}
	// The store answered and the answer was wrong. Still a 500 — it is not
	// the caller's fault and it is not retry-worthy — but a member reading
	// their own app's chain is entitled to know that this is corruption and
	// not an unreachable bucket, because the two need opposite reactions.
	// Named without a key, a sha or a bucket: the log above has those.
	if errors.Is(err, ledger.ErrChain) {
		jsonError(w, http.StatusInternalServerError, ChainVerificationFailedMsg)
		return
	}
	jsonError(w, http.StatusInternalServerError, "could not reach the ledger store")
}

func (s *Server) handleAPILedgerAppend(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	// Only the payload is read off the wire: there is no field on this
	// shape by which a caller could name a writer other than themselves.
	var in struct {
		Payload json.RawMessage `json:"payload"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, ledger.MaxPayload+8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, http.StatusRequestEntityTooLarge, "payload exceeds the 64 KiB cap")
			return
		}
		jsonError(w, http.StatusBadRequest, "malformed body — want {\"payload\": ...}")
		return
	}
	if len(in.Payload) == 0 {
		jsonError(w, http.StatusBadRequest, "missing payload")
		return
	}
	// The cap, checked HERE so an over-cap payload is the caller's 413 and
	// not swept into ledger.Append's generic error return below. A body
	// under MaxBytesReader's allowance can still carry an over-cap payload:
	// the reader bounds the request, this bounds the entry.
	if len(in.Payload) > ledger.MaxPayload {
		jsonError(w, http.StatusRequestEntityTooLarge, "payload exceeds the 64 KiB cap")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	a, err := ledger.Append(ctx, s.cfg.Releases, acct.Sqid, app, name, addr,
		in.Payload, time.Now)
	if err != nil {
		// Every caller-caused failure has been answered above — an invalid
		// name, a payload over the cap, a body that isn't JSON. What's left
		// is contention or a broken store, neither of which is the caller's
		// fault and neither of which they should read raw.
		s.ledgerStoreError(w, fmt.Sprintf("ledger append %s/%s/%s", acct.Sqid, app, name), err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(a)
}

func (s *Server) handleAPILedgerHead(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	b, _, err := s.cfg.Releases.Get(ctx, ledger.HeadKey(acct.Sqid, app, name))
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger head %s/%s/%s", acct.Sqid, app, name), err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// defaultLedgerPage is what a caller that names no limit gets. Small enough
// that the common read — "what did I append last?" — costs one page, and far
// enough under ledger.MaxWalk that asking for more is a deliberate act.
const defaultLedgerPage = 50

// handleAPILedgerEntries is the chain READ door: a bounded, resumable,
// VERIFYING walk back from HEAD (or from a cursor the caller was handed).
//
// It exists because accrual is idempotent only if a tool can see what it
// already appended, and those tools run on contributor machines with no
// bucket credentials (spec §2.3) — reading the chain object-by-object is not
// something they can do. Like head and list it is a read, so it takes the
// apiAccountApp gate and NO write budget: an exhausted write budget must not
// blind a caller to what it already wrote.
//
// Every entry returned has been re-hashed by ledger.Walk against the sha the
// chain claims for it, prefix-pinned to this ledger's own entries/, and
// checked to name this ledger. That is the whole point of routing the read
// through Walk rather than reading objects directly: a dedup decision made
// on unchecked bytes is not a dedup decision, and the manifest's public flag
// has nothing to do with it — it gates SERVING at the edge, never a member's
// own read.
func (s *Server) handleAPILedgerEntries(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	q := r.URL.Query()
	// Both halves of a cursor or neither. A key with no sha is a request for
	// bytes with nothing to check them against, which this API does not
	// serve; the CLI that sent one would otherwise get a walk it believes was
	// verified.
	from := ledger.Cursor{Key: q.Get("from"), SHA256: q.Get("from_sha256")}
	if (from.Key == "") != (from.SHA256 == "") {
		jsonError(w, http.StatusBadRequest,
			"from and from_sha256 go together — a key without the sha the chain claims for it cannot be checked")
		return
	}
	// ledger.Walk pins every key it follows to this ledger's own entries/,
	// and refuses one that isn't — but a cursor the CALLER typed is the
	// caller's mistake, not a broken bucket, and it deserves to be told so
	// rather than laundered into the 500 a store failure gets. (The same
	// refusal on a key the CHAIN supplied stays a 500: that one is
	// corruption, and there is nothing the caller can do about it.)
	if from.Key != "" && !strings.HasPrefix(from.Key, ledger.Prefix(acct.Sqid, app, name)+"entries/") {
		jsonError(w, http.StatusBadRequest, "from is not an entry key of this ledger")
		return
	}
	limit := defaultLedgerPage
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		// Refused, never clamped: the caller's next page depends on how many
		// entries this one held, so silently substituting a different limit
		// is how a paging loop comes to skip entries.
		if err != nil || n < 1 || n > ledger.MaxWalk {
			jsonError(w, http.StatusBadRequest,
				fmt.Sprintf("limit must be a whole number from 1 to %d", ledger.MaxWalk))
			return
		}
		limit = n
	}

	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	steps, next, err := ledger.Walk(ctx, ledger.StoreGetter(s.cfg.Releases),
		acct.Sqid, app, name, from, limit)
	// A chain that was never written, and a cursor naming an object that
	// isn't there, are the same bare 404 head gives for a missing HEAD —
	// byte-identical to apiAccountApp's own refusal, so this read door is no
	// more of a probe oracle than the write doors are.
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger entries %s/%s/%s", acct.Sqid, app, name), err)
		return
	}
	out := struct {
		Entries []ledger.Step  `json:"entries"`
		Next    *ledger.Cursor `json:"next"`
		Count   int            `json:"count"`
	}{Entries: steps, Count: len(steps)}
	// null, not a zero cursor: "the walk reached genesis" and "resume here"
	// must not be one value a client has to squint at.
	if next.Key != "" {
		c := next
		out.Next = &c
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// handleAPILedgerBlob takes raw bytes. It is rate-limited on the write
// budget and hard-bounded at 4 MiB by MaxBytesReader, and deliberately does
// NOT take ship's semaphore: a blob is 64× smaller than a ship's cap, so a
// bounded 4 MiB read is not the unbounded-buffer hazard shipSem exists for,
// and sharing that two-slot semaphore would let blob traffic starve the
// deploy path.
func (s *Server) handleAPILedgerBlob(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ledger.MaxBlob))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, http.StatusRequestEntityTooLarge, "blob exceeds the 4 MiB cap")
			return
		}
		jsonError(w, http.StatusBadRequest, "could not read the request body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	sha, err := ledger.PutBlob(ctx, s.cfg.Releases, acct.Sqid, app, name, body)
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger blob %s/%s/%s", acct.Sqid, app, name), err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"sha256": sha})
}

func (s *Server) handleAPILedgerList(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	m, err := ledger.ReadManifest(ctx, s.cfg.Releases, acct.Sqid, app)
	var manifest *ledger.Manifest
	switch {
	case err == nil:
		manifest = &m
	case errors.Is(err, os.ErrNotExist):
		// no manifest yet — null in the response
	default:
		s.ledgerStoreError(w, fmt.Sprintf("ledger manifest %s/%s", acct.Sqid, app), err)
		return
	}
	// The ledger names are the immediate child directories of the app's
	// prefix — one delimiter-aware listing, whose cost is the number of
	// chains rather than the total length of their histories. A flat List
	// here would walk every entry and every blob ever written under this
	// app just to learn a handful of names. Blobs live INSIDE a chain's
	// directory, so the children are exactly the chain names; ledgers.json
	// is a file at this level, and ListDirs never returns files.
	prefix := "ledgers/" + acct.Sqid + "/" + app + "/"
	dirs, err := s.cfg.Releases.ListDirs(ctx, prefix)
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger list %s/%s", acct.Sqid, app), err)
		return
	}
	var names []string
	for _, d := range dirs {
		n := strings.TrimSuffix(strings.TrimPrefix(d, prefix), "/")
		if n == "" {
			continue
		}
		names = append(names, n)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"manifest": manifest, "ledgers": names})
}

// maxLedgerTitle bounds Manifest.Title, the one member-supplied string on
// this API that is served verbatim to the public (ledgers.json, and from
// there whatever page renders it). 120 bytes is a display title's worth; the
// cap is here, at the write door, because that is the only place a bound
// holds for every reader that will ever fetch the object.
const maxLedgerTitle = 120

// maxLedgerCount bounds Manifest.Ledgers. Publishing is additive
// read-modify-write, which removed the implicit bound the 8 KiB request-body
// cap used to give when a publish stored the request's manifest wholesale:
// names now ACCUMULATE across calls, and ledgers.json is member-supplied
// content that is served publicly at the edge, held in the edge's in-memory
// cache, and scanned linearly on every single ledger request (the allowlist
// gate). 64 published chains per app is far past any real app and keeps that
// per-request scan trivially short. Like the title's cap, it lives at the
// write door, because that is the only place a bound holds for every reader
// that will ever fetch the object.
const maxLedgerCount = 64

// errTooManyLedgers is how the publish apply below REFUSES from inside
// ledger.UpdateManifest's CAS loop: the cap can only be judged against the
// stored set, which the loop may re-read, so the check has to live where the
// decision is made and travel back out as an error the handler recognises.
// Its text is the client-facing message — it names the cap and nothing else,
// so there is no path by which store internals reach a caller through it.
var errTooManyLedgers = fmt.Errorf("too many public ledgers (max %d)", maxLedgerCount)

// handleAPILedgerPublish is READ-MODIFY-WRITE, per ledger. The manifest is a
// SET of published ledgers accrued across separate publish calls, and the
// edge reads that set as an ALLOWLIST (internal/edge/status.go) — so a
// handler that stored the request's manifest wholesale would silently
// unpublish every chain the caller didn't name in this one call, while
// answering success. Hence:
//
//   - public:true  — add the named ledgers to the stored set (order kept, no
//     duplicates), set public, and replace the title only if the request
//     carries one. Publishing a second chain is not a request to erase the
//     app's title.
//   - public:false — remove the named ledgers. public flips off only when
//     the set empties, so unpublishing one of two chains leaves the other
//     serving. The title survives: unpublishing is not forgetting.
//
// The CAS is ledger.UpdateManifest's, which re-reads and re-applies on a
// lost race rather than re-putting a stale copy — two contributors
// publishing two chains at once must end with both published.
//
// The response is the RESULTING manifest, not an empty ack: the caller's
// request said what to change, and only the answer can say what is public
// now.
func (s *Server) handleAPILedgerPublish(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
		return
	}
	var in ledger.Manifest
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed manifest")
		return
	}
	for _, n := range in.Ledgers {
		if !ledger.ValidName(n) {
			jsonError(w, http.StatusBadRequest, "invalid ledger name "+n)
			return
		}
	}
	title := strings.TrimSpace(in.Title)
	if len(title) > maxLedgerTitle {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("title too long (max %d bytes)", maxLedgerTitle))
		return
	}

	// An unpublish against an app with no manifest is a no-op success: there
	// is nothing to take private, and conjuring a public:false manifest for
	// an app that never published one would be a write with no meaning.
	ctx, cancel := context.WithTimeout(r.Context(), ledgerStoreTimeout)
	defer cancel()
	if !in.Public {
		if _, err := ledger.ReadManifest(ctx, s.cfg.Releases, acct.Sqid, app); errors.Is(err, os.ErrNotExist) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(ledger.Manifest{})
			return
		}
	}

	m, err := ledger.UpdateManifest(ctx, s.cfg.Releases, acct.Sqid, app, func(m *ledger.Manifest) error {
		if in.Public {
			m.Public = true
			for _, n := range in.Ledgers {
				if !slices.Contains(m.Ledgers, n) {
					m.Ledgers = append(m.Ledgers, n)
				}
			}
			// The cap is checked HERE, on the manifest this attempt read, and
			// on the RESULT — not on the request. Only the stored set knows
			// how many names are already there, and UpdateManifest re-reads
			// and re-applies on a lost race, so a check made once outside
			// this closure could be stepped over by two publishers racing.
			// Refusing from inside aborts before the Put: nothing is written.
			if len(m.Ledgers) > maxLedgerCount {
				return errTooManyLedgers
			}
			if title != "" {
				m.Title = title
			}
			return nil
		}
		m.Ledgers = slices.DeleteFunc(m.Ledgers, func(n string) bool {
			return slices.Contains(in.Ledgers, n)
		})
		if len(m.Ledgers) == 0 {
			m.Public = false
		}
		return nil
	})
	// A refusal is the CALLER's fault and must not be laundered through
	// ledgerStoreError, which would log it and answer 500: this is the one
	// error out of UpdateManifest that a client can act on, and the only one
	// whose text is ours to show.
	if errors.Is(err, errTooManyLedgers) {
		jsonError(w, http.StatusBadRequest, errTooManyLedgers.Error())
		return
	}
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger publish %s/%s", acct.Sqid, app), err)
		return
	}
	// Flipping an app's ledgers public is exactly the kind of act the audit
	// trail exists for, and the ONLY one on this API that changes what the
	// world can see — the same trail promote, rollback and ship write to.
	// The line records the RESULTING state, which is what a reader of the
	// trail needs to know; the request alone would not say it.
	s.audit(acct, app, addr, "ledger-publish",
		"set ledgers public="+strconv.FormatBool(m.Public)+
			" ["+strings.Join(m.Ledgers, " ")+"] (cli)")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(m)
}
