// The open-ledger half of the status publisher: the discovery index the
// ledger pages navigate by, and the page assets they are rendered with.
// Everything here is DELIBERATELY beside the fleet pipeline, never inside
// it — BuildFleet/PublishFleet and their contract tests own status/fleet.json
// and the fleet viewer, and nothing in this file may change what those
// objects contain (TestPublishLedgersLeavesFleetKeysUntouched is the
// tripwire). Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md
// §4.3-§4.4.
package status

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// LedgerApp is one public app's row in the discovery index: who publishes,
// what they publish, and where the page for it lives. Nothing here is
// derived by listing a chain — Ledgers is the app's own manifest allowlist,
// verbatim, because a chain directory that exists in the bucket is not the
// same claim as a ledger the app chose to publish.
type LedgerApp struct {
	Account string   `json:"account"` // sqid
	App     string   `json:"app"`
	Title   string   `json:"title,omitempty"` // ≤120B, capped at the write door
	Ledgers []string `json:"ledgers"`         // the manifest's allowlist, verbatim
	Path    string   `json:"path"`            // "/ledgers/<sqid>/<app>/"
}

// LedgerIndex is status/ledgers-index.json, served at /ledgers/index.json.
// Schema is 1 and additive forever: anything written before a change must
// still parse.
type LedgerIndex struct {
	Schema      int         `json:"schema"`
	GeneratedAt time.Time   `json:"generated_at"`
	Self        string      `json:"self,omitempty"` // "<sqid>/<app>" — this deployment's own ledgers
	Apps        []LedgerApp `json:"apps"`
	Truncated   bool        `json:"truncated"` // caps hit; never silent
}

// ledgerIndexSchema is the published wire version. Bumping it is a breaking
// change to every published page in the field; adding a field is not.
const ledgerIndexSchema = 1

// Caps. The listing is delimiter-aware and only ever runs on the lease
// holder's 5-minute tick, but a bucket's account/app space is tenant-shaped,
// so it gets explicit ceilings rather than "surely not that many". Hitting
// one is announced in the published JSON (Truncated) AND in the log (naming
// the cap) — a silently short list would read as a complete one.
//
// maxIndexApps counts apps EXAMINED (one manifest Get each), not rows
// published. Apps with no manifest, or with public:false, are the expected
// shape in a tenant bucket — an account accruing chains privately — and each
// one still costs a Get. A cap on published rows would therefore bound
// nothing that matters: a bucket full of private apps would spend
// maxIndexAccounts x maxIndexAppsPerAccount = 131,072 Gets on a tick and
// report nothing truncated. This is a WORK cap.
const (
	maxIndexAccounts       = 512
	maxIndexAppsPerAccount = 256
	maxIndexApps           = 1024
)

// indexSegmentRe is the shape a bucket "directory" must have to be treated
// as an account or app name. Account sqids are alphanumeric and app names are
// release.ValidApp's lowercase words, so this is a superset of both and a
// hard floor under anything odd that ever lands in the ledgers/ prefix: the
// names here end up in a published path that a browser follows, so a
// directory nobody's write door created is skipped rather than rendered.
var indexSegmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

// dirName turns a ListDirs result ("ledgers/bab/") into its last segment
// ("bab"), reporting whether the name is one this index will carry.
func dirName(prefix, full string) (string, bool) {
	name := strings.TrimSuffix(strings.TrimPrefix(full, prefix), "/")
	if !indexSegmentRe.MatchString(name) {
		return "", false
	}
	return name, true
}

// BuildLedgerIndex walks the ledgers/ prefix two levels deep with the
// DELIMITER-AWARE door only — ListDirs("ledgers/") for accounts, then
// ListDirs per account for apps, then exactly one manifest Get per app. A
// flat List("ledgers/") would return every entry and blob of every chain in
// the deployment, which is the one call that turns a 5-minute tick into an
// incident on a bucket with a busy ledger; TestBuildLedgerIndexNeverFlat-
// ListsLedgersPrefix pins that it never happens.
//
// An app is listed only if its manifest reads, parses, and says public. A
// MISSING manifest is silent (an account can accrue chains privately — the
// console writes them whether or not anything is published); an unreadable
// or corrupt one is logged and skipped, the loadBoxes rule pointed at the
// ledger tree: one app's bad write must never take the whole index down.
// Only the root listing failing is fatal — that is the bucket, not one
// tenant.
//
// self is the operator's CARLOS_STATUS_LEDGER_APP ("<sqid>/<app>"), stamped
// through so the nav can mark this deployment's own ledgers; "" is a valid
// deployment shape.
func BuildLedgerIndex(ctx context.Context, s release.Store, now time.Time, self string) (*LedgerIndex, error) {
	accountDirs, err := s.ListDirs(ctx, "ledgers/")
	if err != nil {
		return nil, err
	}

	ix := &LedgerIndex{Schema: ledgerIndexSchema, GeneratedAt: now, Self: self, Apps: []LedgerApp{}}

	// Both listing implementations already answer in lexicographic order,
	// but the caps below TRUNCATE — so which apps get dropped would silently
	// depend on that undocumented property. Sorted here, explicitly, so a cap
	// keeps the same prefix of the same list on every tick and on every store.
	sort.Strings(accountDirs)
	if len(accountDirs) > maxIndexAccounts {
		log.Printf("status: ledgers: %d accounts under ledgers/ exceeds the maxIndexAccounts=%d cap; index truncated",
			len(accountDirs), maxIndexAccounts)
		ix.Truncated = true
		accountDirs = accountDirs[:maxIndexAccounts]
	}

	// examined counts manifest Gets spent, which is the work maxIndexApps
	// bounds — see the cap block above for why it is not len(ix.Apps).
	examined := 0

accounts:
	for _, accountDir := range accountDirs {
		account, ok := dirName("ledgers/", accountDir)
		if !ok {
			continue
		}
		appDirs, err := s.ListDirs(ctx, accountDir)
		if err != nil {
			// One account's listing failing is that account's problem, not
			// the index's — same skip-and-log rule as a corrupt manifest.
			log.Printf("status: ledgers: skipping account %s: list apps: %v", account, err)
			continue
		}
		sort.Strings(appDirs) // same reason as accountDirs above
		if len(appDirs) > maxIndexAppsPerAccount {
			log.Printf("status: ledgers: account %s has %d apps, exceeding the maxIndexAppsPerAccount=%d cap; index truncated",
				account, len(appDirs), maxIndexAppsPerAccount)
			ix.Truncated = true
			appDirs = appDirs[:maxIndexAppsPerAccount]
		}

		for _, appDir := range appDirs {
			app, ok := dirName(accountDir, appDir)
			if !ok {
				continue
			}
			if examined >= maxIndexApps {
				log.Printf("status: ledgers: reached the maxIndexApps=%d cap (apps examined) at %s/%s; index truncated",
					maxIndexApps, account, app)
				ix.Truncated = true
				break accounts
			}
			examined++
			m, err := ledger.ReadManifest(ctx, s, account, app)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue // no manifest: nothing was ever published here
				}
				log.Printf("status: ledgers: skipping %s/%s: unreadable manifest: %v", account, app, err)
				continue
			}
			if !m.Public {
				continue
			}
			// Never nil: the published "ledgers" is always an ARRAY so the
			// page can index it without a null guard. Contents stay the
			// manifest's own, in the manifest's own order.
			ledgers := m.Ledgers
			if ledgers == nil {
				ledgers = []string{}
			}
			ix.Apps = append(ix.Apps, LedgerApp{
				Account: account,
				App:     app,
				Title:   m.Title,
				Ledgers: ledgers,
				Path:    "/ledgers/" + account + "/" + app + "/",
			})
		}
	}

	// Deterministic output: the object is republished every 5 minutes, and an
	// order that depended on listing luck would churn the edge's cache and
	// make any diff an operator reads meaningless.
	sort.Slice(ix.Apps, func(i, j int) bool {
		if ix.Apps[i].Account != ix.Apps[j].Account {
			return ix.Apps[i].Account < ix.Apps[j].Account
		}
		return ix.Apps[i].App < ix.Apps[j].App
	})
	return ix, nil
}

// ledgerAssets is the fixed publish order for the ledger viewer, css before
// html — spelled out rather than derived from a directory walk, for the same
// reason pageAssets is (ReadDir order would flip it).
var ledgerAssets = []string{"ledgers.css", "ledgers.html"}

// PublishLedgers writes the ledger viewer and the index: assets first, index
// last (the same styles-before-data order PublishFleet uses, so a reader who
// fetches the index the instant after a publish can never load a page whose
// markup or stylesheet hasn't landed). Deliberately a SEPARATE function from
// PublishFleet — the fleet feed's contract tests and needle discipline own
// that one, and this must never be able to change what fleet.json contains.
// Every object goes through putOverwrite: all three keys are republished on
// every 5-minute pass, and release.Store's Put is CAS-only.
func PublishLedgers(ctx context.Context, s release.Store, ix *LedgerIndex) error {
	for _, name := range ledgerAssets {
		body, err := assetsFS.ReadFile("assets/" + name)
		if err != nil {
			return err
		}
		if err := putOverwrite(ctx, s, "status/"+name, body); err != nil {
			return err
		}
	}

	body, err := json.MarshalIndent(ix, "", "  ")
	if err != nil {
		return err
	}
	return putOverwrite(ctx, s, "status/ledgers-index.json", body)
}
