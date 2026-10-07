# Temporary Static Sites Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a member create a whole app that is static, platform-hosted, named `tmp-<label>`, expires into the Trash on its own and is purged 3 days later, with `carlos deploy --temporary`, `carlos apps ttl|keep|list`, and a console that alone decides every transition.

**Architecture:** All lifecycle state lives in four new columns on the console's `apps` table (`expires_at`, `restoring`, `purge_after`, `purge_for`). Nothing new is written to the bucket beyond the existing trash marker, and boxes change nothing. Every transition runs under a per-app mutex in the console process and settles the row against the bucket marker first (`settleApp`). A 5-minute console pass (`expirypass.go`) expires due apps through the ordinary trash path and early-purges through a new `release.PurgeAppIfTrashedAt`, which only acts when the marker's clock matches the decision recorded in the row. The `tmp-` namespace is reserved at every door that can create a name, so a temporary app's expiry can only drop routes a temporary app created.

**Tech Stack:** Go 1.26, `net/http` 1.22 mux patterns, SQLite via `modernc.org/sqlite`, `release.Store` (S3 or `DirStore`), html/template.

**Spec:** `docs/superpowers/specs/2026-09-25-temporary-static-sites-design.md` (rev 9, approved 2026-09-26). §1 rulings are fixed. §§10-17 explain why each mechanism exists. Read the spec before each task; this plan argues from it.

## Global Constraints

- **Copy review.** Every user-facing string (CLI output, flag help, usage text, API error text, console HTML, flash messages, audit detail shown on the Activity tab, `docs/site/cli.md` prose) goes through the `copy-review` skill before it is written into code. Each such string is marked `// COPY-REVIEW <id>` in this plan (`<!-- COPY-REVIEW <id> -->` in templates, `(COPY-REVIEW <id>)` in prose for docs and usage text). Task 0 collects them all for one review before any task that ships them. Where the approved text differs from the draft shown here, the approved text wins, verbatim. The markers are plan annotations: do not carry them into the code, templates or docs. Tests assert on command names, app names and dates, never on a whole sentence, so an approved rewording does not break them. Operator log lines (`log.Printf`) are not copy and are not marked. Existing strings a task moves without changing are not new copy.
- **House voice.** No em dashes in new copy. Use a full stop and a new sentence instead, lower case where the sentence continues a CLI line. Plain, direct sentences. Existing strings this plan does not touch keep their current wording.
- **Testing in the sandbox.** Run Go with `GOCACHE=$TMPDIR/gocache` exported on the same command line, every time (the environment does not carry it between commands), e.g. `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestX' -count=1`. Tests that open unix sockets (the root package's `carlos` subprocess tests) also need `TMPDIR=/tmp/g` (create it first with `mkdir -p /tmp/g`), e.g. `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestX' -count=1`. If the toolchain reports "read-only file system", the command needs the sandbox disabled (AGENTS.md "Sandbox note").
- **Cross-compile gate.** CI builds darwin, windows and linux-arm64 (`.amadan/ci.d/20-cross`). Nothing in this plan is linux-only; do not introduce a syscall or a linux-only type. Before the final commit run `GOOS=darwin GOCACHE=$TMPDIR/gocache go build ./... && GOOS=windows GOCACHE=$TMPDIR/gocache go build ./...`.
- **Full gate before landing.** `GOCACHE=$TMPDIR/gocache go build ./...`, `GOCACHE=$TMPDIR/gocache go vet ./...`, `gofmt -l .` (must print nothing), and `GOCACHE=$TMPDIR/gocache go test ./... -count=1`.
- **Branch and landing.** Work happens on a branch and lands through `amadan branch merge` on the amadan forge (`carlos/platform` on amadan.net), never a direct commit or merge to `main`, never a GitHub PR (AGENTS.md "Every change lands through a reviewed branch on amadan"). Squash to one commit before landing. Every commit message ends with:
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`
- **Wire-additive.** No change to box code and no change to any bucket object's shape. The only bucket object the feature writes is the existing trash marker (`apps/<sqid>/<app>/deleted.json`, `release.AppTombstone` schema 1), through the existing `release.TrashApp`. JSON responses only gain fields. Spec §2 depends on this: nothing in the bucket can make an app temporary.
- **Fixed numbers (spec §1, §3, §5, §6).** Prefix `tmp-`. TTL default 7 days, minimum 1 hour, maximum 30 days. Cap 20 live temporary apps per account, where live means `expires_at > 0 AND (deleted_at = 0 OR restoring = 1)`. Early purge 3 days (`release.TemporaryCooloff = 72h`) after the marker's `deleted_at`. Restore sets `expires_at = now + 7 days` when `expires_at < now + 1 hour`. Expiry pass every 5 minutes. Feature switch `CARLOS_TEMPORARY_APPS=1` in the console unit's environment; off by default.
- **Lock order.** Account lock before app lock, never the reverse. Only `/new-temporary` and `restoreApp` take the account lock.
- **Security gate order** (AGENTS.md): session, CSRF, owner (byte-identical 404), `requireFreshAuth` last. New browser doors in this plan follow it; the temporary refusals sit after the membership gate so they never confirm an app exists to a stranger.

## Review Focus

1. **TTL values at and past the bounds, including ones that overflow a `time.Duration`** (`ttl_seconds` of 3599, 3600, 2592000, 2592001, -1, 1<<62; CLI `--ttl 3D`, `1.5d`, `31d`, `90m`). Expected: the bounds are inclusive, everything else is refused with the 1h..30d sentence, nothing wraps, nothing is created. Tests: Task 5 Step 1 (`TestTemporaryTTLBounds`), Task 11 Step 1 (`TestParseTTL`).
2. **Temporary names at the edge of the grammar**: `TMP-Docs` (normalises to `tmp-docs`), bare `tmp-`, a trailing hyphen `tmp-abc-`, 33 characters, and a CLI `--app` that passes 32 characters only after the prefix is added. Expected: refused with the name rule and nothing claimed, except `TMP-Docs`, which creates `tmp-docs`. Tests: Task 5 Step 1 (`TestTemporaryCreateNameShapes`), Task 11 Step 1 (`TestTemporaryAppName`).
3. **An expiry exactly equal to the pass's clock.** Expected: `expires_at == now` expires (the rule is `<=`), `expires_at == now + 1s` does not. Test: Task 8 Step 1 (`TestExpiryBoundaryIsInclusive`).
4. **`ttl` and `keep` aimed at a permanent app, or at a temporary app in the Trash.** Expected: a 409 that names the command that helps (`carlos apps restore` for trashed), the row unchanged. A trashed app is not reachable through the live-app gate at all (404). Test: Task 9 Step 1 (`TestTTLAndKeepRefuseWhatTheyCannotChange`).
5. **An app-scoped service credential (a CI token bound to one app) calling `/new-temporary`.** Expected: the byte-identical 404 `/new` gives it, and no row, while an account-scoped Publish credential creates. Test: Task 5 Step 1 (`TestAppScopedServiceCannotClaimATemporaryApp`).

---

## File map

| File | Task | Responsibility |
|---|---|---|
| `internal/release/temporary.go` (new) | 1 | `tmp-` prefix, `TemporaryCooloff`, `PurgeAppIfTrashedAt` |
| `internal/release/trash.go` | 1 | `purgeReady`/`purgeApp` take an optional tombstone check |
| `internal/console/store.go` | 2, 3, 6 | migration, `TrashAppRow`/`RestoreAppRow`/`AppRows`, name and temporary refusals in `GrantAt`, `BackfillOpsMemberships`, `RenameAppIn`, `MoveApp`, `SetAppControlPlane` |
| `internal/console/tempstore.go` (new) | 2, 10 | `AppLife`, conditional updates, candidate queries, `effectivePurgeAt` |
| `internal/console/server.go` | 3, 4, 6, 9 | `claimAppWith`, Server lock fields, production refusals, `page.ExpiresAt`, `appPage` |
| `internal/console/applocks.go` (new) | 4 | per-key mutex, `lockAccount`, `lockApp` |
| `internal/console/settle.go` (new) | 4 | tripwire helper, `settleApp` |
| `internal/console/materialize.go` | 4 | shared tripwire, temporary window, restoring, restore catch-up |
| `internal/console/apitemporary.go` (new) | 5, 9 | `/new-temporary`, cap, route check, ttl/keep/list, browser keep |
| `internal/console/temprefusal.go` (new) | 6 | `temporaryRefusal`, `refuseTemporary` |
| `internal/console/restore.go` (new) | 7 | `restoreApp` |
| `internal/console/expirypass.go` (new) | 8 | the pass |
| `internal/console/apicli.go`, `ownership.go`, `appsettings.go`, `apiinstances.go`, `instanceprivatestore.go`, `apistore.go`, `apistore_provision.go`, `apidomains.go`, `domainattach.go`, `apimail.go`, `apipipeline.go`, `controlplane.go`, `authcli.go`, `view.go` | 3-10 | door edits |
| `internal/console/templates/appnav.html`, `trash.html` | 9, 10 | expiry header and Keep button, per-app Trash deadline |
| `cmd/console/main.go` | 5, 8 | `CARLOS_TEMPORARY_APPS`, start the pass |
| `cli.go`, `apps.go`, `apimode.go`, `deploy.go`, `temporary.go` (new, package main) | 3, 10, 11 | `carlos add` rail, `apps ttl|keep|list`, deploy flags, display |
| `docs/site/cli.md` | 11 | the flags and the subcommands |

---

### Task 0: Copy review of every user-facing string

Nothing in Tasks 3-11 is written until its strings have been through review. One review round covers the whole plan, because the strings share one voice and one vocabulary ("temporary app", "the Trash", "purged", "keep").

**Files:**
- Create: `docs/superpowers/plans/2026-09-26-temporary-static-sites-copy.md` (the approved-copy ledger this task produces; each later task reads it)

**Interfaces:**
- Consumes: this plan's `COPY-REVIEW` markers.
- Produces: the ledger, keyed by the same ids (`C3.1`, `C5.2`, ...). Every later task uses the ledger's text wherever this plan shows a draft.

- [ ] **Step 1: Collect the strings**

Run: `grep -n "COPY-REVIEW" docs/superpowers/plans/2026-09-26-temporary-static-sites.md`
Expected: one line per marked string; Appendix A at the end of this plan lists the same ids with their drafts and where each ships.

- [ ] **Step 2: Review**

Invoke the `copy-review` skill with Appendix A's table as the extracted strings. Say in the brief: house voice, no em dashes, full stop and a new sentence instead; `carlos ...` commands stay literal; dates print as `2006-01-02 15:04 UTC`; relative times print as `in 3d`, `in 5h`, `in 12m`. Wait for Paul's edits.

- [ ] **Step 3: Record the approved text**

Write the ledger file as a table `| id | approved text |`, verbatim from the review, and commit it:

```bash
git add docs/superpowers/plans/2026-09-26-temporary-static-sites-copy.md
git commit -m "plan: approved copy for temporary static sites

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 1: `release`: the `tmp-` namespace, the 3-day cooloff, and a purge bound to one trash

**Files:**
- Create: `internal/release/temporary.go`
- Modify: `internal/release/trash.go:137-161` (`PurgeReady`), `internal/release/trash.go:182-266` (`PurgeApp`)
- Test: `internal/release/temporary_test.go` (new)

**Interfaces:**
- Consumes: `ReadAppTombstone`, `TrashApp`, `ErrNotTrashed` (trash.go); test helpers `seedApp`, `listUnder` (trash_test.go:169, :185), `testKeys` (release_test.go:21), package `ctx` (trash_test.go:16).
- Produces:
  - `const TemporaryAppPrefix = "tmp-"`
  - `func IsTemporaryName(app string) bool`
  - `const TemporaryCooloff = 72 * time.Hour`
  - `var ErrTrashClockMismatch error`
  - `func PurgeAppIfTrashedAt(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, wantDeletedAt, now time.Time) error`

- [ ] **Step 1: Write the failing tests**

```go
// internal/release/temporary_test.go
package release

import (
	"errors"
	"testing"
	"time"
)

func TestTemporaryNamespaceAndCooloff(t *testing.T) {
	for name, want := range map[string]bool{
		"tmp-docs":   true,
		"tmp-a1b2c3": true,
		"tmp":        false,
		"tmpdocs":    false,
		"docs-tmp-":  false,
		"":           false,
	} {
		if got := IsTemporaryName(name); got != want {
			t.Errorf("IsTemporaryName(%q) = %v, want %v", name, got, want)
		}
	}
	if TemporaryCooloff != 72*time.Hour {
		t.Fatalf("TemporaryCooloff = %v, want 72h (spec ruling 2)", TemporaryCooloff)
	}
}

// The row stores whole seconds and the marker stores nanoseconds. The purge
// decision is bound to the second (spec §5), so the two still match.
func TestPurgeAppIfTrashedAtPurgesOnTheSameSecond(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, pub := testKeys(t)
	seedApp(t, s, "bab", "tmp-docs")
	trashedAt := time.Date(2026, 9, 26, 10, 0, 0, 750_000_000, time.UTC)
	if err := TrashApp(ctx, s, "bab", "tmp-docs", "expiry", trashedAt); err != nil {
		t.Fatal(err)
	}
	want := time.Unix(trashedAt.Unix(), 0)
	if err := PurgeAppIfTrashedAt(ctx, s, pub, "bab", "tmp-docs", want, trashedAt.Add(TemporaryCooloff)); err != nil {
		t.Fatalf("PurgeAppIfTrashedAt on the matching clock: %v", err)
	}
	if got := listUnder(t, s, "apps/bab/tmp-docs/"); len(got) != 0 {
		t.Fatalf("purge left objects behind: %v", got)
	}
}

// A restore, a keep and a fresh trash write a marker with a new clock. The old
// decision must not fire against it (spec §5, astra 4).
func TestPurgeAppIfTrashedAtRefusesAnotherTrash(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, pub := testKeys(t)
	keys := seedApp(t, s, "bab", "tmp-docs")
	decided := time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC)
	if err := TrashApp(ctx, s, "bab", "tmp-docs", "paul@keymail.dev", decided.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	err := PurgeAppIfTrashedAt(ctx, s, pub, "bab", "tmp-docs", decided, decided.Add(TemporaryCooloff))
	if !errors.Is(err, ErrTrashClockMismatch) {
		t.Fatalf("PurgeAppIfTrashedAt against a newer trash = %v, want ErrTrashClockMismatch", err)
	}
	if got := listUnder(t, s, "apps/bab/tmp-docs/"); len(got) != len(keys)+1 {
		t.Fatalf("a refused purge destroyed objects: %v", got)
	}
}

// Everything PurgeApp refuses, this refuses too.
func TestPurgeAppIfTrashedAtKeepsPurgeAppsGuards(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	seedApp(t, s, "bab", "tmp-docs")
	at := time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC)
	if err := PurgeAppIfTrashedAt(ctx, s, pub, "bab", "tmp-docs", at, at); !errors.Is(err, ErrNotTrashed) {
		t.Fatalf("untrashed app = %v, want ErrNotTrashed", err)
	}
	if err := SetProduction(ctx, s, priv, "bab", "tmp-docs", true, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if err := TrashApp(ctx, s, "bab", "tmp-docs", "expiry", at); err != nil {
		t.Fatal(err)
	}
	if err := PurgeAppIfTrashedAt(ctx, s, pub, "bab", "tmp-docs", at, at); err == nil {
		t.Fatal("purged a production-flagged app")
	}
	if got := listUnder(t, s, "apps/bab/tmp-docs/"); len(got) == 0 {
		t.Fatal("a refused purge destroyed objects")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/release/ -run 'TestTemporaryNamespaceAndCooloff|TestPurgeAppIfTrashedAt' -count=1`
Expected: FAIL to compile: `undefined: IsTemporaryName`, `undefined: TemporaryCooloff`, `undefined: PurgeAppIfTrashedAt`, `undefined: ErrTrashClockMismatch`.

- [ ] **Step 3: Implement**

Create `internal/release/temporary.go`:

```go
package release

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TemporaryAppPrefix is the reserved namespace every temporary app lives in
// (temporary static sites spec, ruling 7). Nothing permanent may be CREATED
// under it; an app made permanent with `carlos apps keep` keeps its name.
// The reservation is what makes "brand new" provable: no permanent app, row
// or route can hold a tmp- name, so a temporary app's expiry can only drop
// routes a temporary app created (spec §3).
const TemporaryAppPrefix = "tmp-"

// IsTemporaryName reports whether app is in the reserved namespace. It says
// nothing about whether the app IS temporary: a kept app keeps its tmp- name,
// and only the console's row knows.
func IsTemporaryName(app string) bool { return strings.HasPrefix(app, TemporaryAppPrefix) }

// TemporaryCooloff is how long a trashed temporary app stays restorable
// before the console purges it (spec ruling 2). The box's own 30-day
// TrashCooloff still applies to every app as the backstop.
const TemporaryCooloff = 72 * time.Hour

// ErrTrashClockMismatch is PurgeAppIfTrashedAt's refusal: the app is in the
// Trash, but not the trash the purge decision was made about.
var ErrTrashClockMismatch = errors.New("release: the trash marker is not the one the purge was decided for")

// PurgeAppIfTrashedAt is PurgeApp with one more precondition: the current
// marker's DeletedAt, truncated to whole seconds, equals wantDeletedAt (the
// console row's purge_for). A restore followed by a keep and a fresh trash
// writes a marker with a new clock, so a decision taken about the old trash
// can no longer fire (spec §5, astra 4).
//
// The check runs on the SAME tombstone read PurgeApp's own preconditions use
// (purgeReady), so there is no second read and no window between two. Every
// other guard (production flag, object-store estate) applies unchanged.
func PurgeAppIfTrashedAt(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, wantDeletedAt, now time.Time) error {
	return purgeApp(ctx, s, pub, acct, app, func(t *AppTombstone) error {
		if t.DeletedAt.Unix() != wantDeletedAt.Unix() {
			return fmt.Errorf("release: %s/%s was trashed at %s, not %s: %w", acct, app,
				t.DeletedAt.UTC().Format(time.RFC3339), wantDeletedAt.UTC().Format(time.RFC3339), ErrTrashClockMismatch)
		}
		return nil
	})
}
```

In `internal/release/trash.go`, replace `PurgeReady` (lines 137-161) with a wrapper plus the checked form. Everything from the `len(pub)` check down is the existing body, unchanged:

```go
func PurgeReady(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string) error {
	return purgeReady(ctx, s, pub, acct, app, nil)
}

// purgeReady is PurgeReady with an optional extra precondition on the marker
// it has just read. check sees the SAME tombstone the rest of this block
// trusts, so a caller binding a purge to one particular trash
// (PurgeAppIfTrashedAt) adds no second read.
func purgeReady(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, check func(*AppTombstone) error) error {
	tomb, err := ReadAppTombstone(ctx, s, acct, app)
	if err != nil {
		return err
	}
	if tomb == nil {
		return ErrNotTrashed
	}
	if check != nil {
		if err := check(tomb); err != nil {
			return err
		}
	}
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("release: no release public key — cannot prove %s/%s is not in production, refusing to purge", acct, app)
	}
	flag, err := GetProduction(ctx, s, pub, acct, app)
	if err != nil {
		return fmt.Errorf("release: cannot read the production flag for %s/%s — refusing to purge: %w", acct, app, err)
	}
	if flag != nil && flag.Production {
		return fmt.Errorf("release: %s/%s is flagged production — a trashed production app should be impossible; refusing to purge", acct, app)
	}
	return nil
}
```

Keep the existing comment block above `PurgeReady` and the one inside it about `(nil, nil)` (move it above the `GetProduction` call in `purgeReady`). Then replace `PurgeApp`'s first statement (lines 187-189) so the body becomes `purgeApp`:

```go
func PurgeApp(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, now time.Time) error {
	return purgeApp(ctx, s, pub, acct, app, nil)
}

// purgeApp is PurgeApp's body with purgeReady's optional check threaded
// through. Everything below the precondition call is PurgeApp as it was.
func purgeApp(ctx context.Context, s Store, pub ed25519.PublicKey, acct, app string, check func(*AppTombstone) error) error {
	if err := purgeReady(ctx, s, pub, acct, app, check); err != nil {
		return err
	}
	prefix := appPrefix(acct, app)
	// ... lines 190-265 of the current PurgeApp, unchanged: the store-estate
	// guard over store.json and stores/, then the sweep with the marker last.
}
```

Move the existing doc comment of `PurgeApp` (lines 163-181) above the new `PurgeApp` wrapper, and the in-body comments (lines 183-186 and 191-223) into `purgeApp`, unchanged. The existing strings here are not user-facing copy this plan touches.

- [ ] **Step 4: Run the tests to verify they pass, plus the box regression**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/release/ -count=1`
Expected: PASS, including every existing `TestPurgeApp*` and `TestTrash*`.

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/domains/ -run 'TestReconcilePurgesAppsPastTheCooloff|TestReconcileDoesNotPurgeInsideTheCooloff|TestReconcileNeverPurgesAProductionFlaggedApp' -count=1`
Expected: PASS. This is spec §9's "Boxes: no change": a trashed app with no row knowledge still purges at 30 days through the refactored `PurgeApp`.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/release
git add internal/release/temporary.go internal/release/temporary_test.go internal/release/trash.go
git commit -m "release: tmp- namespace, 3-day cooloff, purge bound to one trash

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: Console store: the four columns, the temporary claim, conditional updates, one deadline

**Files:**
- Modify: `internal/console/store.go:386` (ALTER list, after `build_probe`), `:481-497` (`migrateAppsKey`'s `apps_new` and copy), `:1456-1476` (`TrashAppRow`, `RestoreAppRow`), `:1570-1606` (`AppRow`, `AppRows`)
- Create: `internal/console/tempstore.go`
- Test: `internal/console/tempstore_test.go` (new). Step 4 also runs the existing tests in `migrate_test.go`, `store_test.go` and `materialize_test.go`, which this task does not edit.

**Interfaces:**
- Consumes: `release.TemporaryCooloff`, `release.TrashCooloff` (Task 1, trash.go:33).
- Produces:
  - `type AppLife struct { AccountID int64; App string; CreatedAt, DeletedAt, ExpiresAt int64; Restoring bool; PurgeAfter, PurgeFor int64; ControlPlane bool }` with `func (l *AppLife) Temporary() bool` and `func (l *AppLife) Trashed() bool`. All times are Unix seconds.
  - `func (s *Store) AppLife(accountID int64, app string) (*AppLife, error)` (nil, nil when there is no row)
  - `func (s *Store) AppLivesIn(accountID int64) ([]AppLife, error)` (every row, trashed included, by name)
  - `func (s *Store) LiveTemporaryApps(accountID int64) ([]AppLife, error)` (the cap's rows)
  - `func (s *Store) CreateTemporaryAppIn(accountID int64, app, createdBy string, now, expiresAt time.Time) (bool, error)`
  - `func (s *Store) ExpireAppRow(accountID int64, app string, deletedAt time.Time) (bool, error)`
  - `func (s *Store) KeepApp(accountID int64, app string) (bool, error)`
  - `func (s *Store) SetAppExpiry(accountID int64, app string, expiresAt time.Time) (bool, error)`
  - `func (s *Store) BumpTrashedExpiry(accountID int64, app string, now time.Time) (bool, error)`
  - `func (s *Store) SetRestoring(accountID int64, app string, on bool) (bool, error)`
  - `func (s *Store) FinishRestoreRow(accountID int64, app string, now time.Time) error`
  - `func (s *Store) TemporaryAppRows() ([]AppRow, error)` and `func (s *Store) PurgeDueApps(now time.Time) ([]AppRow, error)`
  - `AppRow` gains `DeletedAt, ExpiresAt int64; Restoring bool; PurgeAfter, PurgeFor int64` (existing fields unchanged)
  - `TrashAppRow` now also sets `purge_for`/`purge_after` when `expires_at > 0`; `RestoreAppRow` also clears `restoring`, `purge_after`, `purge_for`
  - `func effectivePurgeAt(deletedAt, purgeAfter int64) time.Time`
  - `const temporaryTTLDefault = 7 * 24 * time.Hour`, `const temporaryRestoreFloor = time.Hour`, `const temporaryCooloffSeconds = int64(release.TemporaryCooloff / time.Second)`

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/tempstore_test.go
package console

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	_ "modernc.org/sqlite"
)

// tempStoreAccount gives a bare store an account row, which AppRows and the
// candidate queries join against.
func tempStoreAccount(t *testing.T, s *Store) int64 {
	t.Helper()
	id := testAccountID()
	if _, err := s.EnsureAccount(id, "tst", "Test", time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustLife(t *testing.T, s *Store, acct int64, app string) *AppLife {
	t.Helper()
	l, err := s.AppLife(acct, app)
	if err != nil || l == nil {
		t.Fatalf("AppLife(%s) = %v, %v", app, l, err)
	}
	return l
}

// The pre-accounts table is rebuilt by migrateAppsKey on the FIRST open, after
// the ALTER list has added the new columns to the old table. The rebuild must
// carry them, or the first boot after upgrade runs without them.
func TestTemporaryColumnsSurviveTheAppsRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE apps (app TEXT PRIMARY KEY, created_by TEXT NOT NULL, created_at INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO apps (app, created_by, created_at) VALUES ('kass', 'paul@keymail.dev', 1700000000)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var exp, restoring, after, forAt int64
	if err := st.db.QueryRow(`SELECT expires_at, restoring, purge_after, purge_for FROM apps WHERE app = 'kass'`).
		Scan(&exp, &restoring, &after, &forAt); err != nil {
		t.Fatalf("new columns after the first open: %v", err)
	}
	if exp != 0 || restoring != 0 || after != 0 || forAt != 0 {
		t.Fatalf("defaults = %d %d %d %d, want all 0 (permanent, not restoring, no early purge)", exp, restoring, after, forAt)
	}
}

func TestCreateTemporaryAppInClaimsWithTheExpiry(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	exp := now.Add(7 * 24 * time.Hour)
	if ok, err := s.CreateTemporaryAppIn(acct, "tmp-docs", "paul@keymail.dev", now, exp); err != nil || !ok {
		t.Fatalf("CreateTemporaryAppIn = %v %v", ok, err)
	}
	if l := mustLife(t, s, acct, "tmp-docs"); l.ExpiresAt != exp.Unix() || !l.Temporary() || l.Trashed() {
		t.Fatalf("row = %+v, want expires_at %d, live", l, exp.Unix())
	}
	// A racing permanent create of the same name loses (ON CONFLICT DO NOTHING).
	if ok, err := s.CreateAppIn(acct, "tmp-docs", "eve@keymail.dev", now); err != nil || ok {
		t.Fatalf("permanent create over a temporary row = %v %v, want false", ok, err)
	}
	if ok, _ := s.CreateTemporaryAppIn(acct, "tmp-docs", "eve@keymail.dev", now, exp); ok {
		t.Fatal("a second temporary claim of the same name succeeded")
	}
	if _, err := s.CreateTemporaryAppIn(acct, "tmp-zero", "paul@keymail.dev", now, time.Time{}); err == nil {
		t.Fatal("a temporary claim with no expiry was accepted")
	}
}

func TestTemporaryConditionalUpdatesLoseCleanly(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	if _, err := s.CreateAppIn(acct, "perm", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTemporaryAppIn(acct, "tmp-a", "paul@keymail.dev", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func() (bool, error){
		"keep permanent":    func() (bool, error) { return s.KeepApp(acct, "perm") },
		"ttl permanent":     func() (bool, error) { return s.SetAppExpiry(acct, "perm", now.Add(2*time.Hour)) },
		"expire permanent":  func() (bool, error) { return s.ExpireAppRow(acct, "perm", now) },
		"bump live":         func() (bool, error) { return s.BumpTrashedExpiry(acct, "tmp-a", now) },
		"restoring on live": func() (bool, error) { return s.SetRestoring(acct, "tmp-a", true) },
	} {
		if ok, err := fn(); err != nil || ok {
			t.Errorf("%s = %v %v, want a lost update (false, nil)", name, ok, err)
		}
	}
	// Expire wins once, and sets the 3-day window from the given clock.
	at := now.Add(90 * time.Minute)
	if ok, err := s.ExpireAppRow(acct, "tmp-a", at); err != nil || !ok {
		t.Fatalf("ExpireAppRow = %v %v", ok, err)
	}
	l := mustLife(t, s, acct, "tmp-a")
	if l.DeletedAt != at.Unix() || l.PurgeFor != at.Unix() || l.PurgeAfter != at.Unix()+72*3600 {
		t.Fatalf("expired row = %+v, want deleted_at = purge_for = %d, purge_after = +72h", l, at.Unix())
	}
	for name, fn := range map[string]func() (bool, error){
		"expire twice":   func() (bool, error) { return s.ExpireAppRow(acct, "tmp-a", at.Add(time.Hour)) },
		"keep trashed":   func() (bool, error) { return s.KeepApp(acct, "tmp-a") },
		"ttl on trashed": func() (bool, error) { return s.SetAppExpiry(acct, "tmp-a", now.Add(9*time.Hour)) },
	} {
		if ok, err := fn(); err != nil || ok {
			t.Errorf("%s = %v %v, want a lost update", name, ok, err)
		}
	}
}

func TestTrashAppRowSetsTheWindowOnlyForTemporaryRows(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	s.CreateAppIn(acct, "perm", "paul@keymail.dev", now)
	s.CreateTemporaryAppIn(acct, "tmp-a", "paul@keymail.dev", now, now.Add(30*24*time.Hour))
	at := now.Add(time.Minute)
	for _, app := range []string{"perm", "tmp-a"} {
		if err := s.TrashAppRow(acct, app, at); err != nil {
			t.Fatal(err)
		}
	}
	if l := mustLife(t, s, acct, "perm"); l.PurgeAfter != 0 || l.PurgeFor != 0 || l.DeletedAt != at.Unix() {
		t.Fatalf("permanent trash = %+v, want no early purge", l)
	}
	if l := mustLife(t, s, acct, "tmp-a"); l.PurgeFor != at.Unix() || l.PurgeAfter != at.Unix()+72*3600 {
		t.Fatalf("temporary trash = %+v, want the 3-day window from %d", l, at.Unix())
	}
}

func TestLiveTemporaryCountsARestoringRow(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	for _, app := range []string{"tmp-a", "tmp-b", "tmp-c"} {
		s.CreateTemporaryAppIn(acct, app, "paul@keymail.dev", now, now.Add(time.Hour))
	}
	s.CreateAppIn(acct, "perm", "paul@keymail.dev", now)
	s.TrashAppRow(acct, "tmp-b", now)
	s.TrashAppRow(acct, "tmp-c", now)
	if ok, err := s.SetRestoring(acct, "tmp-c", true); err != nil || !ok {
		t.Fatalf("SetRestoring = %v %v", ok, err)
	}
	live, err := s.LiveTemporaryApps(acct)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range live {
		names = append(names, l.App)
	}
	if len(names) != 2 || names[0] != "tmp-a" || names[1] != "tmp-c" {
		t.Fatalf("LiveTemporaryApps = %v, want [tmp-a tmp-c]: live, plus the one mid-restore", names)
	}
}

func TestRestoreStepsOnTheRow(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	s.CreateTemporaryAppIn(acct, "tmp-a", "paul@keymail.dev", now.Add(-10*24*time.Hour), now.Add(-time.Minute))
	s.TrashAppRow(acct, "tmp-a", now.Add(-time.Minute))
	// Step 2: only while trashed, only when the expiry is under an hour away.
	if ok, err := s.BumpTrashedExpiry(acct, "tmp-a", now); err != nil || !ok {
		t.Fatalf("BumpTrashedExpiry = %v %v", ok, err)
	}
	if l := mustLife(t, s, acct, "tmp-a"); l.ExpiresAt != now.Add(temporaryTTLDefault).Unix() || !l.Trashed() || l.PurgeAfter == 0 {
		t.Fatalf("after step 2 = %+v, want expiry now+7d, still trashed, deadline kept", l)
	}
	if ok, _ := s.BumpTrashedExpiry(acct, "tmp-a", now); ok {
		t.Fatal("step 2 fired again on an expiry a week out")
	}
	// Step 5.
	if err := s.FinishRestoreRow(acct, "tmp-a", now); err != nil {
		t.Fatal(err)
	}
	if l := mustLife(t, s, acct, "tmp-a"); l.Trashed() || l.Restoring || l.PurgeAfter != 0 || l.PurgeFor != 0 {
		t.Fatalf("after step 5 = %+v, want live with no deadline", l)
	}
}

func TestEffectivePurgeAt(t *testing.T) {
	del := int64(1700000000)
	if got, want := effectivePurgeAt(del, 0), time.Unix(del, 0).UTC().Add(release.TrashCooloff); !got.Equal(want) {
		t.Errorf("permanent = %v, want %v", got, want)
	}
	if got, want := effectivePurgeAt(del, del+72*3600), time.Unix(del+72*3600, 0).UTC(); !got.Equal(want) {
		t.Errorf("temporary = %v, want %v", got, want)
	}
}

func TestPurgeDueAndTemporaryRows(t *testing.T) {
	s := openTestStore(t)
	acct := tempStoreAccount(t, s)
	now := time.Unix(1700000000, 0)
	s.CreateAppIn(acct, "perm", "paul@keymail.dev", now)
	s.CreateTemporaryAppIn(acct, "tmp-due", "paul@keymail.dev", now, now.Add(time.Hour))
	s.CreateTemporaryAppIn(acct, "tmp-later", "paul@keymail.dev", now, now.Add(time.Hour))
	s.TrashAppRow(acct, "perm", now.Add(-100*24*time.Hour))
	s.TrashAppRow(acct, "tmp-due", now.Add(-72*time.Hour))
	s.TrashAppRow(acct, "tmp-later", now.Add(-71*time.Hour))
	due, err := s.PurgeDueApps(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].App != "tmp-due" || due[0].Sqid != "tst" || due[0].PurgeFor != now.Add(-72*time.Hour).Unix() {
		t.Fatalf("PurgeDueApps = %+v, want only tmp-due (a permanent row never has purge_after)", due)
	}
	rows, err := s.TemporaryAppRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("TemporaryAppRows = %+v, want the two temporary rows", rows)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryColumnsSurviveTheAppsRebuild|TestCreateTemporaryAppInClaimsWithTheExpiry|TestTemporaryConditionalUpdatesLoseCleanly|TestTrashAppRowSetsTheWindowOnlyForTemporaryRows|TestLiveTemporaryCountsARestoringRow|TestRestoreStepsOnTheRow|TestEffectivePurgeAt|TestPurgeDueAndTemporaryRows' -count=1`
Expected: FAIL to compile: `undefined: AppLife`, `s.CreateTemporaryAppIn undefined`, and so on.

- [ ] **Step 3: Implement**

In `internal/console/store.go`, append to the ALTER list after line 386 (`build_probe`):

```go
		// Temporary apps (temporary static sites spec §2). The lifecycle lives
		// HERE, never in the bucket, so bucket write access cannot make an app
		// temporary. expires_at 0 = permanent. restoring 1 = between a
		// restore's "about to delete the marker" and "row is live" (§6), and
		// counts against the cap. purge_after/purge_for are fixed at trash
		// time from whether the row was temporary then; nothing re-derives
		// them.
		`ALTER TABLE apps ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE apps ADD COLUMN restoring INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE apps ADD COLUMN purge_after INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE apps ADD COLUMN purge_for INTEGER NOT NULL DEFAULT 0;`,
```

In `migrateAppsKey` (store.go:481-497), add the four columns to `apps_new` and to the copy. The ALTERs above run first, so the old table has them:

```go
		`CREATE TABLE apps_new (
  app           TEXT NOT NULL,
  account_id    INTEGER NOT NULL DEFAULT 1,
  created_by    TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  deleted_at    INTEGER NOT NULL DEFAULT 0,
  placement     TEXT NOT NULL DEFAULT '',
  control_plane INTEGER NOT NULL DEFAULT 0,
  build_probe   TEXT NOT NULL DEFAULT '',
  expires_at    INTEGER NOT NULL DEFAULT 0,
  restoring     INTEGER NOT NULL DEFAULT 0,
  purge_after   INTEGER NOT NULL DEFAULT 0,
  purge_for     INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, app)
);`,
		`INSERT INTO apps_new (app, account_id, created_by, created_at, deleted_at, placement, control_plane, build_probe, expires_at, restoring, purge_after, purge_for)
   SELECT app, account_id, created_by, created_at, deleted_at, placement, control_plane, build_probe, expires_at, restoring, purge_after, purge_for FROM apps;`,
```

Replace `TrashAppRow` and `RestoreAppRow` (store.go:1456-1476):

```go
// TrashAppRow marks an app trashed. Trashing twice keeps the FIRST timestamp
// (guarded by `deleted_at = 0`) — the cooloff clock starts once, and a second
// trash call (racing UI, a retried request) must not push the purge deadline
// out again.
//
// now is the MARKER's clock at every caller. A temporary row (expires_at > 0)
// also gets its early-purge window in the same statement: purge_for is the
// marker's deleted_at and purge_after is 3 days later (temporary static sites
// spec §5). The window is bound to the marker's clock and to whether the row
// was temporary when the marker was found; a permanent row gets 0 for both.
func (s *Store) TrashAppRow(accountID int64, app string, now time.Time) error {
	at := now.Unix()
	_, err := s.db.Exec(`UPDATE apps SET deleted_at = ?,
  purge_for   = CASE WHEN expires_at > 0 THEN ? ELSE 0 END,
  purge_after = CASE WHEN expires_at > 0 THEN ? ELSE 0 END
WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		at, at, at+temporaryCooloffSeconds, accountID, app)
	return err
}

// RestoreAppRow un-trashes an app and clears everything that only means
// something while trashed (restoring, the early-purge window). Restoring
// something that was never trashed is harmless.
func (s *Store) RestoreAppRow(accountID int64, app string) error {
	_, err := s.db.Exec(`UPDATE apps SET deleted_at = 0, restoring = 0, purge_after = 0, purge_for = 0
WHERE account_id = ? AND app = ?`, accountID, app)
	return err
}
```

Replace `AppRow` and `AppRows` (store.go:1570-1606):

```go
type AppRow struct {
	AccountID int64
	Sqid      string
	App       string
	Deleted   bool // trashed here (deleted_at != 0), not purged
	// The lifecycle columns (temporary static sites spec §2), Unix seconds.
	DeletedAt  int64
	ExpiresAt  int64 // 0 = permanent
	Restoring  bool
	PurgeAfter int64 // 0 = no early purge
	PurgeFor   int64
}

// appRowCols is the SELECT list every AppRow query uses, in scanAppRows'
// order: p is apps, a is accounts.
const appRowCols = `p.account_id, a.sqid, p.app, p.deleted_at, p.expires_at, p.restoring, p.purge_after, p.purge_for`

func scanAppRows(rows *sql.Rows) ([]AppRow, error) {
	defer rows.Close()
	var out []AppRow
	for rows.Next() {
		var r AppRow
		if err := rows.Scan(&r.AccountID, &r.Sqid, &r.App, &r.DeletedAt, &r.ExpiresAt, &r.Restoring, &r.PurgeAfter, &r.PurgeFor); err != nil {
			return nil, err
		}
		r.Deleted = r.DeletedAt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) AppRows() ([]AppRow, error) {
	rows, err := s.db.Query(`SELECT ` + appRowCols + `
FROM apps p JOIN accounts a ON a.id = p.account_id
WHERE a.deleted_at = 0 ORDER BY a.sqid, p.app`)
	if err != nil {
		return nil, err
	}
	return scanAppRows(rows)
}
```

(Keep `AppRows`' existing doc comment.)

Create `internal/console/tempstore.go`:

```go
package console

import (
	"database/sql"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

const (
	// temporaryTTLDefault is a temporary app's life when nobody says
	// otherwise, and what a restore gives back to one whose expiry is under
	// temporaryRestoreFloor away (spec §1 ruling 3, §6 step 2).
	temporaryTTLDefault   = 7 * 24 * time.Hour
	temporaryRestoreFloor = time.Hour
	// temporaryCooloffSeconds is release.TemporaryCooloff as the Unix-second
	// offset the row stores.
	temporaryCooloffSeconds = int64(release.TemporaryCooloff / time.Second)
)

// AppLife is one apps row's lifecycle columns, read together because every
// temporary-app decision needs them together. Times are Unix seconds.
type AppLife struct {
	AccountID    int64
	App          string
	CreatedAt    int64
	DeletedAt    int64 // 0 = live
	ExpiresAt    int64 // 0 = permanent
	Restoring    bool
	PurgeAfter   int64 // 0 = no early purge
	PurgeFor     int64 // the marker deleted_at purge_after was computed from
	ControlPlane bool
}

func (l *AppLife) Temporary() bool { return l.ExpiresAt > 0 }
func (l *AppLife) Trashed() bool   { return l.DeletedAt != 0 }

const appLifeCols = `account_id, app, created_at, deleted_at, expires_at, restoring, purge_after, purge_for, control_plane`

func scanAppLife(sc interface{ Scan(...any) error }) (AppLife, error) {
	var l AppLife
	err := sc.Scan(&l.AccountID, &l.App, &l.CreatedAt, &l.DeletedAt, &l.ExpiresAt, &l.Restoring,
		&l.PurgeAfter, &l.PurgeFor, &l.ControlPlane)
	return l, err
}

// AppLife reads one row's lifecycle. (nil, nil) when there is no row.
func (s *Store) AppLife(accountID int64, app string) (*AppLife, error) {
	l, err := scanAppLife(s.db.QueryRow(`SELECT `+appLifeCols+` FROM apps WHERE account_id = ? AND app = ?`, accountID, app))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

func (s *Store) appLives(query string, args ...any) ([]AppLife, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppLife
	for rows.Next() {
		l, err := scanAppLife(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AppLivesIn is every row in the account, trashed included, by name: the
// input to GET /api/cli/apps/{account}/list (spec §7).
func (s *Store) AppLivesIn(accountID int64) ([]AppLife, error) {
	return s.appLives(`SELECT `+appLifeCols+` FROM apps WHERE account_id = ? ORDER BY app`, accountID)
}

// liveTemporaryWhere is the cap's definition of a live temporary app (spec
// §6): a row mid-restore holds its slot, so a new app cannot take it.
const liveTemporaryWhere = `expires_at > 0 AND (deleted_at = 0 OR restoring = 1)`

// LiveTemporaryApps lists the rows the cap counts, soonest expiry first, so
// the refusal can say what each one is and when it goes.
func (s *Store) LiveTemporaryApps(accountID int64) ([]AppLife, error) {
	return s.appLives(`SELECT `+appLifeCols+` FROM apps WHERE account_id = ? AND `+liveTemporaryWhere+` ORDER BY expires_at, app`, accountID)
}

// CreateTemporaryAppIn claims a name with its expiry in the SAME insert
// (spec §3): there is no moment where the row exists permanent, and a racing
// permanent create of the same name loses the ON CONFLICT.
func (s *Store) CreateTemporaryAppIn(accountID int64, app, createdBy string, now, expiresAt time.Time) (bool, error) {
	if expiresAt.Unix() <= 0 {
		return false, errors.New("console: a temporary app needs an expiry")
	}
	res, err := s.db.Exec(`INSERT INTO apps (app, account_id, created_by, created_at, expires_at)
VALUES (?, ?, ?, ?, ?) ON CONFLICT(account_id, app) DO NOTHING`,
		app, accountID, createdBy, now.Unix(), expiresAt.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// changed runs one conditional UPDATE and reports whether it won. Every
// transition below is one of these: a guard in the WHERE clause, and false
// when a concurrent transition got there first.
func (s *Store) changed(query string, args ...any) (bool, error) {
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ExpireAppRow is the expiry pass's step 4 (spec §5): the marker's clock
// becomes deleted_at and purge_for, and purge_after is 3 days later, guarded
// by expires_at > 0 AND deleted_at = 0 so a keep that won the lock first
// (expires_at = 0) makes this a no-op.
func (s *Store) ExpireAppRow(accountID int64, app string, deletedAt time.Time) (bool, error) {
	at := deletedAt.Unix()
	return s.changed(`UPDATE apps SET deleted_at = ?, purge_for = ?, purge_after = ?
WHERE account_id = ? AND app = ? AND expires_at > 0 AND deleted_at = 0`,
		at, at, at+temporaryCooloffSeconds, accountID, app)
}

// KeepApp makes a live temporary app permanent (`carlos apps keep`).
func (s *Store) KeepApp(accountID int64, app string) (bool, error) {
	return s.changed(`UPDATE apps SET expires_at = 0
WHERE account_id = ? AND app = ? AND expires_at > 0 AND deleted_at = 0 AND restoring = 0`, accountID, app)
}

// SetAppExpiry moves a live temporary app's expiry (`carlos apps ttl`). It
// only ever moves a non-zero expiry: there is no door that makes an existing
// app temporary (spec §3).
func (s *Store) SetAppExpiry(accountID int64, app string, expiresAt time.Time) (bool, error) {
	return s.changed(`UPDATE apps SET expires_at = ?
WHERE account_id = ? AND app = ? AND expires_at > 0 AND deleted_at = 0 AND restoring = 0`,
		expiresAt.Unix(), accountID, app)
}

// BumpTrashedExpiry is restore step 2 (spec §6): while the row is still
// trashed, an expiry under an hour away becomes a week away, so the expiry
// pass never sees an untrashed row with a stale expiry.
func (s *Store) BumpTrashedExpiry(accountID int64, app string, now time.Time) (bool, error) {
	return s.changed(`UPDATE apps SET expires_at = ?
WHERE account_id = ? AND app = ? AND expires_at > 0 AND expires_at < ? AND deleted_at != 0`,
		now.Add(temporaryTTLDefault).Unix(), accountID, app, now.Add(temporaryRestoreFloor).Unix())
}

// SetRestoring sets restore step 3's flag (only on a trashed row) or clears
// it (settleApp, and a failed step 4).
func (s *Store) SetRestoring(accountID int64, app string, on bool) (bool, error) {
	if on {
		return s.changed(`UPDATE apps SET restoring = 1 WHERE account_id = ? AND app = ? AND deleted_at != 0`, accountID, app)
	}
	return s.changed(`UPDATE apps SET restoring = 0 WHERE account_id = ? AND app = ?`, accountID, app)
}

// FinishRestoreRow is restore step 5 in one statement, with step 2 folded in
// for the paths that reach it without having done step 2 (a direct-mode
// restore caught up by materialize or by the expiry pass, spec §5, §6).
func (s *Store) FinishRestoreRow(accountID int64, app string, now time.Time) error {
	_, err := s.db.Exec(`UPDATE apps SET deleted_at = 0, restoring = 0, purge_after = 0, purge_for = 0,
  expires_at = CASE WHEN expires_at > 0 AND expires_at < ? THEN ? ELSE expires_at END
WHERE account_id = ? AND app = ?`,
		now.Add(temporaryRestoreFloor).Unix(), now.Add(temporaryTTLDefault).Unix(), accountID, app)
	return err
}

// TemporaryAppRows is every temporary row of every live account: the expiry
// pass's settle sweep and expire candidates. A list taken before the lock is
// only a hint (spec §2).
func (s *Store) TemporaryAppRows() ([]AppRow, error) {
	rows, err := s.db.Query(`SELECT ` + appRowCols + `
FROM apps p JOIN accounts a ON a.id = p.account_id
WHERE a.deleted_at = 0 AND p.expires_at > 0 ORDER BY a.sqid, p.app`)
	if err != nil {
		return nil, err
	}
	return scanAppRows(rows)
}

// PurgeDueApps is the early-purge candidates: trashed rows whose window has
// passed. Keyed on purge_after alone, because the decision was fixed at trash
// time (spec §2).
func (s *Store) PurgeDueApps(now time.Time) ([]AppRow, error) {
	rows, err := s.db.Query(`SELECT `+appRowCols+`
FROM apps p JOIN accounts a ON a.id = p.account_id
WHERE a.deleted_at = 0 AND p.deleted_at != 0 AND p.purge_after > 0 AND p.purge_after <= ?
ORDER BY a.sqid, p.app`, now.Unix())
	if err != nil {
		return nil, err
	}
	return scanAppRows(rows)
}

// effectivePurgeAt is the one purge deadline every display uses (spec §5,
// astra 4.2): purge_after when set, else deleted_at + TrashCooloff. Nothing
// that shows or returns a purge date computes DeletedAt + TrashCooloff itself.
func effectivePurgeAt(deletedAt, purgeAfter int64) time.Time {
	if purgeAfter > 0 {
		return time.Unix(purgeAfter, 0).UTC()
	}
	return time.Unix(deletedAt, 0).UTC().Add(release.TrashCooloff)
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryColumnsSurviveTheAppsRebuild|TestCreateTemporaryAppInClaimsWithTheExpiry|TestTemporaryConditionalUpdatesLoseCleanly|TestTrashAppRowSetsTheWindowOnlyForTemporaryRows|TestLiveTemporaryCountsARestoringRow|TestRestoreStepsOnTheRow|TestEffectivePurgeAt|TestPurgeDueAndTemporaryRows|TestAppsRebuild|TestReopenMigrationIdempotent|TestTrashAppRowRoundTrip|TestPurgeAppRowRefusesLiveRow|TestMaterializeApps' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console
git add internal/console/store.go internal/console/tempstore.go internal/console/tempstore_test.go
git commit -m "console: temporary-app columns, claim with expiry, conditional updates

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: Reserve the `tmp-` namespace at every door that creates a name

**Files:**
- Modify: `internal/console/server.go:3352-3361` (claim outcomes), `:3460-3591` (`claimApp`), `:3621-3640` (`handleNewApp` switch)
- Modify: `internal/console/apicli.go:415-470` (`handleAPICreateApp` switch)
- Modify: `internal/console/appsettings.go:766-770` (rename destination), `:852` (rename undo), `:867-884` (`renameAdvice`)
- Modify: `internal/console/store.go:515-527` (`Grant`/`GrantAt`), `:658-663` (`BackfillOpsMemberships` insert), `:1751-1806` (`RenameAppIn`)
- Modify: `cli.go:90-92` (`runAdd`), `cli.go:1286` (next to `addRail`), `apps.go:469-471` (`runAppsCreate`)
- Test: `internal/console/tempnames_test.go` (new), `cli_test.go`

**Interfaces:**
- Consumes: `release.IsTemporaryName`, `release.TemporaryAppPrefix` (Task 1); `Store.CreateTemporaryAppIn` (Task 2).
- Produces:
  - `claimTemporaryReserved` (new `claimOutcome`)
  - `func (s *Server) claimAppWith(ctx context.Context, acct *Account, name, addr, placement string, ownerClaim bool, expiresAt time.Time) (outcome claimOutcome, placed string, held *apexHold)`; `claimApp` is now `claimAppWith(..., time.Time{})`
  - `var ErrTemporaryNameReserved error` (console)
  - `func (s *Store) UndoRenameAppIn(accountID int64, renamed, original string) error`
  - `func appRail(app string) error` (package main)

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/tempnames_test.go
package console

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPermanentClaimsRefuseTheTmpNamespace(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := opsAccount(t, fx)
	if got, _, _ := fx.srv.claimApp(context.Background(), acct, "tmp-docs", "paul@keymail.dev", "", true); got != claimTemporaryReserved {
		t.Fatalf("claimApp(tmp-docs) = %v, want claimTemporaryReserved", got)
	}
	// And a temporary claim refuses anything outside it.
	if got, _, _ := fx.srv.claimAppWith(context.Background(), acct, "docs", "paul@keymail.dev", "", false, time.Now().Add(time.Hour)); got != claimInvalid {
		t.Fatalf("temporary claimAppWith(docs) = %v, want claimInvalid", got)
	}

	// The CLI door.
	token := cliToken(t, fx, "paul@keymail.dev", "code-tmp-new")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "tmp-docs"}, token)
	if status != http.StatusConflict || !strings.Contains(str(t, out, "error"), "tmp-") {
		t.Fatalf("/new tmp-docs = %d %v, want 409 naming the tmp- reservation", status, out)
	}

	// The browser door.
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-tmp-form")
	status, loc, _ := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"tmp-docs"}})
	if status != http.StatusSeeOther || loc != fx.path("/apps/new") {
		t.Fatalf("browser create tmp-docs = %d -> %q, want 303 back to the form", status, loc)
	}
	if _, _, body := get(t, c, fx.u("/apps/new")); !strings.Contains(body, "tmp-") {
		t.Fatal("browser create tmp-docs: the flash does not name the tmp- reservation")
	}
	if accts, _ := fx.st.AppAccounts("tmp-docs"); len(accts) != 0 {
		t.Fatalf("a permanent door created tmp-docs in %v", accts)
	}
}

func TestRenameRefusesATmpDestination(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "draft", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-tmp-rename")
	status, _, body := postForm(t, c, fx.u("/apps/draft/rename"), url.Values{"csrf": {csrf}, "to": {"tmp-draft"}})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "tmp-") {
		t.Fatalf("rename to tmp-draft = %d, want 422 naming the reservation", status)
	}
	if err := fx.st.RenameAppIn(OpsAccountID, "draft", "tmp-draft"); !errors.Is(err, ErrTemporaryNameReserved) {
		t.Fatalf("RenameAppIn onto tmp- = %v, want ErrTemporaryNameReserved", err)
	}
	// The undo of a kept tmp- app's rename is the one way back into the
	// namespace, and only onto the name it came from.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "tmp-kept", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RenameAppIn(OpsAccountID, "tmp-kept", "kept"); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.UndoRenameAppIn(OpsAccountID, "kept", "tmp-kept"); err != nil {
		t.Fatalf("UndoRenameAppIn = %v, want the undo to land", err)
	}
}

func TestGrantAndBackfillRespectTheTmpNamespace(t *testing.T) {
	st := openTestStore(t)
	if err := st.Grant("paul@keymail.dev", "tmp-x"); !errors.Is(err, ErrTemporaryNameReserved) {
		t.Fatalf("Grant(tmp-x) = %v, want ErrTemporaryNameReserved", err)
	}
	// A grant written before the reservation existed.
	if _, err := st.db.Exec(`INSERT INTO owners (address, app, created_at) VALUES ('paul@keymail.dev', 'tmp-old', 1)`); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := st.BackfillOpsMemberships(time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	if has, _ := st.HasApp("tmp-old"); has {
		t.Fatal("backfill turned a tmp- grant into a permanent row")
	}
	if !strings.Contains(logged.String(), "tmp-old") {
		t.Fatalf("backfill skipped tmp-old silently; log:\n%s", logged.String())
	}
}
```

In `cli_test.go`, next to `TestAddRefusesSidecarSuffixAndKind` (cli_test.go:1151):

```go
func TestAddRefusesTheTmpNamespace(t *testing.T) {
	if err := appRail("tmp-docs"); err == nil {
		t.Fatal("carlos add must not route a tmp- app")
	}
	for _, app := range []string{"", "docs", "tmpdocs"} {
		if err := appRail(app); err != nil {
			t.Fatalf("appRail(%q) = %v, want nil", app, err)
		}
	}
}

// TestAddRefusesTheTmpNamespaceWiredIntoRunAdd proves runAdd calls appRail
// before any registry write.
func TestAddRefusesTheTmpNamespaceWiredIntoRunAdd(t *testing.T) {
	bin := buildCarlos(t)
	regPath := filepath.Join(t.TempDir(), "registry.db")
	cmd := exec.Command(bin, "add", "-registry", regPath, "-app", "tmp-docs", "-kind", "service", "-addr", "127.0.0.1:9", "svc.example.com")
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("carlos add --app tmp-docs: want non-zero exit, got 0\n%s", out)
	}
	if !strings.Contains(string(out), "tmp-") {
		t.Fatalf("refusal does not name the tmp- reservation:\n%s", out)
	}
	reg, rerr := registry.Open(regPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	defer reg.Close()
	if rt, gerr := reg.Get("svc.example.com"); gerr != nil || rt != nil {
		t.Fatalf("a refused add still wrote a row: %+v, %v", rt, gerr)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestPermanentClaimsRefuseTheTmpNamespace|TestRenameRefusesATmpDestination|TestGrantAndBackfillRespectTheTmpNamespace' -count=1`
Expected: FAIL to compile: `undefined: claimTemporaryReserved`, `undefined: ErrTemporaryNameReserved`, `fx.srv.claimAppWith undefined`, `fx.st.UndoRenameAppIn undefined`.

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestAddRefusesTheTmpNamespace' -count=1`
Expected: FAIL to compile: `undefined: appRail`.

- [ ] **Step 3: Implement**

`internal/console/server.go`, append to the `claimOutcome` constants (after `claimApexHeld`, line 3360):

```go
	claimTemporaryReserved         // a tmp- name at a permanent door (temporary static sites spec ruling 7)
```

Rename the body of `claimApp` (server.go:3460) to `claimAppWith` and make `claimApp` the permanent wrapper. Only the lines shown change; the rest of the body is as it is today:

```go
func (s *Server) claimApp(ctx context.Context, acct *Account, name, addr, placement string, ownerClaim bool) (outcome claimOutcome, placed string, held *apexHold) {
	return s.claimAppWith(ctx, acct, name, addr, placement, ownerClaim, time.Time{})
}

// claimAppWith is claimApp with a temporary claim's expiry. A zero expiresAt
// is the permanent claim every existing door makes, and it refuses a tmp-
// name: nothing permanent may be created in that namespace (spec ruling 7).
// A non-zero one is /new-temporary's claim: it refuses any other name, runs
// with ownerClaim false whatever the caller's role (spec §3, so any object
// under the prefix refuses), and inserts the row with its expiry in the same
// statement that claims the name.
func (s *Server) claimAppWith(ctx context.Context, acct *Account, name, addr, placement string, ownerClaim bool, expiresAt time.Time) (outcome claimOutcome, placed string, held *apexHold) {
	if !release.ValidApp(name) {
		return claimInvalid, "", nil
	}
	if name == "new" {
		return claimReserved, "", nil
	}
	temporary := !expiresAt.IsZero()
	if release.IsTemporaryName(name) != temporary {
		if temporary {
			return claimInvalid, "", nil
		}
		return claimTemporaryReserved, "", nil
	}
	if temporary {
		ownerClaim = false
	}
	// ... unchanged from "Taken means taken IN THIS ACCOUNT" (line 3471)
	// down to the insert, which becomes:
	var created bool
	var err error
	if temporary {
		created, err = s.store.CreateTemporaryAppIn(acct.ID, name, addr, time.Now(), expiresAt)
	} else {
		created, err = s.store.CreateAppIn(acct.ID, name, addr, time.Now())
	}
	if err != nil {
		return claimCreateFailed, "", nil
	}
	// ... unchanged from "if !created" to the end.
}
```

(Move `claimApp`'s existing doc comment onto `claimAppWith` and keep a one-line comment on the wrapper.)

`handleNewApp` switch (server.go, after `case claimReserved:` at line 3625):

```go
	case claimTemporaryReserved:
		fail("Names starting with tmp- are kept for temporary sites. Choose another name.") // COPY-REVIEW C3.1
```

`handleAPICreateApp` switch (apicli.go, after `case claimReserved:` at line 420):

```go
	case claimTemporaryReserved:
		jsonError(w, http.StatusConflict,
			"names starting with tmp- are kept for temporary sites. Use carlos deploy --temporary, or choose another name") // COPY-REVIEW C3.2
```

`handleAppRename` (appsettings.go), after the `to == "new"` block at lines 766-770:

```go
	if release.IsTemporaryName(to) {
		s.renderAppSettingsForm(w, r, http.StatusUnprocessableEntity, "general",
			"Names starting with tmp- are kept for temporary sites. Choose another name.", // COPY-REVIEW C3.1
			map[string]string{"rename": r.FormValue("to")})
		return
	}
```

and the undo at line 852 becomes `s.store.UndoRenameAppIn(acct.ID, to, app)`. `renameAdvice` (line 867) gains a first case:

```go
	case errors.Is(err, ErrTemporaryNameReserved):
		return "Names starting with tmp- are kept for temporary sites. Choose another name." // COPY-REVIEW C3.1
```

`internal/console/store.go`: add near the apps section (above `CreateApp`, line 1336):

```go
// ErrTemporaryNameReserved refuses a permanent name in the tmp- namespace
// (temporary static sites spec ruling 7). `console grant` prints it to an
// operator, so it is written as a sentence.
var ErrTemporaryNameReserved = errors.New("names starting with tmp- belong to temporary apps. A grant, a rename or a permanent claim cannot create one") // COPY-REVIEW C3.3
```

`GrantAt` (store.go:522) gains a first statement (`Grant` calls it):

```go
	if release.IsTemporaryName(app) {
		return ErrTemporaryNameReserved
	}
```

`BackfillOpsMemberships`: the claiming insert (lines 658-663) gets `AND o.app NOT LIKE 'tmp-%'` in its `WHERE`, and just before `tx.Commit()` (line 698) the skipped grants are reported:

```go
	if _, err := tx.Exec(`INSERT OR IGNORE INTO apps (app, account_id, created_by, created_at)
SELECT o.app, ?, MIN(o.address), ? FROM owners o
WHERE o.app NOT IN (SELECT app FROM apps) AND o.app NOT LIKE 'tmp-%'
GROUP BY o.app`, OpsAccountID, now.Unix()); err != nil {
		return nil, err
	}
```

```go
	// A tmp- grant never becomes a row: the namespace is reserved for
	// temporary apps, and only /new-temporary may create one (spec §3,
	// astra 7.2). Said at every start, because only an operator can revoke it.
	skipped, err := tx.Query(`SELECT DISTINCT app FROM owners WHERE app LIKE 'tmp-%' AND app NOT IN (SELECT app FROM apps) ORDER BY app`)
	if err != nil {
		return nil, err
	}
	for skipped.Next() {
		var app string
		if err := skipped.Scan(&app); err != nil {
			skipped.Close()
			return nil, err
		}
		log.Printf("console: not claiming %s for ops: names starting with tmp- belong to temporary apps. Revoke the grant with: console revoke <address> %s", app, app)
	}
	skipped.Close()
	if err := skipped.Err(); err != nil {
		return nil, err
	}
```

Add `"log"` and `"github.com/carlosframework/platform/internal/release"` to store.go's imports.

`RenameAppIn` (store.go:1751) becomes a wrapper; the body moves to `renameAppIn` with one new first check:

```go
func (s *Store) RenameAppIn(accountID int64, from, to string) error {
	return s.renameAppIn(accountID, from, to, false)
}

// UndoRenameAppIn reverses a rename that just landed (handleAppRename's
// post-commit re-check). It is the one path that may rename INTO the tmp-
// namespace, because it only ever puts back the name the app already had: a
// kept temporary app keeps its tmp- name, and renaming it away and then
// undoing must be able to land.
func (s *Store) UndoRenameAppIn(accountID int64, renamed, original string) error {
	return s.renameAppIn(accountID, renamed, original, true)
}

func (s *Store) renameAppIn(accountID int64, from, to string, undo bool) error {
	if !undo && release.IsTemporaryName(to) {
		return ErrTemporaryNameReserved
	}
	// ... the current RenameAppIn body, unchanged.
}
```

`cli.go`: after the `addRail` call in `runAdd` (lines 90-92):

```go
	if err := appRail(*app); err != nil {
		log.Fatalf("add %s: %v", host, err)
	}
```

and next to `addRail` (cli.go:1286):

```go
// appRail is `carlos add`'s side of the tmp- reservation (temporary static
// sites spec §3): a temporary app's routes come only from its instance
// records, minted through the console, so a hand-added route may never wear
// a tmp- name. Upgrading a box's binary upgrades this writer; there is no
// other copy of it.
func appRail(app string) error {
	if release.IsTemporaryName(app) {
		return fmt.Errorf("--app %s: names starting with tmp- belong to temporary apps, which get their routes from the console. carlos add cannot route one", app) // COPY-REVIEW C3.4
	}
	return nil
}
```

`apps.go`, in `runAppsCreate` after `validAppName` (line 469-471), so a refused name costs no create budget:

```go
	if release.IsTemporaryName(strings.TrimSpace(*app)) {
		log.Fatal("apps create: names starting with tmp- are kept for temporary sites. Use carlos deploy --temporary, or choose another name") // COPY-REVIEW C3.2
	}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestPermanentClaimsRefuseTheTmpNamespace|TestRenameRefusesATmpDestination|TestGrantAndBackfillRespectTheTmpNamespace|TestOwnerClaim|TestBrowserDoor|TestCreateApp|TestAppRename|TestRename|TestBackfill|TestOwnersRoundTrip' -count=1`
Expected: PASS.

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestAddRefuses' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
gofmt -l . 
git add internal/console/server.go internal/console/apicli.go internal/console/appsettings.go internal/console/store.go internal/console/tempnames_test.go cli.go cli_test.go apps.go
git commit -m "console, cli: reserve the tmp- namespace at every door that creates a name

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---
### Task 4: Per-app locks, the shared tripwire, `settleApp`, and materialize's temporary window

**Files:**
- Create: `internal/console/applocks.go`, `internal/console/settle.go`
- Modify: `internal/console/server.go:879` (two Server fields after `relayAppLocks`)
- Modify: `internal/console/materialize.go:311-325` (tripwire), `:352-381` (marker and restore cases)
- Test: `internal/console/settle_test.go` (new; its materialize tests sit there beside the helpers they use). Step 4 also runs the existing `materialize_test.go`, unedited.

**Interfaces:**
- Consumes: `Store.AppLife`, `Store.TrashAppRow` (window), `Store.SetRestoring`, `Store.FinishRestoreRow`, `Store.PurgeAppRow`, `Store.CreateTemporaryAppIn`, `AppRow.Restoring` (Task 2); `release.ReadAppTombstone`, `release.AppTombstoneKey`, `release.AppPrefix`.
- Produces:
  - `type keyedLocks struct` (zero value ready) with `func (l *keyedLocks) lock(key string) func()`
  - Server fields `appLocks keyedLocks`, `acctLocks keyedLocks`
  - `func (s *Server) lockAccount(sqid string) func()` and `func (s *Server) lockApp(sqid, app string) func()`
  - `type evidenceFunc func(ctx context.Context) bool`
  - `func isTrashMarkerKey(key string) bool`, `func bucketEvidence(keys []string) bool`
  - `func (s *Server) listEvidence(ctx context.Context) (keys []string, listed, evidence bool)`
  - `func (s *Server) doorEvidence(ctx context.Context) bool`
  - `func (s *Server) settleApp(ctx context.Context, accountID int64, sqid, app string, now time.Time, evidence evidenceFunc) error`
  - test helpers (settle_test.go, reused by Tasks 5-10): `tempApp(t, fx, app string, expires time.Time)`, `lifeOf(t, fx, app string) *AppLife`, `markerOf(t, fx, app string) *release.AppTombstone`, `always(bool) evidenceFunc`

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/settle_test.go
package console

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// tempApp seeds a temporary row in the fixture's ops account and one object
// under its prefix (a shipped site, as far as any listing can tell).
func tempApp(t *testing.T, fx *consoleFixture, app string, expires time.Time) {
	t.Helper()
	if ok, err := fx.st.CreateTemporaryAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now(), expires); err != nil || !ok {
		t.Fatalf("CreateTemporaryAppIn(%s) = %v %v", app, ok, err)
	}
	if _, err := fx.rel.Put(context.Background(), "apps/"+fx.sqid+"/"+app+"/channels/edge.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
}

func lifeOf(t *testing.T, fx *consoleFixture, app string) *AppLife {
	t.Helper()
	l, err := fx.st.AppLife(OpsAccountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func markerOf(t *testing.T, fx *consoleFixture, app string) *release.AppTombstone {
	t.Helper()
	tomb, err := release.ReadAppTombstone(context.Background(), fx.rel, fx.sqid, app)
	if err != nil {
		t.Fatal(err)
	}
	return tomb
}

func always(v bool) evidenceFunc { return func(context.Context) bool { return v } }

func TestKeyedLocksSerialiseOneKeyOnly(t *testing.T) {
	var l keyedLocks
	unlockA := l.lock("bab/tmp-a")
	other := make(chan struct{})
	go func() { l.lock("bab/tmp-b")(); close(other) }()
	select {
	case <-other:
	case <-time.After(time.Second):
		t.Fatal("a different key waited on tmp-a's lock")
	}
	var wg sync.WaitGroup
	got := make(chan struct{})
	wg.Add(1)
	go func() { defer wg.Done(); l.lock("bab/tmp-a")(); close(got) }()
	select {
	case <-got:
		t.Fatal("a second holder of tmp-a's lock did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlockA()
	wg.Wait()
	if len(l.m) != 0 {
		t.Fatalf("lock entries left behind: %v", l.m)
	}
}

func TestBucketEvidenceIgnoresTrashMarkers(t *testing.T) {
	if bucketEvidence(nil) {
		t.Error("an empty listing is not evidence")
	}
	if bucketEvidence([]string{"apps/bab/tmp-a/deleted.json", "apps/bab/x/deleted.json"}) {
		t.Error("a listing of trash markers alone is not evidence (spec §2, astra 5.2)")
	}
	if !bucketEvidence([]string{"apps/bab/tmp-a/deleted.json", "apps/bab/kass/channels/stable.json"}) {
		t.Error("one real key is evidence")
	}
	if isTrashMarkerKey("apps/bab/tmp-a/sub/deleted.json") {
		t.Error("a deleted.json below the app prefix is not the marker")
	}
}

// Spec §9: settleApp, each marker/row/restoring combination.
func TestSettleAppEachCombination(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	at := now.Add(-time.Hour)

	t.Run("live row, marker present: trashed with the marker's clock and the 3-day window", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(29*24*time.Hour))
		release.TrashApp(ctx, fx.rel, fx.sqid, "tmp-a", "paul@keymail.dev", at)
		if err := fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true)); err != nil {
			t.Fatal(err)
		}
		l := lifeOf(t, fx, "tmp-a")
		if l.DeletedAt != at.Unix() || l.PurgeFor != at.Unix() || l.PurgeAfter != at.Unix()+72*3600 {
			t.Fatalf("row = %+v", l)
		}
	})
	t.Run("live permanent row, marker present: trashed, no early purge", func(t *testing.T) {
		fx := newConsoleFixture(t)
		release.TrashApp(ctx, fx.rel, fx.sqid, "kass", "paul@keymail.dev", at)
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "kass", now, always(true))
		if l := lifeOf(t, fx, "kass"); l.DeletedAt != at.Unix() || l.PurgeAfter != 0 {
			t.Fatalf("row = %+v", l)
		}
	})
	t.Run("restoring, marker present: step 4 failed, slot released, deadline kept", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(time.Hour))
		release.TrashApp(ctx, fx.rel, fx.sqid, "tmp-a", "expiry", at)
		fx.st.TrashAppRow(OpsAccountID, "tmp-a", at)
		fx.st.SetRestoring(OpsAccountID, "tmp-a", true)
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true))
		if l := lifeOf(t, fx, "tmp-a"); l.Restoring || !l.Trashed() || l.PurgeAfter != at.Unix()+72*3600 {
			t.Fatalf("row = %+v", l)
		}
	})
	t.Run("restoring, marker gone, objects present: step 5 finished", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(time.Hour))
		fx.st.TrashAppRow(OpsAccountID, "tmp-a", at)
		fx.st.SetRestoring(OpsAccountID, "tmp-a", true)
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true))
		if l := lifeOf(t, fx, "tmp-a"); l.Trashed() || l.Restoring || l.PurgeAfter != 0 {
			t.Fatalf("row = %+v", l)
		}
	})
	t.Run("trashed, marker gone, objects present: restored elsewhere, expiry bumped", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(-time.Minute))
		fx.st.TrashAppRow(OpsAccountID, "tmp-a", at)
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true))
		l := lifeOf(t, fx, "tmp-a")
		if l.Trashed() || l.ExpiresAt != now.Add(temporaryTTLDefault).Unix() {
			t.Fatalf("row = %+v, want live with expiry now+7d", l)
		}
	})
	t.Run("trashed, no marker, no objects, evidence: purged elsewhere, row freed", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.st.CreateTemporaryAppIn(OpsAccountID, "tmp-a", "paul@keymail.dev", now, now.Add(time.Hour))
		fx.st.TrashAppRow(OpsAccountID, "tmp-a", at)
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true))
		if l := lifeOf(t, fx, "tmp-a"); l != nil {
			t.Fatalf("row = %+v, want it gone", l)
		}
	})
	t.Run("trashed, no marker, no objects, no evidence: left exactly as it is", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.st.CreateTemporaryAppIn(OpsAccountID, "tmp-a", "paul@keymail.dev", now, now.Add(time.Hour))
		fx.st.TrashAppRow(OpsAccountID, "tmp-a", at)
		before := *lifeOf(t, fx, "tmp-a")
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(false))
		if l := lifeOf(t, fx, "tmp-a"); l == nil || *l != before {
			t.Fatalf("row = %+v, want unchanged %+v", l, before)
		}
	})
	t.Run("live, no marker: nothing to settle", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(time.Hour))
		before := *lifeOf(t, fx, "tmp-a")
		fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true))
		if l := lifeOf(t, fx, "tmp-a"); *l != before {
			t.Fatalf("row = %+v, want unchanged", l)
		}
	})
	t.Run("unreadable marker: an error, and nothing changes", func(t *testing.T) {
		fx := newConsoleFixture(t)
		tempApp(t, fx, "tmp-a", now.Add(time.Hour))
		fx.rel.Put(ctx, release.AppTombstoneKey(fx.sqid, "tmp-a"), []byte("{"), "")
		before := *lifeOf(t, fx, "tmp-a")
		if err := fx.srv.settleApp(ctx, OpsAccountID, fx.sqid, "tmp-a", now, always(true)); err == nil {
			t.Fatal("settleApp believed an unparseable marker")
		}
		if l := lifeOf(t, fx, "tmp-a"); *l != before {
			t.Fatalf("row = %+v, want unchanged", l)
		}
	})
}

// Spec §9 "Materialize": a marker found for a temporary row sets the 3-day
// window from the marker's clock; for a permanent row, leaves it 0.
func TestMaterializeSetsTheTemporaryWindowFromTheMarker(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	id, sqid, err := domains.MintAccount(ctx, rel, "Testco", "paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	MaterializeAccounts(ctx, rel, st)
	st.CreateTemporaryAppIn(id, "tmp-a", "paul@keymail.dev", now, now.Add(30*24*time.Hour))
	st.CreateAppIn(id, "perm", "paul@keymail.dev", now)
	at := now.Add(time.Hour)
	for _, app := range []string{"tmp-a", "perm"} {
		rel.Put(ctx, "apps/"+sqid+"/"+app+"/channels/edge.json", []byte(`{}`), "")
		if err := release.TrashApp(ctx, rel, sqid, app, "paul@keymail.dev", at); err != nil {
			t.Fatal(err)
		}
	}
	if err := MaterializeApps(ctx, rel, st); err != nil {
		t.Fatal(err)
	}
	if l, _ := st.AppLife(id, "tmp-a"); l.PurgeFor != at.Unix() || l.PurgeAfter != at.Unix()+72*3600 {
		t.Fatalf("temporary row = %+v, want the window from the marker's clock", l)
	}
	if l, _ := st.AppLife(id, "perm"); l.PurgeAfter != 0 || l.PurgeFor != 0 {
		t.Fatalf("permanent row = %+v, want no window", l)
	}
}

// The tripwire ignores trash markers: a bucket holding nothing else is not
// evidence that anything was purged.
func TestMaterializeHoldsPurgesOnABucketOfMarkers(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	id, sqid, _ := domains.MintAccount(ctx, rel, "Testco", "paul@keymail.dev", now)
	MaterializeAccounts(ctx, rel, st)
	st.CreateAppIn(id, "gamma", "paul@keymail.dev", now)
	st.TrashAppRow(id, "gamma", now)
	release.TrashApp(ctx, rel, sqid, "somebody-else", "paul@keymail.dev", now)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if err := MaterializeApps(ctx, rel, st); err != nil {
		t.Fatal(err)
	}
	if trashed, _ := st.HasTrashedAppIn(id, "gamma"); !trashed {
		t.Fatal("a bucket holding only trash markers released a held name")
	}
	if !strings.Contains(logged.String(), "CARLOS_DEPLOYMENT_BUCKET") {
		t.Fatalf("the hold was silent:\n%s", logged.String())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestKeyedLocksSerialiseOneKeyOnly|TestBucketEvidenceIgnoresTrashMarkers|TestSettleAppEachCombination|TestMaterializeSetsTheTemporaryWindowFromTheMarker|TestMaterializeHoldsPurgesOnABucketOfMarkers' -count=1`
Expected: FAIL to compile: `undefined: keyedLocks`, `undefined: evidenceFunc`, `undefined: bucketEvidence`, `fx.srv.settleApp undefined`.

- [ ] **Step 3: Implement**

Create `internal/console/applocks.go`:

```go
package console

import "sync"

// keyedLocks is a refcounted mutex per string key: storelock.go's shape with
// the key built by the caller. Entries drop at zero references, so an app
// locked once does not hold a mutex for the life of the process. The zero
// value is ready, which keeps &Server{} literals in tests safe.
//
// IN-PROCESS ONLY, like storeWalkLocks: temporary static sites spec §2 assumes
// one console per deployment bucket, which is how every deployment runs.
type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until key's mutex is held and returns the release:
//
//	defer s.lockApp(acct.Sqid, app)()
func (l *keyedLocks) lock(key string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = make(map[string]*keyedLock)
	}
	e := l.m[key]
	if e == nil {
		e = &keyedLock{}
		l.m[key] = e
	}
	e.refs++
	l.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		l.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
}

// lockAccount serialises counting temporary apps against creating or
// restoring one, which is what makes the cap exact (spec §3, §6).
//
// LOCK ORDER: account before app, never the other way round. Only
// /new-temporary and restoreApp take this lock.
func (s *Server) lockAccount(sqid string) func() { return s.acctLocks.lock(sqid) }

// lockApp is the per-app mutex every lifecycle transition takes: keep, ttl,
// restore, trash, the purge door and each step of the expiry pass (spec §5).
func (s *Server) lockApp(sqid, app string) func() { return s.appLocks.lock(sqid + "/" + app) }
```

In `internal/console/server.go`, after `relayAppLocks sync.Map` (line 879):

```go
	// appLocks and acctLocks are the temporary-app lifecycle locks
	// (applocks.go). Zero values are ready.
	appLocks  keyedLocks
	acctLocks keyedLocks
```

Create `internal/console/settle.go`:

```go
package console

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// evidenceFunc answers the empty-bucket tripwire (temporary static sites spec
// §2): does the apps/ listing hold at least one key that is not a trash
// marker? Every branch that reasons from absence to "the purge finished" asks
// it first, and an empty or failed listing is "no evidence".
type evidenceFunc func(ctx context.Context) bool

// isTrashMarkerKey reports whether key is some app's trash marker,
// apps/<sqid>/<app>/deleted.json exactly.
func isTrashMarkerKey(key string) bool {
	parts := strings.SplitN(key, "/", 4)
	return len(parts) == 4 && parts[0] == "apps" && key == release.AppTombstoneKey(parts[1], parts[2])
}

// bucketEvidence is the tripwire over a listing already taken. Markers do not
// count: they are the one thing this feature writes into a bucket that holds
// nothing else, so a wrong, empty bucket would otherwise vouch for itself
// with the pass's own markers (astra 5.2).
func bucketEvidence(keys []string) bool {
	for _, key := range keys {
		if !isTrashMarkerKey(key) {
			return true
		}
	}
	return false
}

// listEvidence lists apps/ once. listed is false when the listing failed;
// evidence is the tripwire's answer, false for a failed listing too.
func (s *Server) listEvidence(ctx context.Context) (keys []string, listed, evidence bool) {
	if s.cfg.Releases == nil {
		return nil, false, false
	}
	keys, err := s.cfg.Releases.List(ctx, "apps/")
	if err != nil {
		log.Printf("console: list apps/ for the empty-bucket tripwire: %v", err)
		return nil, false, false
	}
	return keys, true, bucketEvidence(keys)
}

// doorEvidence is the evidenceFunc a door passes to settleApp: it lists only
// if settleApp actually reaches an absence branch.
func (s *Server) doorEvidence(ctx context.Context) bool {
	_, _, ev := s.listEvidence(ctx)
	return ev
}

// settleApp brings one app's row into line with its trash marker before any
// transition acts (spec §2 "Every transition settles first", §6). It is
// MaterializeApps for one app, plus the restoring cases. The CALLER holds
// s.lockApp(sqid, app), and re-reads the row afterwards: what it listed
// before the lock is only a hint.
//
//	marker, row live            -> trashed with the marker's clock (and the
//	                               3-day window if temporary, TrashAppRow)
//	marker, row restoring       -> restore step 4 failed: restoring = 0, the
//	                               app stays trashed with its deadline
//	no marker, row trashed, keys -> restored elsewhere, or step 5 failed:
//	                               FinishRestoreRow
//	no marker, row trashed, none -> purged elsewhere: PurgeAppRow, only if
//	                               the tripwire finds evidence
//	no marker, row live         -> nothing
//
// An unreadable marker is an error and changes nothing.
func (s *Server) settleApp(ctx context.Context, accountID int64, sqid, app string, now time.Time, evidence evidenceFunc) error {
	if s.cfg.Releases == nil {
		return nil
	}
	life, err := s.store.AppLife(accountID, app)
	if err != nil || life == nil {
		return err
	}
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return err
	}
	if tomb != nil {
		switch {
		case !life.Trashed():
			if err := s.store.TrashAppRow(accountID, app, tomb.DeletedAt); err != nil {
				return err
			}
			log.Printf("console: %s/%s is in the trash in the bucket; marking it trashed here", sqid, app)
		case life.Restoring:
			if _, err := s.store.SetRestoring(accountID, app, false); err != nil {
				return err
			}
			log.Printf("console: %s/%s: a restore did not remove the trash marker; it stays in the trash", sqid, app)
		}
		return nil
	}
	if !life.Trashed() {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, release.AppPrefix(sqid, app))
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		if err := s.store.FinishRestoreRow(accountID, app, now); err != nil {
			return err
		}
		log.Printf("console: %s/%s has no trash marker and still has objects; restoring it here", sqid, app)
		return nil
	}
	if !evidence(ctx) {
		log.Printf("console: %s/%s has no trash marker and no objects, but the apps/ listing holds nothing else either; "+
			"leaving the row. Is CARLOS_DEPLOYMENT_BUCKET pointing at the right bucket?", sqid, app)
		return nil
	}
	if err := s.store.PurgeAppRow(accountID, app); err != nil {
		return err
	}
	log.Printf("console: %s/%s is gone from the bucket; releasing the name here", sqid, app)
	return nil
}
```

In `internal/console/materialize.go`, the tripwire (line 311) becomes the shared helper:

```go
	purgesHeld := !bucketEvidence(keys)
```

and its log line (line 322-323) keeps its text but its comment gains: "Trash markers do not count as evidence (bucketEvidence, settle.go): they are the one thing the temporary-app pass writes into a bucket." The marker case (lines 352-371) handles a restoring row, and the restore case (lines 376-381) uses `FinishRestoreRow`:

```go
		case bs.marker:
			tomb, err := release.ReadAppTombstone(ctx, s, r.Sqid, r.App)
			if err != nil {
				log.Printf("console: leaving %s/%s alone: %v", r.Sqid, r.App, err)
				continue
			}
			if tomb == nil {
				continue // restored between the listing and the read
			}
			if r.Deleted {
				// A restore that crashed before deleting the marker: release
				// its cap slot; the app stays in the Trash (spec §6).
				if r.Restoring {
					if _, err := st.SetRestoring(r.AccountID, r.App, false); err != nil {
						log.Printf("console: clear restoring on %s/%s: %v", r.Sqid, r.App, err)
					}
				}
				continue
			}
			// The clock comes from the MARKER. TrashAppRow also sets the
			// 3-day window when the row is temporary (spec §5 "Materialize").
			if err := st.TrashAppRow(r.AccountID, r.App, tomb.DeletedAt); err != nil {
				log.Printf("console: mark %s/%s trashed: %v", r.Sqid, r.App, err)
				continue
			}
			log.Printf("console: %s/%s is in the trash in the bucket — marking it trashed here", r.Sqid, r.App)

		case !r.Deleted:
			continue // (d), and the ordinary live app: no marker, nothing to do

		case bs.anyKeys:
			// Restored elsewhere (a headless restore), or a console restore
			// that failed its last step. A temporary row gets restore step 2
			// here too (spec §6).
			if err := st.FinishRestoreRow(r.AccountID, r.App, time.Now()); err != nil {
				log.Printf("console: restore %s/%s: %v", r.Sqid, r.App, err)
				continue
			}
			log.Printf("console: %s/%s has no trash marker and still has objects — restoring it here", r.Sqid, r.App)
```

(The two existing log lines keep their current text; they are operator logs this plan does not rewrite.)

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestKeyedLocksSerialiseOneKeyOnly|TestBucketEvidenceIgnoresTrashMarkers|TestSettleAppEachCombination|TestMaterialize' -count=1`
Expected: PASS, including the existing `TestMaterializeAppsConverges` and `TestMaterializeAppsRefusesAnEmptyBucket`.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console
git add internal/console/applocks.go internal/console/settle.go internal/console/server.go internal/console/materialize.go internal/console/settle_test.go
git commit -m "console: per-app locks, shared tripwire, settleApp, temporary window in materialize

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: `POST /api/cli/apps/{account}/new-temporary`

**Files:**
- Create: `internal/console/apitemporary.go`
- Modify: `internal/console/server.go:456` (`Config`: add `TemporaryApps`)
- Modify: `internal/console/authcli.go:482` (register the route after `/new`)
- Modify: `internal/console/authcli.go:111-135` (budget constants), `:325-331` (`cliRates` fields), `:366-368` (constructors); `internal/console/svcprincipal.go:387` (add `allowTemporaryCreate` beside `allowCreate`)
- Modify: `cmd/console/main.go:267-300` (Config literal), `:28-68` (doc comment)
- Test: `internal/console/apitemporary_test.go` (new)

**Interfaces:**
- Consumes: `claimAppWith`, `claimTemporaryReserved` (Task 3); `lockAccount` (Task 4); `Store.LiveTemporaryApps`, `Store.AppLife`, `temporaryTTLDefault` (Task 2); `release.IsTemporaryName`, `release.TemporaryAppPrefix`, `release.RouteAccount` (adopt.go:862); `provision.ValidHostShape`; `apiPrincipalAccount`, `auditActor`, `readJSONStrictLimit`, `normalizeAppName`, `apexHeldSentence`, `openRegistry`.
- Produces:
  - `Config.TemporaryApps bool`
  - `const temporaryTTLMin = time.Hour`, `const temporaryTTLMax = 30 * 24 * time.Hour`, `const temporaryAppCap = 20`
  - `func temporaryTTL(seconds int64, allowDefault bool) (time.Duration, error)` and `var errTTLBounds error`
  - `func validTemporaryName(name string) bool`
  - `type temporaryCapError struct{ Live []AppLife }` with `Error() string`
  - `func (s *Server) temporaryCapCheck(accountID int64) error` (caller holds `lockAccount`)
  - `func (s *Server) accountAppHasRoutes(sqid, app string) (bool, error)`
  - `func (s *Server) handleAPICreateTemporaryApp(w http.ResponseWriter, r *http.Request)`
  - `const cliTemporaryCreateBurst = 50`; `cliRates.tempCreate *rateLimiter`; `func (s *Server) allowTemporaryCreate(p Principal, now time.Time) bool`
  - Wire: request `{"name": string, "ttl_seconds": int}` (unknown fields refused); 200 `{"account", "app", "url", "expires_at"}` (RFC 3339); 409 bodies carry `"code": "name_taken"` or `"code": "cap"`; 404 while `CARLOS_TEMPORARY_APPS` is not `1`.

**Separate create budget (spec ruling 8).** `/new-temporary` does **not**
spend `allowCreate`'s 10-a-day budget (`authcli.go:119`). It has its own
budget of 50 per principal per `cliCreateWindow`. It is keyed on
`principalKey(p)` for persons and service principals alike, so a key
rotation gets no fresh budget, and it lives in a separate limiter, so
temporary creates and permanent creates never spend each other's
budget. The code for Step 3:

```go
// authcli.go, beside cliCreateBurst:

	// cliTemporaryCreateBurst bounds temporary-app claim ATTEMPTS per
	// principal per day (spec ruling 8, Paul 2026-09-26). Its own budget,
	// not cliCreateBurst's: the scratchpad use is an agent in a loop, and
	// ten a day would refuse it by lunchtime. The live cap (20) bounds
	// storage while apps live; this bounds churn, since a trashed
	// temporary app still holds storage for its 3-day window, so the
	// worst case is about 150 trashed-but-unpurged apps per principal.
	cliTemporaryCreateBurst = 50

// cliRates, beside svcCreate:
	tempCreate *rateLimiter

// the constructor at :366, beside create:
		tempCreate: newRateLimiter(cliTemporaryCreateBurst, cliCreateWindow),

// svcprincipal.go, after allowCreate:

// allowTemporaryCreate is /new-temporary's budget: one limiter for both
// principal kinds, keyed like allowCreate (principalKey), separate from it
// so neither kind of create spends the other's day.
func (s *Server) allowTemporaryCreate(p Principal, now time.Time) bool {
	return s.cli.tempCreate.allow(principalKey(p), now)
}
```

Tests, added to Step 1's file:

```go
func TestTemporaryCreateHasOwnBudget(t *testing.T) {
	fx, token := temporaryFixture(t)
	// Attempts, not successes, spend the budget (cliCreateBurst's rule):
	// past the live cap of 20 these are 409s, and they still count.
	for i := 0; i < cliTemporaryCreateBurst; i++ {
		status, out := createTemporary(t, fx, token, fmt.Sprintf("tmp-b%d", i), 0)
		if status == http.StatusTooManyRequests {
			t.Fatalf("temporary attempt %d refused by the rate limit: %v", i, out)
		}
	}
	if status, out := createTemporary(t, fx, token, "tmp-over", 0); status != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d %v, want 429", cliTemporaryCreateBurst+1, status, out)
	}
	// The permanent budget is untouched by all of that.
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new",
		map[string]any{"name": "permanent-one"}, token)
	if status == http.StatusTooManyRequests {
		t.Fatalf("/new refused after temporary creates: %v; the budgets must be separate", out)
	}
}
```

Add `"fmt"` to the test file's imports if Step 1's list lacks it.

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/apitemporary_test.go
package console

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

func temporaryFixture(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.TemporaryApps = true
	return fx, cliToken(t, fx, "paul@keymail.dev", "code-"+strings.ReplaceAll(t.Name(), "/", "-"))
}

func createTemporary(t *testing.T, fx *consoleFixture, token, name string, ttl int64) (int, map[string]any) {
	t.Helper()
	return postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new-temporary",
		map[string]any{"name": name, "ttl_seconds": ttl}, token)
}

func TestTemporaryRouteIsOffUntilSwitchedOn(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-temp-off")
	status, h, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new-temporary", token, `{"name":"tmp-docs"}`)
	assertNotFound(t, "feature off", canonicalNotFound(t), status, h, body)
	if l := lifeOf(t, fx, "tmp-docs"); l != nil {
		t.Fatal("the switched-off route created a row")
	}
}

func TestTemporaryCreateSetsTheExpiryInTheClaim(t *testing.T) {
	fx, token := temporaryFixture(t)
	before := time.Now()
	status, out := createTemporary(t, fx, token, "tmp-docs", 0)
	if status != http.StatusOK {
		t.Fatalf("create = %d %v", status, out)
	}
	exp, err := time.Parse(time.RFC3339, str(t, out, "expires_at"))
	if err != nil {
		t.Fatalf("expires_at %q: %v", out["expires_at"], err)
	}
	if d := exp.Sub(before); d < temporaryTTLDefault-time.Minute || d > temporaryTTLDefault+time.Minute {
		t.Fatalf("default expiry is %v away, want 7 days", d)
	}
	if l := lifeOf(t, fx, "tmp-docs"); l == nil || l.ExpiresAt != exp.Unix() {
		t.Fatalf("row = %+v, want expires_at %d", l, exp.Unix())
	}
	if p, err := release.GetPipeline(t.Context(), fx.rel, fx.pub, fx.sqid, "tmp-docs"); err != nil || p == nil {
		t.Fatalf("a new temporary app gets the default pipeline like any new app: %v %v", p, err)
	}
}

// Review Focus 1.
func TestTemporaryTTLBounds(t *testing.T) {
	for secs, ok := range map[int64]bool{
		0: true, 3599: false, 3600: true, 2592000: true, 2592001: false, -1: false, 1 << 62: false,
	} {
		if _, err := temporaryTTL(secs, true); (err == nil) != ok {
			t.Errorf("temporaryTTL(%d) = %v, want ok=%v", secs, err, ok)
		}
	}
	if _, err := temporaryTTL(0, false); err == nil {
		t.Error("ttl 0 is only the default at create, never for carlos apps ttl")
	}
	fx, token := temporaryFixture(t)
	if status, _ := createTemporary(t, fx, token, "tmp-short", 3599); status != http.StatusBadRequest {
		t.Fatalf("ttl 3599 = %d, want 400", status)
	}
	if status, _ := createTemporary(t, fx, token, "tmp-huge", 1<<62); status != http.StatusBadRequest {
		t.Fatalf("ttl 1<<62 = %d, want 400", status)
	}
	if l := lifeOf(t, fx, "tmp-huge"); l != nil {
		t.Fatal("a refused ttl created a row")
	}
}

// Review Focus 2.
func TestTemporaryCreateNameShapes(t *testing.T) {
	fx, token := temporaryFixture(t)
	for _, name := range []string{"docs", "tmp-", "tmp-abc-", "tmp-" + strings.Repeat("a", 29), "tmp_docs"} {
		if status, out := createTemporary(t, fx, token, name, 0); status != http.StatusBadRequest {
			t.Errorf("name %q = %d %v, want 400", name, status, out)
		}
	}
	if status, out := createTemporary(t, fx, token, "  TMP-Docs ", 0); status != http.StatusOK || out["app"] != "tmp-docs" {
		t.Fatalf("TMP-Docs = %d %v, want 200 creating tmp-docs", status, out)
	}
}

func TestTemporaryCreateRefusesUnknownFields(t *testing.T) {
	fx, token := temporaryFixture(t)
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new-temporary",
		map[string]any{"name": "tmp-cp", "control_plane": true}, token)
	if status != http.StatusBadRequest || !strings.Contains(str(t, out, "error"), "control_plane") {
		t.Fatalf("control_plane on /new-temporary = %d %v, want 400 naming the field", status, out)
	}
}

// Spec §9: any key under the prefix refuses, including a manifest with no
// channel pointer, and the owner role does not exempt it (paul owns ops).
func TestTemporaryCreateRefusesAnyKeyUnderThePrefix(t *testing.T) {
	fx, token := temporaryFixture(t)
	if _, err := fx.rel.Put(t.Context(), "apps/"+fx.sqid+"/tmp-shipped/releases/v1/manifest.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	status, out := createTemporary(t, fx, token, "tmp-shipped", 0)
	if status != http.StatusConflict || out["code"] != "name_taken" {
		t.Fatalf("create over an unpromoted release = %d %v, want 409 name_taken", status, out)
	}
	if l := lifeOf(t, fx, "tmp-shipped"); l != nil {
		t.Fatal("the owner adopted release history into a temporary app")
	}
}

// Spec §3 (astra 5.1): a route-only service of the same account and app, with
// no row and no bucket objects, refuses. Another account's route does not.
func TestTemporaryCreateRefusesARouteOfTheSameAccount(t *testing.T) {
	fx, token := temporaryFixture(t)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "svc.example.com", Kind: "service", Status: "ready", App: "tmp-svc", Account: fx.sqid, Addr: "127.0.0.1:9"},
		{Host: "other.example.com", Kind: "service", Status: "ready", App: "tmp-other", Account: "bzz", Addr: "127.0.0.1:9"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if status, out := createTemporary(t, fx, token, "tmp-svc", 0); status != http.StatusConflict {
		t.Fatalf("same-account route = %d %v, want 409", status, out)
	}
	if status, out := createTemporary(t, fx, token, "tmp-other", 0); status != http.StatusOK {
		t.Fatalf("another account's route = %d %v, want 200", status, out)
	}
}

// "Could not check" is not "no routes".
func TestTemporaryCreateRefusesWhenTheRegistryCannotBeRead(t *testing.T) {
	fx, token := temporaryFixture(t)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Registry = filepath.Join(notADir, "registry.db")
	if status, out := createTemporary(t, fx, token, "tmp-blind", 0); status != http.StatusBadGateway {
		t.Fatalf("unreadable registry = %d %v, want 502", status, out)
	}
	if l := lifeOf(t, fx, "tmp-blind"); l != nil {
		t.Fatal("created without checking the routes")
	}
}

// Spec §9: the cap refuses the 21st and is exact under concurrent creates.
func TestTemporaryCapIsExactUnderConcurrentCreates(t *testing.T) {
	fx, token := temporaryFixture(t)
	now := time.Now()
	for i := 0; i < 18; i++ {
		if ok, err := fx.st.CreateTemporaryAppIn(OpsAccountID, fmt.Sprintf("tmp-seed%02d", i), "paul@keymail.dev", now, now.Add(time.Hour)); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	var wg sync.WaitGroup
	statuses := make([]int, 5)
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i], _ = createTemporary(t, fx, token, fmt.Sprintf("tmp-race%d", i), 0)
		}(i)
	}
	wg.Wait()
	won := 0
	for _, s := range statuses {
		if s == http.StatusOK {
			won++
		}
	}
	if won != 2 {
		t.Fatalf("statuses = %v, want exactly 2 of 5 to fit under the cap of 20", statuses)
	}
	live, _ := fx.st.LiveTemporaryApps(OpsAccountID)
	if len(live) != temporaryAppCap {
		t.Fatalf("%d live temporary apps, want %d", len(live), temporaryAppCap)
	}
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new-temporary", map[string]any{"name": "tmp-21st"}, token)
	msg := str(t, out, "error")
	if status != http.StatusConflict || out["code"] != "cap" || !strings.Contains(msg, "tmp-seed00") {
		t.Fatalf("21st = %d %v, want 409 cap listing each app with its expiry", status, out)
	}
}

// Review Focus 5.
func TestAppScopedServiceCannotClaimATemporaryApp(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.TemporaryApps = true
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/new-temporary"
	appTok := serviceToken(t, fx.st, OpsAccountID, "kass-ci", "kass", svcrole.Publish)
	status, h, body := rawReq(t, http.MethodPost, u, appTok, `{"name":"tmp-ci"}`)
	assertNotFound(t, "app-scoped credential claiming a temporary app", canonicalNotFound(t), status, h, body)
	if l := lifeOf(t, fx, "tmp-ci"); l != nil {
		t.Fatal("an app-scoped credential claimed a temporary app")
	}
	acctTok := serviceToken(t, fx.st, OpsAccountID, "pages", "", svcrole.Publish)
	if status, _, body := rawReq(t, http.MethodPost, u, acctTok, `{"name":"tmp-ci"}`); status != http.StatusOK {
		t.Fatalf("account-scoped Publish credential = %d %s, want 200", status, body)
	}
}
```

`rawReq(t, method, u, bearer, body) (int, http.Header, string)`, `canonicalNotFound(t) notFound404` and `assertNotFound(t, what, want, status, h, body)` are the existing helpers at `internal/console/apiinstances_test.go:42-96`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryRouteIsOffUntilSwitchedOn|TestTemporaryCreate|TestTemporaryTTLBounds|TestTemporaryCapIsExactUnderConcurrentCreates|TestAppScopedServiceCannotClaimATemporaryApp' -count=1`
Expected: FAIL to compile: `fx.srv.cfg.TemporaryApps undefined`, `undefined: temporaryTTL`, `undefined: temporaryAppCap`.

- [ ] **Step 3: Implement**

`internal/console/server.go`, in `Config` (after `StoreMaxPerApp`, line 605):

```go
	// TemporaryApps turns on POST /api/cli/apps/{account}/new-temporary
	// (temporary static sites spec §3). Off by default, and only switched on
	// after every box runs a binary that carries the tmp- reservation and
	// every registry has been scanned clean (the rollout steps). The expiry
	// pass runs either way, so apps created while it was on still expire.
	TemporaryApps bool
```

`cmd/console/main.go`, in the `console.Config` literal (after `StoreOperators`):

```go
		TemporaryApps:             os.Getenv("CARLOS_TEMPORARY_APPS") == "1",
```

and add to the header doc comment (lines 28-68): `CARLOS_TEMPORARY_APPS=1 turns on temporary apps (carlos deploy --temporary); off by default, see the temporary static sites rollout.`

`internal/console/authcli.go`, after line 482:

```go
	// Temporary apps (temporary static sites spec §3). A separate route, not a
	// field on /new: /new's decoder accepts unknown fields, so an older
	// console would take "temporary" silently and create a permanent app. An
	// older console answers this route 404 and the CLI stops there.
	s.cliRoute("POST /api/cli/apps/{account}/new-temporary", svcrole.Allow(svcrole.Publish), s.handleAPICreateTemporaryApp)
```

Create `internal/console/apitemporary.go`:

```go
package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The bounds are spec ruling 3: default 7 days (temporaryTTLDefault,
// tempstore.go), at least an hour, at most 30 days, and at most 20 live
// temporary apps in an account.
const (
	temporaryTTLMin = time.Hour
	temporaryTTLMax = 30 * 24 * time.Hour
	temporaryAppCap = 20
)

var errTTLBounds = errors.New("ttl_seconds must be between 1 hour (3600) and 30 days (2592000)") // COPY-REVIEW C5.1

// temporaryTTL reads a request's ttl_seconds. Compared as seconds before any
// multiplication, so no value can overflow a Duration on its way to being
// refused. 0 is the default only where allowDefault says so (create).
func temporaryTTL(seconds int64, allowDefault bool) (time.Duration, error) {
	if seconds == 0 && allowDefault {
		return temporaryTTLDefault, nil
	}
	if seconds < int64(temporaryTTLMin/time.Second) || seconds > int64(temporaryTTLMax/time.Second) {
		return 0, errTTLBounds
	}
	return time.Duration(seconds) * time.Second, nil
}

// validTemporaryName is the name rule on top of release.ValidApp: in the tmp-
// namespace, something after the prefix, and a DNS label, because the name
// becomes the first label of the app's platform host.
func validTemporaryName(name string) bool {
	return release.IsTemporaryName(name) && name != release.TemporaryAppPrefix &&
		release.ValidApp(name) && provision.ValidHostShape(name)
}

// temporaryCapError is the cap's refusal. It lists each live temporary app
// with its expiry, so the person refused can see what to keep or delete.
type temporaryCapError struct{ Live []AppLife }

func (e *temporaryCapError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "this account already has %d temporary apps, the most it can hold. "+
		"Make one permanent with carlos apps keep, or delete one with carlos apps delete. They are:", len(e.Live)) // COPY-REVIEW C5.2
	for _, l := range e.Live {
		fmt.Fprintf(&b, "\n  %s  expires %s", l.App, time.Unix(l.ExpiresAt, 0).UTC().Format("2006-01-02 15:04 UTC")) // COPY-REVIEW C5.3
	}
	return b.String()
}

// temporaryCapCheck refuses when the account is at the cap. The CALLER holds
// s.lockAccount(sqid), which is what makes count-then-insert exact (spec §3).
func (s *Server) temporaryCapCheck(accountID int64) error {
	live, err := s.store.LiveTemporaryApps(accountID)
	if err != nil {
		return err
	}
	if len(live) >= temporaryAppCap {
		return &temporaryCapError{Live: live}
	}
	return nil
}

// accountAppHasRoutes is appHasRoutes (appsettings.go:711) scoped to one
// account: any route in THIS console's registry whose account
// (release.RouteAccount) is sqid and whose app is app, platform apex
// included. A registry that cannot be opened or listed is an error, never
// "no routes" (spec §3, astra 5.1). It is a second line behind the tmp-
// namespace, not the proof: routes hand-added on other boxes are invisible
// here.
func (s *Server) accountAppHasRoutes(sqid, app string) (bool, error) {
	if s.cfg.Registry == "" {
		return false, errors.New("console: no registry configured")
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return false, err
	}
	routes, err := reg.List()
	if err != nil {
		return false, err
	}
	for _, rt := range routes {
		if rt.App == app && release.RouteAccount(rt) == sqid {
			return true, nil
		}
	}
	return false, nil
}

// handleAPICreateTemporaryApp is POST /api/cli/apps/{account}/new-temporary
// (spec §3): a FRESH claim of a tmp- name, never an adoption, with the expiry
// in the same insert. It shares claimApp's checks through claimAppWith and
// takes no control_plane, place or build_probe: its strict decoder refuses
// them by name.
func (s *Server) handleAPICreateTemporaryApp(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.TemporaryApps {
		http.NotFound(w, r)
		return
	}
	p, acct, ok := s.apiPrincipalAccount(w, r)
	if !ok {
		return
	}
	// An app-scoped credential claiming a new name is account authority it
	// was not given: the byte-identical 404, exactly as /new (apicli.go:345).
	if p.Kind == PrincipalService && p.App != "" {
		http.NotFound(w, r)
		return
	}
	addr := auditActor(p, acct)
	now := time.Now()
	if !s.allowTemporaryCreate(p, now) {
		jsonError(w, http.StatusTooManyRequests,
			"temporary app limit reached for today. Try again tomorrow, or deploy to a temporary app you already have") // COPY-REVIEW C5.4
		return
	}
	var req struct {
		Name       string `json:"name"`
		TTLSeconds int64  `json:"ttl_seconds"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	name := normalizeAppName(req.Name)
	if !validTemporaryName(name) {
		jsonError(w, http.StatusBadRequest,
			"a temporary app's name is tmp- followed by lowercase letters, digits and dashes, 32 characters in all, ending in a letter or digit") // COPY-REVIEW C5.5
		return
	}
	ttl, err := temporaryTTL(req.TTLSeconds, true)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"this console has no deployment bucket, so it cannot create a temporary app") // COPY-REVIEW C5.6
		return
	}
	defer s.lockAccount(acct.Sqid)()
	if err := s.temporaryCapCheck(acct.ID); err != nil {
		var capErr *temporaryCapError
		if errors.As(err, &capErr) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": capErr.Error(), "code": "cap"})
			return
		}
		log.Printf("console: temporary create %s: count: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not count this account's temporary apps. Nothing was created. Try again") // COPY-REVIEW C5.7
		return
	}
	switch wired, err := s.accountAppHasRoutes(acct.Sqid, name); {
	case err != nil:
		log.Printf("console: temporary create %s/%s: routes: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusBadGateway, "could not check the routes for that name, so nothing was created. Try again") // COPY-REVIEW C5.8
		return
	case wired:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a route in this account already serves " + name + ", so it cannot be a temporary app. Choose another name", // COPY-REVIEW C5.9
			"code":  "name_taken",
		})
		return
	}
	outcome, _, held := s.claimAppWith(r.Context(), acct, name, addr, "", false, now.Add(ttl))
	switch outcome {
	case claimOK:
	case claimInvalid:
		jsonError(w, http.StatusBadRequest,
			"a temporary app's name is tmp- followed by lowercase letters, digits and dashes, 32 characters in all, ending in a letter or digit") // COPY-REVIEW C5.5
		return
	case claimReserved:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "that name is reserved", "code": "name_taken"})
		return
	case claimTaken:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "that name is taken", "code": "name_taken"})
		return
	case claimApexHeld:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "that name is not free: " + apexHeldSentence(s.apexHost(acct.Sqid, name), held),
			"code":  "name_taken",
		})
		return
	case claimStoreFailed:
		jsonError(w, http.StatusBadGateway, "could not check the release store. Nothing was created. Try again") // COPY-REVIEW C5.10
		return
	default:
		jsonError(w, http.StatusInternalServerError, "could not create the app. Try again") // COPY-REVIEW C5.11
		return
	}
	life, err := s.store.AppLife(acct.ID, name)
	if err != nil || life == nil || !life.Temporary() {
		log.Printf("console: temporary create %s/%s: read back expiry: %v %+v", acct.Sqid, name, err, life)
		jsonError(w, http.StatusInternalServerError,
			"the app was created but its expiry could not be read back. Check carlos apps list before you ship to it") // COPY-REVIEW C5.12
		return
	}
	expires := time.Unix(life.ExpiresAt, 0).UTC()
	s.audit(acct, name, addr, "create", "created temporary app "+name+", expiring "+expires.Format("2006-01-02 15:04 UTC")+" (cli)") // COPY-REVIEW C5.13
	writeJSON(w, http.StatusOK, map[string]any{
		"account":    acct.Sqid,
		"app":        name,
		"url":        s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(name),
		"expires_at": expires.Format(time.RFC3339),
	})
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryRouteIsOffUntilSwitchedOn|TestTemporaryCreate|TestTemporaryTTLBounds|TestTemporaryCapIsExactUnderConcurrentCreates|TestAppScopedServiceCannotClaimATemporaryApp|TestEveryCLIDoorNamesItsRoles|TestAppScopedServiceCannotClaimANewApp' -count=1`
Expected: PASS.

Run: `GOCACHE=$TMPDIR/gocache go build ./cmd/console/`
Expected: builds.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console cmd/console
git add internal/console/apitemporary.go internal/console/apitemporary_test.go internal/console/server.go internal/console/authcli.go internal/console/svcprincipal.go cmd/console/main.go
git commit -m "console: /new-temporary behind CARLOS_TEMPORARY_APPS, exact cap, route check

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---
### Task 6: Temporary apps stay static, platform-hosted, and unprotected

Spec §4: on a row with `expires_at > 0`, every server mutation path in the table refuses, each refusal names `carlos apps keep`, and keep lifts them all. Rename, move and the control-plane setter refuse in the shared store operation too, under the per-app mutex.

**Files:**
- Create: `internal/console/temprefusal.go`
- Modify: `internal/console/apicli.go:1653-1656` (`handleAPIShip`, after the kind check)
- Modify: `internal/console/apiinstances.go:693-697` (`handleAPIInstanceCreate`, after `ValidHost`), `:1751` (`handleAPIInstanceEnable`, before the private-storage block)
- Modify: `internal/console/instanceprivatestore.go:176` (`instanceStoreProvision`, first statement)
- Modify: `internal/console/apistore.go:363-367` (`handleAPIStoreCreate`), `:764-768` (`handleAPIStoreGrant`); `internal/console/apistore_provision.go:15-19` (`handleAPIStoreProvision`)
- Modify: `internal/console/apidomains.go:258-262` (`handleAPIDomainAttach`); `internal/console/domainattach.go:102-104` (`attachDomain`, after `bucketRefusal`)
- Modify: `internal/console/apimail.go:994-998` (`handleAPIEmailDomainEnsure`), `:1239-1243` (`handleAPIEmailEnable`), `:1374-1378` (`handleAPIEmailCredentialsCreate`)
- Modify: `internal/console/server.go:3819-3838` (`handlePromote`'s `enable_bake`), `:4041-4085` (`handleProduction`)
- Modify: `internal/console/apipipeline.go:249-251` (`ensureProductionForBakes`)
- Modify: `internal/console/appsettings.go:750-753` (`handleAppRename`), `:867` (`renameAdvice`), `:1266-1271` (`handleAppMoveAccount`), `:1364` (`moveAdvice`)
- Modify: `internal/console/controlplane.go:261-292` (`handleAppControlPlaneSet`)
- Modify: `internal/console/store.go` (`renameAppIn` from Task 3, `MoveApp` at :1633, `SetAppControlPlane` at :1424)
- Test: `internal/console/temprefusal_test.go` (new)

**Interfaces:**
- Consumes: `Store.AppLife`, `Store.KeepApp`, `AppLife.Temporary` (Task 2); `lockApp` (Task 4); `s.apexHost` (apex.go:28).
- Produces:
  - `var ErrTemporaryApp error` (console; returned by `RenameAppIn`, `MoveApp`, `SetAppControlPlane(…, true)`)
  - `func (s *Server) temporaryRefusal(acct *Account, app, action string) (msg string, status int)`: msg "" when the app is not temporary; status 409, or 503 when the row cannot be read (fails closed)
  - `func (s *Server) refuseTemporary(w http.ResponseWriter, acct *Account, app, action string) bool`

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/temprefusal_test.go
package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

const keepHint = "carlos apps keep"

// refusalFixture is a console with one live temporary app, tmp-site, and a
// person token and browser for paul, who owns the account.
func refusalFixture(t *testing.T) (*consoleFixture, string, *http.Client, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "carlosapp.test"
	tempApp(t, fx, "tmp-site", time.Now().Add(24*time.Hour))
	token := cliToken(t, fx, "paul@keymail.dev", "code-refuse-cli")
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-refuse-web")
	return fx, token, c, csrf
}

func keep(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if ok, err := fx.st.KeepApp(OpsAccountID, "tmp-site"); err != nil || !ok {
		t.Fatalf("KeepApp = %v %v", ok, err)
	}
}

// flashAfter follows a browser door's 303 and returns the page it lands on.
func flashAfter(t *testing.T, fx *consoleFixture, c *http.Client, status int, loc, body string) string {
	t.Helper()
	if status != http.StatusSeeOther {
		return body
	}
	_, _, page := get(t, c, fx.ts.URL+loc)
	return page
}

// Spec §9: the server paths in §4 each refuse on a temporary row and pass
// after keep. "Pass" means the temporary refusal no longer fires; the door
// may still refuse for its own reasons (no mail backend, no store backend).
func TestTemporaryRefusalsAtTheAPIDoors(t *testing.T) {
	fx, token, _, _ := refusalFixture(t)
	base := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/tmp-site"
	doors := []struct {
		name string
		call func() (int, string)
	}{
		{"ship a binary", func() (int, string) {
			st, out := postShip(t, base+"/releases", token, []shipPart{metaPart(t, "v1", "binary"), {name: "linux-arm64", body: randomBytes(t, 64)}})
			return st, str(t, out, "error")
		}},
		{"store create", func() (int, string) {
			st, out := postJSON(t, base+"/store", map[string]string{"env_prefix": "S3"}, token)
			return st, str(t, out, "error")
		}},
		{"store provision", func() (int, string) {
			st, out := postJSON(t, base+"/store/provision", map[string]string{}, token)
			return st, str(t, out, "error")
		}},
		{"domain attach", func() (int, string) {
			st, out := postJSON(t, base+"/domains", map[string]string{"host": "www.example.com"}, token)
			return st, str(t, out, "error")
		}},
		{"email domains add", func() (int, string) {
			st, out := postJSON(t, base+"/email/domains", map[string]string{"domain": "example.com"}, token)
			return st, str(t, out, "error")
		}},
		{"email enable", func() (int, string) {
			st, out := postJSON(t, base+"/email/enable", map[string]string{}, token)
			return st, str(t, out, "error")
		}},
		{"email credentials", func() (int, string) {
			st, out := postJSON(t, base+"/email/credentials", map[string]string{"name": "ci"}, token)
			return st, str(t, out, "error")
		}},
		{"private storage", func() (int, string) {
			st, out := putJSON(t, base+"/instances-manifest", map[string]any{"private_storage": true}, token)
			return st, str(t, out, "error")
		}},
	}
	for _, d := range doors {
		if st, msg := d.call(); st != http.StatusConflict || !strings.Contains(msg, keepHint) {
			t.Errorf("%s on a temporary app = %d %q, want 409 naming %s", d.name, st, msg, keepHint)
		}
	}
	keep(t, fx)
	for _, d := range doors {
		if _, msg := d.call(); strings.Contains(msg, keepHint) {
			t.Errorf("%s after keep still refuses as temporary: %q", d.name, msg)
		}
	}
}

// Instance create: static at the platform host only.
func TestTemporaryInstanceCreateIsStaticAtThePlatformHost(t *testing.T) {
	fx, token, _, _ := refusalFixture(t)
	base := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/tmp-site"
	if st, out := putJSON(t, base+"/instances-manifest", map[string]any{}, token); st != http.StatusOK {
		t.Fatalf("enable = %d %v", st, out)
	}
	apex := "tmp-site." + fx.sqid + ".carlosapp.test"
	for _, body := range []map[string]any{
		{"host": apex, "kind": "instance"},
		{"host": apex},
		{"host": "www." + fx.sqid + ".carlosapp.test", "kind": "static"},
	} {
		if st, out := postJSON(t, base+"/instances", body, token); st != http.StatusConflict || !strings.Contains(str(t, out, "error"), keepHint) {
			t.Errorf("instance %v on a temporary app = %d %v, want 409 naming %s", body, st, out, keepHint)
		}
	}
	// The one shape a temporary app may have must actually be created, not
	// merely escape the temporary refusal: 201, and a record in the bucket at
	// the platform host, for this account and app, kind static. The shape is
	// TestAPIInstanceCreateStaticAtOwnApex's (apiinstances_test.go:2044).
	status, _, out := rawReq(t, http.MethodPost, base+"/instances", token,
		`{"host":"`+apex+`","kind":"static","channel":"edge"}`)
	if status != http.StatusCreated {
		t.Fatalf("static instance at the platform host = %d %s, want 201", status, out)
	}
	stored, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "tmp-site", apex)
	if err != nil {
		t.Fatalf("read back the record: %v", err)
	}
	if stored.Account != fx.sqid || stored.App != "tmp-site" || stored.Host != apex || stored.Kind != "static" {
		t.Fatalf("stored record = %+v, want account %s, app tmp-site, host %s, kind static", stored, fx.sqid, apex)
	}
}

func TestTemporaryRefusalsAtTheBrowserDoors(t *testing.T) {
	fx, _, c, csrf := refusalFixture(t)
	doors := map[string]url.Values{
		"/apps/tmp-site/production":        {"csrf": {csrf}, "production": {"on"}},
		"/apps/tmp-site/rename":            {"csrf": {csrf}, "to": {"site"}},
		"/apps/tmp-site/move":              {"csrf": {csrf}},
		"/apps/tmp-site/control-plane/set": {"csrf": {csrf}},
		"/apps/tmp-site/domains/attach":    {"csrf": {csrf}, "host": {"www.example.com"}},
	}
	for path, form := range doors {
		st, loc, body := postForm(t, c, fx.u(path), form)
		if page := flashAfter(t, fx, c, st, loc, body); !strings.Contains(page, keepHint) {
			t.Errorf("%s on a temporary app: the page does not name %s", path, keepHint)
		}
	}
	keep(t, fx)
	for path, form := range doors {
		st, loc, body := postForm(t, c, fx.u(path), form)
		if page := flashAfter(t, fx, c, st, loc, body); strings.Contains(page, keepHint) {
			t.Errorf("%s after keep still refuses as temporary", path)
		}
	}
}

// Spec §4: enforced at the store operation as well as the handler.
func TestTemporaryRefusalsAtTheStore(t *testing.T) {
	fx, _, _, _ := refusalFixture(t)
	if _, err := fx.st.EnsureAccount(2000, "bdz", "Other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RenameAppIn(OpsAccountID, "tmp-site", "site"); !errors.Is(err, ErrTemporaryApp) {
		t.Errorf("RenameAppIn = %v, want ErrTemporaryApp", err)
	}
	if err := fx.st.MoveApp("tmp-site", OpsAccountID, 2000); !errors.Is(err, ErrTemporaryApp) {
		t.Errorf("MoveApp = %v, want ErrTemporaryApp", err)
	}
	if err := fx.st.SetAppControlPlane(OpsAccountID, "tmp-site", true); !errors.Is(err, ErrTemporaryApp) {
		t.Errorf("SetAppControlPlane(true) = %v, want ErrTemporaryApp", err)
	}
	if l := lifeOf(t, fx, "tmp-site"); l.ControlPlane || l.AccountID != OpsAccountID {
		t.Fatalf("a refused store operation changed the row: %+v", l)
	}
	keep(t, fx)
	if err := fx.st.SetAppControlPlane(OpsAccountID, "tmp-site", true); err != nil {
		t.Errorf("SetAppControlPlane after keep = %v", err)
	}
	if err := fx.st.SetAppControlPlane(OpsAccountID, "tmp-site", false); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.MoveApp("tmp-site", OpsAccountID, 2000); err != nil {
		t.Errorf("MoveApp after keep = %v", err)
	}
}

// The shared provisioning path instance create reaches refuses on its own.
func TestInstanceStoreProvisionRefusesATemporaryApp(t *testing.T) {
	fx, _, _, _ := refusalFixture(t)
	acct := opsAccount(t, fx)
	rec := httptest.NewRecorder()
	if _, ok := fx.srv.instanceStoreProvision(context.Background(), rec, acct, "tmp-site", "", "paul@keymail.dev"); ok {
		t.Fatal("instanceStoreProvision provisioned for a temporary app")
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), keepHint) {
		t.Fatalf("refusal = %d %q", rec.Code, rec.Body.String())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryRefusals|TestTemporaryInstanceCreateIsStaticAtThePlatformHost|TestInstanceStoreProvisionRefusesATemporaryApp' -count=1`
Expected: FAIL to compile: `undefined: ErrTemporaryApp`. With that stubbed, FAIL on every door: status is not 409 / message lacks "carlos apps keep".

- [ ] **Step 3: Implement**

Create `internal/console/temprefusal.go`:

```go
package console

import (
	"errors"
	"log"
	"net/http"
)

// ErrTemporaryApp is the store operations' refusal (RenameAppIn, MoveApp,
// SetAppControlPlane(…, true)) for a row with expires_at > 0. A temporary
// row cannot change its name, its account, or its protection class
// (temporary static sites spec §4): rename and move would point it at bucket
// state it did not create, and the control-plane flag would take it out of
// automatic destruction's reach.
var ErrTemporaryApp = errors.New("the app is temporary. Make it permanent first with carlos apps keep") // COPY-REVIEW C6.16

// temporaryRefusal answers "may this door proceed?" for the §4 table. msg is
// "" when the app is not temporary; otherwise the sentence to show, naming
// `carlos apps keep`, and the status a JSON door sends. A row that cannot be
// read refuses with 503: "could not check" is not "permanent".
//
// Callers MUST be past their own membership gate first, for the same reason
// controlPlaneRefusal gives: consulted earlier, this is an oracle.
//
// action is a whole clause ("ship a binary release to it"), so the sentence
// reads as English for every door.
func (s *Server) temporaryRefusal(acct *Account, app, action string) (msg string, status int) {
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		log.Printf("console: temporary check %s/%s: %v", acct.Sqid, app, err)
		return "Could not check whether " + app + " is temporary. Nothing was changed. Try again.", // COPY-REVIEW C6.1
			http.StatusServiceUnavailable
	}
	if life == nil || !life.Temporary() {
		return "", 0
	}
	return app + " is temporary, so you cannot " + action + ". " +
		"Make it permanent first with: carlos apps keep --app " + app, // COPY-REVIEW C6.2
		http.StatusConflict
}

// refuseTemporary is temporaryRefusal for the JSON doors: it writes the
// refusal and returns true when the caller must stop.
func (s *Server) refuseTemporary(w http.ResponseWriter, acct *Account, app, action string) bool {
	msg, status := s.temporaryRefusal(acct, app, action)
	if msg == "" {
		return false
	}
	jsonError(w, status, msg)
	return true
}
```

The door edits. Each `action` clause is marked with its own id, C6.3 through C6.13.

`handleAPIShip` (apicli.go), directly after the `meta.Kind` validity check at lines 1653-1656:

```go
	if meta.Kind != "static" && s.refuseTemporary(w, acct, app, "ship a binary release to it") { // COPY-REVIEW C6.3
		return
	}
```

`handleAPIInstanceCreate` (apiinstances.go), directly after the `provision.ValidHost` refusal (lines 693-697):

```go
	// A temporary app serves one static site at its own platform address
	// (spec §4, ruling 5): anything else is estate an automatic purge would
	// have to tear down, or a host outside what its expiry drops.
	if apex := s.apexHost(acct.Sqid, app); strings.TrimSpace(req.Kind) != "static" || apex == "" || host != apex {
		if s.refuseTemporary(w, acct, app, "serve anything but a static site at "+app+"'s own platform address") { // COPY-REVIEW C6.4
			return
		}
	}
```

`handleAPIInstanceEnable` (apiinstances.go), immediately before the block at line 1751:

```go
	if req.PrivateStorage != nil && *req.PrivateStorage &&
		s.refuseTemporary(w, acct, app, "give its instances private storage") { // COPY-REVIEW C6.5
		return
	}
```

`instanceStoreProvision` (instanceprivatestore.go:176), first statement, as the backstop behind the manifest door:

```go
	if s.refuseTemporary(w, acct, app, "give it object storage") { // COPY-REVIEW C6.6
		return nil, false
	}
```

`handleAPIStoreCreate` (apistore.go:363), `handleAPIStoreGrant` (apistore.go:764) and `handleAPIStoreProvision` (apistore_provision.go:15), each directly after its `apiAccountApp` gate:

```go
	if s.refuseTemporary(w, acct, app, "give it object storage") { // COPY-REVIEW C6.6
		return
	}
```

`handleAPIDomainAttach` (apidomains.go:258), directly after `domainsGate`, before `refuseServiceControlPlane`:

```go
	if s.refuseTemporary(w, acct, app, "attach a domain to it") { // COPY-REVIEW C6.7
		return
	}
```

`attachDomain` (domainattach.go), after the `bucketRefusal` check (lines 102-104), which covers the browser form (appdomains.go:47) as well:

```go
	if msg, status := s.temporaryRefusal(acct, app, "attach a domain to it"); msg != "" { // COPY-REVIEW C6.7
		return attachResult{}, &doorRefusal{Status: status, Msg: msg}
	}
```

`handleAPIEmailDomainEnsure` (apimail.go:994), `handleAPIEmailEnable` (:1239), `handleAPIEmailCredentialsCreate` (:1374), each directly after `apiAccountApp`, before `mailWriteGates`:

```go
	if s.refuseTemporary(w, acct, app, "give it email") { // COPY-REVIEW C6.8
		return
	}
```

`handleProduction` (server.go:4041), directly after the production value is parsed (after `default: back("err", "Invalid production value.")`):

```go
	if on {
		defer s.lockApp(acct.Sqid, app)()
		if msg, _ := s.temporaryRefusal(acct, app, "mark it as production"); msg != "" { // COPY-REVIEW C6.9
			back("err", msg)
			return
		}
	}
```

`handlePromote`'s `enable_bake` (server.go:3819-3838): the `default:` arm becomes

```go
		default:
			if tmsg, _ := s.temporaryRefusal(acct, app, "turn its safety delay on"); tmsg != "" { // COPY-REVIEW C6.10
				msg += " " + tmsg
				break
			}
			if err := release.SetProduction(ctx, s.cfg.Releases, s.cfg.Key, acct.Sqid, app, true, addr); err != nil {
				// ... unchanged
```

`ensureProductionForBakes` (apipipeline.go), after `if !bakes { return }` (line 249-251):

```go
	// A temporary app is never flagged production (spec §4): the flag would
	// take it out of automatic destruction's reach. Its pipeline bakes on
	// boxes new enough to read the pipeline; the old-binary fallback is
	// skipped, and said so in the log.
	if life, err := s.store.AppLife(acct.ID, app); err != nil || (life != nil && life.Temporary()) {
		log.Printf("console: pipeline %s/%s: not setting production for the bake fallback (temporary app, or unreadable row: %v)", acct.Sqid, app, err)
		return
	}
```

`handleAppRename` (appsettings.go), directly after the control-plane refusal (lines 750-753):

```go
	defer s.lockApp(acct.Sqid, app)()
	if msg, _ := s.temporaryRefusal(acct, app, "rename it"); msg != "" { // COPY-REVIEW C6.11
		back("err", msg)
		return
	}
```

and `renameAdvice` gains:

```go
	case errors.Is(err, ErrTemporaryApp):
		return "This app is temporary, so it cannot be renamed. Make it permanent first with carlos apps keep." // COPY-REVIEW C6.14
```

`handleAppMoveAccount` (appsettings.go), directly after the control-plane refusal (lines 1266-1271):

```go
	defer s.lockApp(acct.Sqid, app)()
	if msg, _ := s.temporaryRefusal(acct, app, "move it to another account"); msg != "" { // COPY-REVIEW C6.12
		back("err", msg)
		return
	}
```

and `moveAdvice` (line 1364) gains a first check:

```go
	if errors.Is(err, ErrTemporaryApp) {
		return "This app is temporary, so it cannot move. Make it permanent first with carlos apps keep." // COPY-REVIEW C6.15
	}
```

`handleAppControlPlaneSet` (controlplane.go), after the owner check and `back` definition:

```go
	defer s.lockApp(acct.Sqid, app)()
	if msg, _ := s.temporaryRefusal(acct, app, "mark it as the control plane"); msg != "" { // COPY-REVIEW C6.13
		back("err", msg)
		return
	}
```

and its `SetAppControlPlane` failure branch maps `ErrTemporaryApp` to the same `temporaryRefusal` message (a keep cannot race it: under the lock, nothing makes a permanent app temporary).

Store operations (`internal/console/store.go`):

`renameAppIn` (Task 3): the source lookup reads `expires_at` too:

```go
	var createdAt, expiresAt int64
	err = tx.QueryRow(`SELECT created_at, expires_at FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		accountID, from).Scan(&createdAt, &expiresAt)
	if err == sql.ErrNoRows {
		return fmt.Errorf("console: this account does not claim %q", from)
	} else if err != nil {
		return err
	}
	if expiresAt > 0 {
		return ErrTemporaryApp
	}
```

`MoveApp`: after the `atSrc == 0` check:

```go
	var srcExpires int64
	if err := tx.QueryRow(`SELECT expires_at FROM apps WHERE app = ? AND account_id = ?`, app, from).Scan(&srcExpires); err != nil {
		return err
	}
	if srcExpires > 0 {
		return ErrTemporaryApp
	}
```

(`console migrate-app` in cmd/console/main.go:225 reaches this and prints the error.)

`SetAppControlPlane` (store.go:1424):

```go
// SetAppControlPlane marks (or unmarks) an app as the control plane. Marking
// refuses a temporary row (ErrTemporaryApp): the flag refuses destruction,
// and a temporary app exists to be destroyed (temporary static sites §4).
func (s *Store) SetAppControlPlane(accountID int64, app string, on bool) error {
	if !on {
		_, err := s.db.Exec(`UPDATE apps SET control_plane = 0 WHERE account_id = ? AND app = ?`, accountID, app)
		return err
	}
	res, err := s.db.Exec(`UPDATE apps SET control_plane = 1 WHERE account_id = ? AND app = ? AND expires_at = 0`, accountID, app)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if l, err := s.AppLife(accountID, app); err == nil && l != nil && l.Temporary() {
			return ErrTemporaryApp
		}
	}
	return nil
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTemporaryRefusals|TestTemporaryInstanceCreateIsStaticAtThePlatformHost|TestInstanceStoreProvisionRefusesATemporaryApp|TestAPIShip|TestAPIInstance|TestAPIStore|TestAPIDomain|TestAPIEmail|TestAppRename|TestAppMove|TestControlPlane|TestProduction|TestPipeline' -count=1`
Expected: PASS. If a browser door's page renders the refusal without following a redirect (a 4xx page), `flashAfter` already returns the body.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console
git add internal/console/temprefusal.go internal/console/temprefusal_test.go internal/console/apicli.go internal/console/apiinstances.go internal/console/instanceprivatestore.go internal/console/apistore.go internal/console/apistore_provision.go internal/console/apidomains.go internal/console/domainattach.go internal/console/apimail.go internal/console/server.go internal/console/apipipeline.go internal/console/appsettings.go internal/console/controlplane.go internal/console/store.go
git commit -m "console: temporary apps refuse every door that would outlive their expiry

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: `restoreApp`, and destructive doors that lock, settle and re-check

**Files:**
- Create: `internal/console/restore.go`
- Modify: `internal/console/apicli.go:1196-1296` (`handleAPITrashApp`), `:1313-1356` (`handleAPIRestoreApp`)
- Modify: `internal/console/ownership.go:226-297` (`handleRestoreApp`), `:313-480` (`handlePurgeApp`: lock, settle, re-check after `requireFreshAuth` at :340 and before `PurgeReady` at :357)
- Modify: `internal/console/appsettings.go:972-1060` (`handleAppDelete`: lock, settle, re-check after `ctx` at :1008, before `GetProduction` at :1013)
- Test: `internal/console/restore_test.go` (new), `internal/console/temphook_test.go` (new)

**Interfaces:**
- Consumes: `lockAccount`, `lockApp`, `settleApp`, `doorEvidence` (Task 4); `temporaryCapCheck`, `temporaryCapError` (Task 5); `Store.AppLife`, `BumpTrashedExpiry`, `SetRestoring`, `FinishRestoreRow` (Task 2); `release.RestoreApp`.
- Produces:
  - `var errNotInTrash error`
  - `type restoreFailure struct { Marker bool; Err error }` (`Marker` true: the bucket half failed and nothing was restored)
  - `func (s *Server) restoreApp(ctx context.Context, acct *Account, app string, now time.Time) error` (returns nil, `errNotInTrash`, `*temporaryCapError` or `*restoreFailure`)
  - `type lockedRefusalKind int` (`lockedUnreadable`, `lockedGone`, `lockedWrongState`, `lockedControlPlane`), `type lockedRefusal struct { Kind lockedRefusalKind; Err error; Msg string; Status int }` and `func (s *Server) recheckUnderLock(ctx context.Context, acct *Account, app, verb string, purge bool, now time.Time) (*AppLife, *lockedRefusal)`: the settle-and-re-validate every destructive door runs after `lockApp`; each door maps the kind onto its own existing wording
  - `func restoredTemporaryNote(app string) string`: the restore note and flash for a `tmp-` app
  - test double `hookStore` (temphook_test.go, with `failPut`, `failDelete`, `onDelete`, `onGet`), used by Tasks 7 and 8; test helper `waitForWaiter(t, l *keyedLocks, key string)`

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/temphook_test.go
package console

import (
	"context"
	"errors"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// hookStore is the recording store the lifecycle tests drive failures
// through. failPut and failDelete map a key to how many more times it fails
// (a negative count fails forever); onDelete runs before each Delete, which is
// how a test observes the row at the moment a marker is removed; onGet runs
// before each Get.
type hookStore struct {
	release.Store
	mu         sync.Mutex
	failPut    map[string]int
	failDelete map[string]int
	onDelete   func(key string)
	// onGet runs before each Get: how a test changes the bucket between two
	// reads of one request (Task 8's ErrNotTrashed test).
	onGet   func(key string)
	deletes []string
}

func (h *hookStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if h.onGet != nil {
		h.onGet(key)
	}
	return h.Store.Get(ctx, key)
}

func (h *hookStore) fails(m map[string]int, key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := m[key]
	if !ok || n == 0 {
		return false
	}
	if n > 0 {
		m[key] = n - 1
	}
	return true
}

func (h *hookStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if h.fails(h.failPut, key) {
		return "", errors.New("hookStore: put refused")
	}
	return h.Store.Put(ctx, key, body, ifMatch)
}

func (h *hookStore) Delete(ctx context.Context, key string) error {
	if h.onDelete != nil {
		h.onDelete(key)
	}
	if h.fails(h.failDelete, key) {
		return errors.New("hookStore: delete refused")
	}
	h.mu.Lock()
	h.deletes = append(h.deletes, key)
	h.mu.Unlock()
	return h.Store.Delete(ctx, key)
}
```

```go
// internal/console/restore_test.go
package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// trashedTemp seeds tmp-a, expired, in the Trash with its 3-day window, the
// state the expiry pass leaves.
func trashedTemp(t *testing.T, fx *consoleFixture, app string, at time.Time) {
	t.Helper()
	tempApp(t, fx, app, at)
	if err := release.TrashApp(context.Background(), fx.rel, fx.sqid, app, "expiry", at); err != nil {
		t.Fatal(err)
	}
	if ok, err := fx.st.ExpireAppRow(OpsAccountID, app, at); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

// Spec §6 and §9: rewrites expiry before deleting the tombstone, and clears
// the deadline only after. The order is asserted at the moment of the delete.
func TestRestoreRewritesExpiryBeforeTheMarkerGoes(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	trashedTemp(t, fx, "tmp-a", now.Add(-time.Hour))
	h := &hookStore{Store: fx.rel}
	marker := release.AppTombstoneKey(fx.sqid, "tmp-a")
	var atDelete *AppLife
	h.onDelete = func(key string) {
		if key == marker {
			atDelete = lifeOf(t, fx, "tmp-a")
		}
	}
	fx.srv.cfg.Releases = h
	if err := fx.srv.restoreApp(context.Background(), opsAccount(t, fx), "tmp-a", now); err != nil {
		t.Fatal(err)
	}
	if atDelete == nil {
		t.Fatal("the marker was never deleted")
	}
	if atDelete.ExpiresAt != now.Add(temporaryTTLDefault).Unix() || !atDelete.Restoring || atDelete.PurgeAfter == 0 {
		t.Fatalf("row at the marker delete = %+v, want expiry now+7d, restoring, deadline still set", atDelete)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.Trashed() || l.Restoring || l.PurgeAfter != 0 || l.PurgeFor != 0 {
		t.Fatalf("row after = %+v, want live, no deadline", l)
	}
}

// Spec §9: a failed tombstone delete keeps the deadline and releases restoring.
func TestRestoreWhoseMarkerDeleteFailsKeepsTheDeadline(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	trashedTemp(t, fx, "tmp-a", now.Add(-time.Hour))
	before := *lifeOf(t, fx, "tmp-a")
	fx.srv.cfg.Releases = &hookStore{Store: fx.rel, failDelete: map[string]int{release.AppTombstoneKey(fx.sqid, "tmp-a"): 1}}
	err := fx.srv.restoreApp(context.Background(), opsAccount(t, fx), "tmp-a", now)
	var rf *restoreFailure
	if !errors.As(err, &rf) || !rf.Marker {
		t.Fatalf("restoreApp = %v, want a marker-half restoreFailure", err)
	}
	l := lifeOf(t, fx, "tmp-a")
	if l.Restoring || !l.Trashed() || l.PurgeAfter != before.PurgeAfter || l.PurgeFor != before.PurgeFor {
		t.Fatalf("row = %+v, want trashed with the same deadline and restoring released", l)
	}
}

// Spec §9: a failed step 5 holds the cap slot until settled.
func TestRestoreThatStopsBeforeStepFiveHoldsItsSlot(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	for i := 0; i < temporaryAppCap-1; i++ {
		tempApp(t, fx, fmt.Sprintf("tmp-live%02d", i), now.Add(time.Hour))
	}
	trashedTemp(t, fx, "tmp-a", now.Add(-time.Hour))
	// Steps 3 and 4 done, step 5 never ran.
	fx.st.SetRestoring(OpsAccountID, "tmp-a", true)
	release.RestoreApp(context.Background(), fx.rel, fx.sqid, "tmp-a")
	if err := fx.srv.temporaryCapCheck(OpsAccountID); err == nil {
		t.Fatal("the half-restored app's slot was free for a new app to take")
	}
	if err := fx.srv.settleApp(context.Background(), OpsAccountID, fx.sqid, "tmp-a", now, always(true)); err != nil {
		t.Fatal(err)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.Trashed() || l.Restoring {
		t.Fatalf("settled row = %+v, want live", l)
	}
}

// Spec §9: the cap is enforced on every console restore door.
func TestRestoreDoorsEnforceTheCap(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	for i := 0; i < temporaryAppCap; i++ {
		tempApp(t, fx, fmt.Sprintf("tmp-live%02d", i), now.Add(time.Hour))
	}
	trashedTemp(t, fx, "tmp-a", now.Add(-time.Hour))
	token := cliToken(t, fx, "paul@keymail.dev", "code-restore-cap")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/tmp-a/restore", map[string]string{}, token)
	if status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("API restore over the cap = %d %v, want 409 cap", status, out)
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-restore-cap-web")
	st, loc, _ := postForm(t, c, fx.u("/trash/restore"), url.Values{"csrf": {csrf}, "app": {"tmp-a"}})
	if _, _, page := get(t, c, fx.ts.URL+loc); st != http.StatusSeeOther || !strings.Contains(page, "tmp-live00") {
		t.Fatalf("browser restore over the cap = %d, want the refusal listing the live apps", st)
	}
	if markerOf(t, fx, "tmp-a") == nil {
		t.Fatal("a refused restore removed the marker")
	}
}

// Spec §5 "Trash by hand": the doors set the window for a temporary row only.
func TestTrashDoorsSetTheWindowForTemporaryRows(t *testing.T) {
	fx := newConsoleFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(30*24*time.Hour))
	token := cliToken(t, fx, "paul@keymail.dev", "code-trash-window")
	for _, app := range []string{"tmp-a", "kass"} {
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/"+app+"/delete", map[string]string{}, token); status != http.StatusOK {
			t.Fatalf("delete %s = %d %v", app, status, out)
		}
	}
	tmp, kass := lifeOf(t, fx, "tmp-a"), lifeOf(t, fx, "kass")
	if tmp.PurgeFor != tmp.DeletedAt || tmp.PurgeAfter != tmp.DeletedAt+72*3600 {
		t.Fatalf("temporary trash = %+v, want the 3-day window", tmp)
	}
	if kass.PurgeAfter != 0 || kass.PurgeFor != 0 {
		t.Fatalf("permanent trash = %+v, want none", kass)
	}
}
```

Append to `internal/console/restore_test.go` (the helpers `postGated` (stepup_test.go:56), `postRaw` (apicli_test.go:67) and `appKeys` (deletion_test.go:179) already exist):

```go
// waitForWaiter returns once a second holder is queued on key: the request
// under test has passed every check it makes before the lock and is blocked
// on it. Deterministic: it waits for the queue, not for a clock.
func waitForWaiter(t *testing.T, l *keyedLocks, key string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		n := 0
		if e := l.m[key]; e != nil {
			n = e.refs
		}
		l.mu.Unlock()
		if n >= 2 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no request queued on %s", key)
}

// Astra plan R1 finding 1: a trash door wrote the marker and failed its row
// update, so the row is live. The manual purge must settle first: without it
// PurgeApp sweeps the objects and PurgeAppRow (guarded deleted_at != 0)
// silently keeps a live row that nothing ever repairs.
func TestManualPurgeAfterAFailedTrashRowUpdate(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := release.TrashApp(context.Background(), fx.rel, fx.sqid, "kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if l := lifeOf(t, fx, "kass"); l.Trashed() {
		t.Fatal("setup: the row must still be live")
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-purge-unsettled")
	postGated(t, fx, c, fx.u("/trash/delete"), url.Values{"csrf": {csrf}, "app": {"kass"}, "confirm": {"kass"}})
	if keys := appKeys(t, fx, "kass"); len(keys) != 0 {
		t.Fatalf("purge left objects: %v", keys)
	}
	if l := lifeOf(t, fx, "kass"); l != nil {
		t.Fatalf("row = %+v after a purge, want it gone with the objects", l)
	}
}

// Astra plan round 4: restoring a provisioned temporary static app must not
// send anyone to carlos add, which refuses every tmp- name. Its instance
// record survives trash and restore, and with the marker gone provision's
// reconcile mints the route again (box side: TestReconcileDeclinesTrashedApp,
// run in Step 4). Both restore doors are checked.
func TestRestoreOfAProvisionedTemporaryStaticApp(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "carlosapp.test"
	tempApp(t, fx, "tmp-site", time.Now().Add(24*time.Hour))
	token := cliToken(t, fx, "paul@keymail.dev", "code-restore-provisioned")
	base := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/tmp-site"
	if st, out := putJSON(t, base+"/instances-manifest", map[string]any{}, token); st != http.StatusOK {
		t.Fatalf("enable = %d %v", st, out)
	}
	apex := "tmp-site." + fx.sqid + ".carlosapp.test"
	if st, _, out := rawReq(t, http.MethodPost, base+"/instances", token, `{"host":"`+apex+`","kind":"static","channel":"edge"}`); st != http.StatusCreated {
		t.Fatalf("instance = %d %s", st, out)
	}
	recordKept := func(when string) {
		t.Helper()
		rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "tmp-site", apex)
		if err != nil || rec == nil || rec.Kind != "static" || rec.Host != apex {
			t.Fatalf("%s: instance record = %+v %v, want the static record at %s kept", when, rec, err, apex)
		}
	}

	// API: delete, then restore.
	if st, out := postJSON(t, base+"/delete", map[string]string{}, token); st != http.StatusOK {
		t.Fatalf("delete = %d %v", st, out)
	}
	recordKept("after trash")
	st, out := postJSON(t, base+"/restore", map[string]string{}, token)
	if st != http.StatusOK {
		t.Fatalf("restore = %d %v", st, out)
	}
	if note := str(t, out, "note"); strings.Contains(note, "carlos add") || !strings.Contains(note, "tmp-site") {
		t.Fatalf("restore note = %q, want the instance-record guidance, never carlos add", note)
	}
	recordKept("after API restore")
	if markerOf(t, fx, "tmp-site") != nil || lifeOf(t, fx, "tmp-site").Trashed() {
		t.Fatal("after restore the marker must be gone and the row live, so reconcile mints the route again")
	}

	// Browser: delete through the API again, restore from the Trash page.
	if st, out := postJSON(t, base+"/delete", map[string]string{}, token); st != http.StatusOK {
		t.Fatalf("second delete = %d %v", st, out)
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-restore-provisioned-web")
	st, loc, _ := postForm(t, c, fx.u("/trash/restore"), url.Values{"csrf": {csrf}, "app": {"tmp-site"}})
	if st != http.StatusSeeOther {
		t.Fatalf("browser restore = %d", st)
	}
	if _, _, page := get(t, c, fx.ts.URL+loc); strings.Contains(page, "carlos add") || !strings.Contains(page, "tmp-site") {
		t.Fatal("the browser restore flash sends a temporary app to carlos add, or does not name it")
	}
	recordKept("after browser restore")
}

// Astra plan round 2: settling under the lock must not turn a trash retry into
// a refusal. A marker already in the bucket (a headless trash) and a live row:
// the API trash settles the row onto the marker's clock and then answers 200
// through its ordinary path, with the marker untouched, the existing deadline,
// and a serial bump.
func TestTrashAfterAHeadlessTrashIsIdempotent(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	old := time.Now().Add(-5 * 24 * time.Hour).Truncate(time.Second)
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "kass", "headless", old); err != nil {
		t.Fatal(err)
	}
	serialBefore, _, _ := fx.rel.Get(ctx, release.SerialKey)
	token := cliToken(t, fx, "paul@keymail.dev", "code-trash-idempotent")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/delete", map[string]string{}, token)
	if status != http.StatusOK {
		t.Fatalf("delete after a headless trash = %d %v, want 200", status, out)
	}
	until, err := time.Parse(time.RFC3339, str(t, out, "restorable_until"))
	if err != nil || !until.Equal(old.Add(release.TrashCooloff)) {
		t.Fatalf("restorable_until = %v %v, want the headless marker's %v", until, err, old.Add(release.TrashCooloff))
	}
	if tomb := markerOf(t, fx, "kass"); tomb == nil || !tomb.DeletedAt.Equal(old) || tomb.Actor != "headless" {
		t.Fatalf("marker = %+v, want the headless one, untouched", tomb)
	}
	if serialAfter, _, _ := fx.rel.Get(ctx, release.SerialKey); string(serialAfter) == string(serialBefore) {
		t.Fatal("the idempotent success skipped the serial bump")
	}
}

// Astra plan R1 finding 2 (spec §2: a check made before the lock is a hint).
// Each case holds the app's lock, lets the destructive request queue on it,
// changes a precondition, and releases. The door must refuse on what is true
// once it holds the lock.
func TestDestructiveDoorsRecheckAfterTheLock(t *testing.T) {
	run := func(t *testing.T, fx *consoleFixture, app string, request func() int, change func()) int {
		t.Helper()
		unlock := fx.srv.lockApp(fx.sqid, app)
		done := make(chan int, 1)
		go func() { done <- request() }()
		waitForWaiter(t, &fx.srv.appLocks, fx.sqid+"/"+app)
		change()
		unlock()
		return <-done
	}

	t.Run("API trash: marked control plane while waiting", func(t *testing.T) {
		fx := newConsoleFixture(t)
		token := cliToken(t, fx, "paul@keymail.dev", "code-recheck-api-cp")
		status := run(t, fx, "kass", func() int {
			st, _ := postRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/delete", map[string]string{}, token)
			return st
		}, func() {
			if err := fx.st.SetAppControlPlane(OpsAccountID, "kass", true); err != nil {
				t.Error(err)
			}
		})
		if status != http.StatusForbidden || markerOf(t, fx, "kass") != nil || lifeOf(t, fx, "kass").Trashed() {
			t.Fatalf("status %d: the control plane was trashed by a request that checked the flag before waiting", status)
		}
	})

	t.Run("API trash: row purged while waiting", func(t *testing.T) {
		fx := newConsoleFixture(t)
		token := cliToken(t, fx, "paul@keymail.dev", "code-recheck-api-gone")
		status := run(t, fx, "kass", func() int {
			st, _ := postRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/delete", map[string]string{}, token)
			return st
		}, func() {
			fx.st.TrashAppRow(OpsAccountID, "kass", time.Now())
			fx.st.PurgeAppRow(OpsAccountID, "kass")
		})
		if status != http.StatusNotFound || markerOf(t, fx, "kass") != nil {
			t.Fatalf("status %d: a delayed trash wrote a marker for a row that no longer exists", status)
		}
	})

	t.Run("browser delete: marked control plane while waiting", func(t *testing.T) {
		fx := newConsoleFixture(t)
		c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-recheck-web-cp")
		run(t, fx, "kass", func() int {
			st, _, _ := postGated(t, fx, c, fx.u("/apps/kass/delete"), url.Values{"csrf": {csrf}, "confirm": {"kass"}})
			return st
		}, func() {
			if err := fx.st.SetAppControlPlane(OpsAccountID, "kass", true); err != nil {
				t.Error(err)
			}
		})
		if markerOf(t, fx, "kass") != nil || lifeOf(t, fx, "kass").Trashed() {
			t.Fatal("the browser delete trashed the control plane after waiting on the lock")
		}
	})

	t.Run("purge door: marked control plane while waiting", func(t *testing.T) {
		fx := newConsoleFixture(t)
		now := time.Now()
		if err := release.TrashApp(context.Background(), fx.rel, fx.sqid, "kass", "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
		fx.st.TrashAppRow(OpsAccountID, "kass", now)
		before := len(appKeys(t, fx, "kass"))
		c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-recheck-purge-cp")
		run(t, fx, "kass", func() int {
			st, _, _ := postGated(t, fx, c, fx.u("/trash/delete"), url.Values{"csrf": {csrf}, "app": {"kass"}, "confirm": {"kass"}})
			return st
		}, func() {
			if err := fx.st.SetAppControlPlane(OpsAccountID, "kass", true); err != nil {
				t.Error(err)
			}
		})
		if got := len(appKeys(t, fx, "kass")); got != before || lifeOf(t, fx, "kass") == nil {
			t.Fatalf("the purge door destroyed the control plane after waiting on the lock (%d of %d keys left)", got, before)
		}
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestRestore|TestTrashDoorsSetTheWindowForTemporaryRows|TestManualPurgeAfterAFailedTrashRowUpdate|TestDestructiveDoorsRecheckAfterTheLock|TestTrashAfterAHeadlessTrashIsIdempotent' -count=1`
Expected: FAIL to compile: `fx.srv.restoreApp undefined`, `undefined: restoreFailure`. (`TestTrashAfterAHeadlessTrashIsIdempotent` passes before and after; it pins that the re-check keeps the idempotent path.) Once those compile, `TestManualPurgeAfterAFailedTrashRowUpdate` fails with the row still live after the purge, and every `TestDestructiveDoorsRecheckAfterTheLock` case fails: the doors have no lock to queue on (`no request queued`) or act on the pre-lock answer. (`TestTrashDoorsSetTheWindowForTemporaryRows` already passes through Task 2's `TrashAppRow`; it stays as the door-level pin.)

- [ ] **Step 3: Implement**

Create `internal/console/restore.go`:

```go
package console

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// errNotInTrash: after settling, the app is not in the Trash (restored or
// purged elsewhere since the door looked).
var errNotInTrash = errors.New("console: the app is not in the trash")

// restoreFailure says which half of a restore failed. Marker true means the
// bucket half (or anything before it) failed and nothing was restored; false
// means the marker is gone and only this console's row did not follow, which
// the next settle repairs.
type restoreFailure struct {
	Marker bool
	Err    error
}

func (e *restoreFailure) Error() string { return e.Err.Error() }
func (e *restoreFailure) Unwrap() error { return e.Err }

// restoredTemporaryNote is what a restore says about serving a tmp- app again
// (Astra plan round 4). The usual advice, `carlos add <host>`, cannot help:
// appRail (cli.go, Task 3) refuses every tmp- name, kept ones included. It
// does not need to. Trash drops a temporary app's routes but keeps its
// instance records, restore leaves them alone, and once the marker is gone
// provision's reconcile mints the routes again from those records
// (internal/provision/reconcile.go:903, pinned box-side by
// TestReconcileDeclinesTrashedApp). The serial bump makes that seconds. Keyed
// on the name, not the row, because appRail is: a kept tmp- app is told the
// same thing.
func restoredTemporaryNote(app string) string {
	return app + " is restored with its releases and channels intact. Its instance records were kept, " +
		"so hosts bring its routes back on their next pass." // COPY-REVIEW C7.3
}

// restoreApp is the one restore every console door runs (temporary static
// sites spec §6): the CLI door, the browser door, and nothing else. The
// expiry pass's catch-up is settleApp's restore branch. For a temporary row:
//
//  1. settleApp; cap check counting this app as a new live one
//  2. expires_at < now+1h: expires_at = now+7d (still trashed, so harmless)
//  3. restoring = 1: from here the app holds a cap slot
//  4. release.RestoreApp (delete the marker)
//  5. one statement: deleted_at = restoring = purge_after = purge_for = 0
//
// A permanent row takes the same path without steps 1's cap check and 2.
// Locks: account then app, the plan's one lock order.
func (s *Server) restoreApp(ctx context.Context, acct *Account, app string, now time.Time) error {
	if s.cfg.Releases == nil {
		return &restoreFailure{Marker: true, Err: errors.New("console: no deployment bucket on this host")}
	}
	defer s.lockAccount(acct.Sqid)()
	defer s.lockApp(acct.Sqid, app)()
	if err := s.settleApp(ctx, acct.ID, acct.Sqid, app, now, s.doorEvidence); err != nil {
		return &restoreFailure{Marker: true, Err: err}
	}
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		return &restoreFailure{Marker: true, Err: err}
	}
	if life == nil || !life.Trashed() {
		return errNotInTrash
	}
	if life.Temporary() {
		if err := s.temporaryCapCheck(acct.ID); err != nil {
			var capErr *temporaryCapError
			if errors.As(err, &capErr) {
				return capErr
			}
			return &restoreFailure{Marker: true, Err: err}
		}
		if _, err := s.store.BumpTrashedExpiry(acct.ID, app, now); err != nil {
			return &restoreFailure{Marker: true, Err: err}
		}
	}
	if _, err := s.store.SetRestoring(acct.ID, app, true); err != nil {
		return &restoreFailure{Marker: true, Err: err}
	}
	if err := release.RestoreApp(ctx, s.cfg.Releases, acct.Sqid, app); err != nil {
		if _, cerr := s.store.SetRestoring(acct.ID, app, false); cerr != nil {
			log.Printf("console: restore %s/%s: release restoring after a failed marker delete: %v", acct.Sqid, app, cerr)
		}
		return &restoreFailure{Marker: true, Err: err}
	}
	if err := s.store.FinishRestoreRow(acct.ID, app, now); err != nil {
		return &restoreFailure{Marker: false, Err: err}
	}
	return nil
}
```

`handleAPIRestoreApp` (apicli.go:1313): replace the `release.RestoreApp` call and the `RestoreAppRow` call (lines 1331-1345) with:

```go
	var capErr *temporaryCapError
	var rf *restoreFailure
	switch err := s.restoreApp(ctx, acct, app, time.Now()); {
	case err == nil:
	case errors.Is(err, errNotInTrash):
		http.NotFound(w, r)
		return
	case errors.As(err, &capErr):
		writeJSON(w, http.StatusConflict, map[string]any{"error": capErr.Error(), "code": "cap"})
		return
	case errors.As(err, &rf) && rf.Marker:
		log.Printf("console: api restore %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not remove the trash marker — nothing was restored; try again")
		return
	default:
		log.Printf("console: api restore row %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError,
			"the trash marker was removed, but this console's own record did not update —"+
				" it will catch up on the next materialize pass")
		return
	}
```

(The two existing error strings are kept byte for byte: they are not new copy.)

The success response's `note` (apicli.go:1352-1355) stays as it is for every other app, and names the right way back for a `tmp-` one:

```go
	note := app + " is restored with its releases and channels intact, and with NO routes:" +
		" run `carlos add <host>` to serve it again."
	if release.IsTemporaryName(app) {
		note = restoredTemporaryNote(app)
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "restored", "note": note})
```

`handleRestoreApp` (ownership.go:226): replace lines 267-280 (the `release.RestoreApp` and `RestoreAppRow` calls) with:

```go
	var capErr *temporaryCapError
	var rf *restoreFailure
	switch err := s.restoreApp(r.Context(), acct, app, time.Now()); {
	case err == nil:
	case errors.Is(err, errNotInTrash):
		fail("There is nothing called “" + app + "” in this account's trash.")
		return
	case errors.As(err, &capErr):
		fail(capErr.Error())
		return
	case errors.As(err, &rf) && rf.Marker:
		log.Printf("console: restore %s/%s: %v", acct.Sqid, app, err)
		fail("Could not remove the trash marker, so nothing was restored. Try again once the bucket is reachable.")
		return
	default:
		log.Printf("console: restore row %s/%s: %v", acct.Sqid, app, err)
		fail("The trash marker was removed, but this console's own record did not update — " +
			"it will catch up on the next restart.")
		return
	}
```

Keep the `s.cfg.Releases == nil` check above it. Add `"errors"` to ownership.go's imports if missing. The success flash (ownership.go:274-275) keeps its wording for every other app and uses the same note for a `tmp-` one:

```go
	if release.IsTemporaryName(app) {
		s.setFlash(w, "ok", restoredTemporaryNote(app))
	} else {
		s.setFlash(w, "ok", "Restored “"+app+"”, with its releases and channels intact and with NO routes: "+
			"run `carlos add <host>` to serve it again.")
	}
```

The destructive doors: every check a door makes before `lockApp` is a hint (spec §2). After it takes the lock, it settles, re-reads the row, and asks again whether the row exists, is in a state the door may act on, and is the control plane.

Two rules keep the doors' existing contracts (Astra plan round 2):

- **A trash that finds the app already trashed is an idempotent success.** If settling finds a marker (a headless trash, or an earlier request whose row update failed), the row is now trashed with the marker's clock. The trash door then runs its ordinary success path: `TrashApp` is create-only and leaves the marker alone, the re-read returns the marker's clock, `TrashAppRow` is a no-op, and the response carries the existing deadline, with the audit row and the serial bump. `TestAPITrashTwiceKeepsTheClock` (apicli_test.go:2155) and the retry in `TestAPITrashUnconfirmedWindowIsRefused` (:2226) depend on this and must pass unchanged.
- **Every refusal reuses the door's existing wording.** `recheckUnderLock` returns a kind, not a sentence, and each door maps it onto strings it already has: the API trash door's `could not confirm the trash window — try again` (apicli.go:1275; `TestAPITrashUnconfirmedWindowIsRefused` asserts its lowercase "try again" at :2208) and the purge door's `purgeAdvice` (ownership.go:498; `TestPurgeRefusesARestoredAppBeforeTouchingItsStore` asserts its "not in the trash" at deletion_test.go:770). These are existing, already-approved copy, not new strings. Only the browser delete door has no existing sentence for these cases, and gets C7.1 and C7.2.

Add to `internal/console/restore.go`:

```go
// lockedRefusalKind is why a destructive door must stop after taking the
// lock. The door, not this helper, chooses the words: each maps these onto
// sentences it already uses, so settling under the lock changes no existing
// copy.
type lockedRefusalKind int

const (
	lockedUnreadable   lockedRefusalKind = iota + 1 // settle or the re-read failed: nothing was changed
	lockedGone                                      // the row no longer exists
	lockedWrongState                                // purge: not in the Trash (restored while waiting); trash: trashed with no marker to confirm its clock
	lockedControlPlane                              // marked as the control plane while waiting
)

// lockedRefusal is recheckUnderLock's answer when a door must stop. Err is
// the settle error for lockedUnreadable (logged, and handed to purgeAdvice by
// the purge door); Msg and Status are controlPlaneRefusal's, for
// lockedControlPlane.
type lockedRefusal struct {
	Kind   lockedRefusalKind
	Err    error
	Msg    string
	Status int
}

// recheckUnderLock is what every destructive door (API trash, browser trash,
// the purge door) runs after it takes s.lockApp(acct.Sqid, app) and before it
// writes or tears down anything. Everything the door checked before the lock
// is only a hint (temporary static sites spec §2): the control-plane setter
// takes the same lock, and a row can be trashed, restored or purged while the
// request waits. So: settle the row against the marker, re-read it, and ask
// again.
//
// purge is true for the purge door, which acts only on a trashed row. Settling
// is what makes it correct after a trash whose row update failed: the marker
// is there and the row is live, and without the settle PurgeApp would sweep
// the objects while PurgeAppRow (guarded deleted_at != 0) kept the live row
// for ever.
//
// For the trash doors (purge false) a trashed row is NOT a refusal when its
// marker is there: that is a trash already done, and the door's ordinary
// path answers it idempotently with the marker's own deadline. A trashed row
// with no marker can only survive settling when the tripwire held it (spec
// §2); writing a fresh marker there would give the app a second clock, so it
// refuses as unconfirmed.
//
// The production flag and the purge's own preconditions (PurgeReady, the
// email and store estate) are not re-asked here because each door already
// reads them after this call, under the lock. Nothing about a temporary row
// stops a trash or a purge.
func (s *Server) recheckUnderLock(ctx context.Context, acct *Account, app, verb string, purge bool, now time.Time) (*AppLife, *lockedRefusal) {
	if err := s.settleApp(ctx, acct.ID, acct.Sqid, app, now, s.doorEvidence); err != nil {
		log.Printf("console: %s %s/%s: settle: %v", verb, acct.Sqid, app, err)
		return nil, &lockedRefusal{Kind: lockedUnreadable, Err: err}
	}
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		log.Printf("console: %s %s/%s: re-read: %v", verb, acct.Sqid, app, err)
		return nil, &lockedRefusal{Kind: lockedUnreadable, Err: err}
	}
	if life == nil {
		return nil, &lockedRefusal{Kind: lockedGone}
	}
	switch {
	case purge && (!life.Trashed() || life.Restoring):
		return nil, &lockedRefusal{Kind: lockedWrongState, Err: release.ErrNotTrashed}
	case !purge && life.Restoring:
		return nil, &lockedRefusal{Kind: lockedWrongState}
	case !purge && life.Trashed():
		tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			log.Printf("console: %s %s/%s: re-read marker: %v", verb, acct.Sqid, app, err)
			return nil, &lockedRefusal{Kind: lockedUnreadable, Err: err}
		}
		if tomb == nil {
			return nil, &lockedRefusal{Kind: lockedWrongState}
		}
		// Already trashed, marker and all: the door's success path answers.
	}
	if msg, status := s.controlPlaneRefusal(acct, app, verb); msg != "" {
		return nil, &lockedRefusal{Kind: lockedControlPlane, Msg: msg, Status: status}
	}
	return life, nil
}
```

restore.go already imports `release`, `log`, `context` and `time`; nothing else is needed.

`handleAPITrashApp` (apicli.go:1196): keep the pre-lock `refuseControlPlane` at :1209 as an early hint. After the `s.cfg.Releases == nil` check and the `ctx` line (lines 1219-1220), before `GetProduction` (so the production flag is read under the lock):

```go
	// Every transition takes the app's lock and settles first (spec §2, §5).
	// The checks above ran before the lock: ask again. An app already in the
	// Trash with its marker falls through to the idempotent path below.
	defer s.lockApp(acct.Sqid, app)()
	if _, ref := s.recheckUnderLock(ctx, acct, app, "trashed", false, time.Now()); ref != nil {
		switch ref.Kind {
		case lockedGone:
			http.NotFound(w, r) // what apiAccountApp's gate answers for this app now
		case lockedControlPlane:
			jsonError(w, ref.Status, ref.Msg)
		default:
			// Existing copy (apicli.go:1275): the same answer an unreadable
			// marker already gets from this door, and the retry is safe.
			jsonError(w, http.StatusBadGateway, "could not confirm the trash window — try again")
		}
		return
	}
```

`handleAppDelete` (appsettings.go:972): keep the pre-lock `controlPlaneRefusal` at :991 as a hint. After `requireFreshAuth` and the `ctx` line (:1008-1009), before `GetProduction` (:1013):

```go
	defer s.lockApp(acct.Sqid, app)()
	if _, ref := s.recheckUnderLock(ctx, acct, app, "trashed", false, time.Now()); ref != nil {
		switch ref.Kind {
		case lockedGone:
			back("err", app+" no longer exists.") // COPY-REVIEW C7.2
		case lockedControlPlane:
			back("err", ref.Msg)
		default:
			back("err", "Could not confirm the trash marker. Nothing was changed. Try again.") // COPY-REVIEW C7.1
		}
		return
	}
```

`handlePurgeApp` (ownership.go:313): keep the pre-lock `controlPlaneRefusal` at :335 as a hint. After `requireFreshAuth` (:340) and the `s.cfg.Releases == nil` check (:343-346), before `PurgeReady` (:357), so the settle, the re-check, `PurgeReady`, the email and store checks, every teardown and the sweep all run under the one lock:

```go
	defer s.lockApp(acct.Sqid, app)()
	if _, ref := s.recheckUnderLock(r.Context(), acct, app, "deleted", true, time.Now()); ref != nil {
		switch ref.Kind {
		case lockedControlPlane:
			fail(ref.Msg)
		case lockedGone:
			// Existing copy: purgeAdvice's "not in the trash ... may have been
			// restored, or already deleted" (ownership.go:500).
			fail(purgeAdvice(release.ErrNotTrashed, app))
		default:
			// lockedWrongState carries ErrNotTrashed; lockedUnreadable carries
			// the read error, which purgeAdvice answers with its existing
			// "still in the trash, try again" sentence.
			fail(purgeAdvice(ref.Err, app))
		}
		return
	}
```

`TestPurgeRefusesARestoredAppBeforeTouchingItsStore` (deletion_test.go:745) now reaches its refusal one step earlier: the settle finds no marker and objects present, finishes the restore on the row, and `lockedWrongState` maps to the same `purgeAdvice(release.ErrNotTrashed, ...)` sentence the old `PurgeReady` refusal produced. Its store, variables, audit and object assertions are unchanged, and so is its "not in the trash" check.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestRestore|TestTrashDoorsSetTheWindowForTemporaryRows|TestManualPurgeAfterAFailedTrashRowUpdate|TestDestructiveDoorsRecheckAfterTheLock|TestTrashAfterAHeadlessTrashIsIdempotent|TestTrash|TestDeleteNow|TestPurge|TestAPITrash|TestAPIRestore|TestAppDelete|TestControlPlane' -count=1`

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/provision/ -run 'TestReconcileDeclinesTrashedApp' -count=1`
Expected: PASS, unchanged. This is the box-side half of `TestRestoreOfAProvisionedTemporaryStaticApp`: a record whose app's marker is gone is minted again. No box code changes.
Expected: PASS, with `TestAPITrashTwiceKeepsTheClock`, `TestAPITrashUnconfirmedWindowIsRefused` and `TestPurgeRefusesARestoredAppBeforeTouchingItsStore` passing unchanged: this task edits none of their assertions.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console
git add internal/console/restore.go internal/console/restore_test.go internal/console/temphook_test.go internal/console/apicli.go internal/console/ownership.go internal/console/appsettings.go
git commit -m "console: one restore for every door, trash doors lock and settle

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---
### Task 8: The expiry pass

**Files:**
- Create: `internal/console/expirypass.go`
- Modify: `cmd/console/main.go:372` (start the pass after `StartScanPass`)
- Test: `internal/console/expirypass_test.go` (new)

**Interfaces:**
- Consumes: `Store.TemporaryAppRows`, `Store.PurgeDueApps`, `Store.AppLife`, `Store.ExpireAppRow`, `Store.PurgeAppRow`, `AppRow` (Task 2); `lockApp`, `settleApp`, `listEvidence`, `isTrashMarkerKey`, `evidenceFunc` (Task 4); `release.TrashApp`, `release.ReadAppTombstone`, `release.PurgeAppIfTrashedAt`, `release.ErrNotTrashed` (Task 1); `mail.Get`, `s.mailAppDomains` (apimail.go:308); `s.audit`, `s.bumpSerial`; test helpers `tempApp`, `lifeOf`, `markerOf`, `trashedTemp`, `hookStore`, `deletableStore` (view_test.go:20), `putMailRecord` (appsettings_test.go:1164).
- Produces:
  - `const expiryPassInterval = 5 * time.Minute`, `const expiryActor = "expiry"`
  - `func (s *Server) StartExpiryPass(ctx context.Context)`
  - `func (s *Server) expiryPass(ctx context.Context, now time.Time)` (the clock is a parameter: tests drive it directly)
  - `func (s *Server) settleSweep(ctx context.Context, rows []AppRow, keys []string, now time.Time, ev evidenceFunc)`
  - `func (s *Server) expireOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc)`
  - `func (s *Server) purgeOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc)`
  - `func (s *Server) mailEstate(ctx context.Context, acct *Account, app string) (bool, error)`

- [ ] **Step 1: Write the failing tests**

```go
// internal/console/expirypass_test.go
package console

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

// Spec §9: expire -> trash -> purge at 3 days, on a fake clock.
func TestExpiryPassExpiresThenPurgesAtThreeDays(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second).Add(time.Hour)
	tempApp(t, fx, "tmp-a", now.Add(-time.Minute))
	fx.srv.expiryPass(ctx, now)
	tomb := markerOf(t, fx, "tmp-a")
	if tomb == nil || !tomb.DeletedAt.Equal(now) || tomb.Actor != expiryActor {
		t.Fatalf("marker = %+v, want one written by the pass at %v", tomb, now)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.DeletedAt != now.Unix() || l.PurgeAfter != now.Unix()+72*3600 {
		t.Fatalf("row = %+v, want trashed with the 3-day window", l)
	}
	fx.srv.expiryPass(ctx, now.Add(72*time.Hour-time.Second))
	if markerOf(t, fx, "tmp-a") == nil {
		t.Fatal("purged before the 3 days were up")
	}
	fx.srv.expiryPass(ctx, now.Add(72*time.Hour))
	if keys, _ := fx.rel.List(ctx, "apps/"+fx.sqid+"/tmp-a/"); len(keys) != 0 {
		t.Fatalf("objects left after the early purge: %v", keys)
	}
	if l := lifeOf(t, fx, "tmp-a"); l != nil {
		t.Fatalf("row = %+v, want it gone with the name", l)
	}
}

// Review Focus 3.
func TestExpiryBoundaryIsInclusive(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	tempApp(t, fx, "tmp-now", now)
	tempApp(t, fx, "tmp-later", now.Add(time.Second))
	fx.srv.expiryPass(context.Background(), now)
	if l := lifeOf(t, fx, "tmp-now"); !l.Trashed() {
		t.Error("expires_at == now did not expire")
	}
	if l := lifeOf(t, fx, "tmp-later"); l.Trashed() {
		t.Error("expires_at == now+1s expired early")
	}
}

// Spec §9: a keep between candidate listing and lock acquisition; the pass
// must skip.
func TestExpirySkipsAKeepThatLandedAfterTheListing(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	tempApp(t, fx, "tmp-a", now.Add(-time.Minute))
	rows, _ := fx.st.TemporaryAppRows()
	fx.st.KeepApp(OpsAccountID, "tmp-a")
	for _, r := range rows {
		fx.srv.expireOne(context.Background(), r, now, always(true))
	}
	if markerOf(t, fx, "tmp-a") != nil {
		t.Fatal("the pass trashed an app a keep had made permanent")
	}
	if l := lifeOf(t, fx, "tmp-a"); l.Trashed() || l.ExpiresAt != 0 {
		t.Fatalf("row = %+v, want live and permanent", l)
	}
}

// Spec §9: failure at step 3 retries.
func TestExpiryRetriesAFailedTrash(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now().Truncate(time.Second)
	tempApp(t, fx, "tmp-a", now.Add(-time.Minute))
	fx.srv.cfg.Releases = &hookStore{Store: fx.rel, failPut: map[string]int{release.AppTombstoneKey(fx.sqid, "tmp-a"): 1}}
	fx.srv.expiryPass(context.Background(), now)
	if markerOf(t, fx, "tmp-a") != nil || lifeOf(t, fx, "tmp-a").Trashed() {
		t.Fatal("a failed marker write changed something")
	}
	fx.srv.expiryPass(context.Background(), now.Add(5*time.Minute))
	if l := lifeOf(t, fx, "tmp-a"); !l.Trashed() || l.DeletedAt != now.Add(5*time.Minute).Unix() {
		t.Fatalf("row after the retry = %+v", l)
	}
}

// Spec §9: restore -> keep -> trash between decision and purge; the stale
// decision refuses through PurgeAppIfTrashedAt.
func TestEarlyPurgeRefusesAMarkerFromAnotherTrash(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	decided := now.Add(-72 * time.Hour)
	trashedTemp(t, fx, "tmp-a", decided)
	// The bucket moved on: restored, kept and trashed again by hand.
	release.RestoreApp(ctx, fx.rel, fx.sqid, "tmp-a")
	release.TrashApp(ctx, fx.rel, fx.sqid, "tmp-a", "paul@keymail.dev", now.Add(-time.Hour))
	rows, _ := fx.st.PurgeDueApps(now)
	for _, r := range rows {
		fx.srv.purgeOne(ctx, r, now, always(true))
	}
	if keys, _ := fx.rel.List(ctx, "apps/"+fx.sqid+"/tmp-a/"); len(keys) < 2 {
		t.Fatalf("a stale decision destroyed objects: %v", keys)
	}
	if lifeOf(t, fx, "tmp-a") == nil {
		t.Fatal("a stale decision freed the name")
	}
}

// Spec §9: an interrupted purge resumes.
func TestEarlyPurgeResumesAfterAnInterruption(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
	fx.rel.Put(ctx, "apps/"+fx.sqid+"/tmp-a/releases/v1/site.tar.gz", []byte("x"), "")
	fx.srv.cfg.Releases = &hookStore{Store: fx.rel, failDelete: map[string]int{"apps/" + fx.sqid + "/tmp-a/releases/v1/site.tar.gz": 1}}
	fx.srv.expiryPass(ctx, now)
	if lifeOf(t, fx, "tmp-a") == nil || markerOf(t, fx, "tmp-a") == nil {
		t.Fatal("an interrupted purge lost its marker or its row")
	}
	fx.srv.expiryPass(ctx, now.Add(5*time.Minute))
	if l := lifeOf(t, fx, "tmp-a"); l != nil {
		t.Fatalf("row = %+v after the resumed purge, want gone", l)
	}
}

// Spec §9: ErrNotTrashed with an empty prefix finalises; with objects, restores.
//
// The branch is only reached when the marker disappears AFTER purgeOne's
// settle read it and BEFORE PurgeAppIfTrashedAt reads it: a marker gone
// before the pass is repaired by the settle sweep and never gets that far.
// So the hook deletes the marker on its second read. Reads of the marker key
// in one pass over a due, consistent row: purgeOne's settleApp (1), then
// PurgeAppIfTrashedAt's purgeReady (2). The sweep reads nothing for a row
// whose trash state already agrees with the listing.
func TestEarlyPurgeNotTrashedBranches(t *testing.T) {
	for _, objects := range []bool{false, true} {
		t.Run(map[bool]string{false: "no objects finalises", true: "objects restore"}[objects], func(t *testing.T) {
			fx := newConsoleFixture(t)
			ctx := context.Background()
			now := time.Now().Truncate(time.Second)
			trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
			if !objects {
				// The marker is the only key left under the prefix. kass's
				// objects keep the tripwire satisfied.
				if err := fx.rel.Delete(ctx, "apps/"+fx.sqid+"/tmp-a/channels/edge.json"); err != nil {
					t.Fatal(err)
				}
			}
			marker := release.AppTombstoneKey(fx.sqid, "tmp-a")
			reads := 0
			fx.srv.cfg.Releases = &hookStore{Store: fx.rel, onGet: func(key string) {
				if key != marker {
					return
				}
				reads++
				if reads == 2 {
					fx.rel.Delete(ctx, marker)
				}
			}}
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			fx.srv.expiryPass(ctx, now)

			if reads < 2 {
				t.Fatalf("the marker was read %d time(s); the purge never reached its own precondition read", reads)
			}
			if !strings.Contains(logged.String(), "left the trash before its purge") {
				t.Fatalf("the ErrNotTrashed branch did not run; log:\n%s", logged.String())
			}
			l := lifeOf(t, fx, "tmp-a")
			if !objects {
				if l != nil {
					t.Fatalf("row = %+v, want finalised (no marker, no objects, evidence)", l)
				}
				return
			}
			if l == nil || l.Trashed() || l.Restoring || l.PurgeAfter != 0 || l.ExpiresAt != now.Add(temporaryTTLDefault).Unix() {
				t.Fatalf("row = %+v, want restored: live, no deadline, expiry now+7d", l)
			}
			if keys, _ := fx.rel.List(ctx, "apps/"+fx.sqid+"/tmp-a/"); len(keys) == 0 {
				t.Fatal("the restore branch destroyed objects")
			}
		})
	}
}

// Spec §9: control-plane and email-estate backstops refuse without tearing down.
func TestEarlyPurgeBackstops(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	t.Run("control plane", func(t *testing.T) {
		fx := newConsoleFixture(t)
		trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
		// Unreachable through any door (Task 6); set by hand to prove the backstop.
		fx.st.db.Exec(`UPDATE apps SET control_plane = 1 WHERE app = 'tmp-a'`)
		fx.srv.expiryPass(ctx, now)
		if markerOf(t, fx, "tmp-a") == nil || lifeOf(t, fx, "tmp-a") == nil {
			t.Fatal("the pass purged the control plane")
		}
	})
	t.Run("email estate", func(t *testing.T) {
		fx := newConsoleFixture(t)
		trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
		putMailRecord(t, fx, "tmp-a", &mail.Record{
			Declared:    &mail.Declared{EnvPrefix: "CARLOS_SMTP", From: "hi@example.com", At: now},
			Provisioned: &mail.Provisioned{KeyID: "AKIA1", Active: true, At: now},
		})
		fx.srv.expiryPass(ctx, now)
		if markerOf(t, fx, "tmp-a") == nil || lifeOf(t, fx, "tmp-a") == nil {
			t.Fatal("the pass purged an app with email estate")
		}
	})
}

// Spec §9 "Empty bucket": startup materialize and several passes against an
// empty replacement bucket, then one holding only trash markers. No marker is
// written and both rows survive unchanged.
func TestExpiryPassAgainstTheWrongBucket(t *testing.T) {
	for _, markersOnly := range []bool{false, true} {
		fx := newConsoleFixture(t)
		ctx := context.Background()
		now := time.Now().Truncate(time.Second)
		trashedTemp(t, fx, "tmp-due", now.Add(-72*time.Hour))
		tempApp(t, fx, "tmp-expired", now.Add(-time.Hour))
		before := map[string]AppLife{"tmp-due": *lifeOf(t, fx, "tmp-due"), "tmp-expired": *lifeOf(t, fx, "tmp-expired")}
		dir := filepath.Join(t.TempDir(), "wrong")
		wrong := &deletableStore{Store: release.NewDirStore(dir), root: dir}
		if markersOnly {
			release.TrashApp(ctx, wrong, fx.sqid, "someone-else", "paul@keymail.dev", now)
		}
		fx.srv.cfg.Releases = wrong
		materializeQuietly(ctx, wrong, fx.st)
		for i := 0; i < 3; i++ {
			fx.srv.expiryPass(ctx, now.Add(time.Duration(i)*5*time.Minute))
		}
		keys, _ := wrong.List(ctx, "apps/")
		if want := map[bool]int{false: 0, true: 1}[markersOnly]; len(keys) != want {
			t.Fatalf("markersOnly=%v: the wrong bucket now holds %v", markersOnly, keys)
		}
		for app, b := range before {
			if l := lifeOf(t, fx, app); l == nil || *l != b {
				t.Fatalf("markersOnly=%v: %s = %+v, want unchanged %+v", markersOnly, app, l, b)
			}
		}
	}
}

// Spec §9 "Settle sweep": a manual trash of a temporary app with 30 days left
// whose row update failed. No restart, no user action: the next pass settles
// it, and the early purge runs at 3 days.
func TestSettleSweepRepairsAFailedManualTrash(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	tempApp(t, fx, "tmp-a", now.Add(30*24*time.Hour))
	release.TrashApp(ctx, fx.rel, fx.sqid, "tmp-a", "paul@keymail.dev", now)
	fx.srv.expiryPass(ctx, now.Add(time.Minute))
	if l := lifeOf(t, fx, "tmp-a"); l.DeletedAt != now.Unix() || l.PurgeAfter != now.Unix()+72*3600 {
		t.Fatalf("row after the sweep = %+v, want trashed at the marker's clock with the 3-day window", l)
	}
	fx.srv.expiryPass(ctx, now.Add(72*time.Hour))
	if l := lifeOf(t, fx, "tmp-a"); l != nil {
		t.Fatalf("row = %+v, want purged at 3 days", l)
	}
}

// Spec §9: an early purge whose final marker delete fails, with no other keys
// in the bucket. The next pass trips the tripwire, still retries the purge,
// finishes, and removes the row.
func TestEarlyPurgeOfTheLastAppRetriesUnderTheTripwire(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(t.TempDir(), "only")
	only := &deletableStore{Store: release.NewDirStore(dir), root: dir}
	fx.srv.cfg.Releases = only
	fx.rel = only
	trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
	marker := release.AppTombstoneKey(fx.sqid, "tmp-a")
	fx.srv.cfg.Releases = &hookStore{Store: only, failDelete: map[string]int{marker: 1}}
	fx.srv.expiryPass(ctx, now)
	if keys, _ := only.List(ctx, "apps/"); len(keys) != 1 || keys[0] != marker {
		t.Fatalf("after the first pass the bucket holds %v, want only the marker", keys)
	}
	if lifeOf(t, fx, "tmp-a") == nil {
		t.Fatal("the row went before the marker")
	}
	fx.srv.expiryPass(ctx, now.Add(5*time.Minute))
	if keys, _ := only.List(ctx, "apps/"); len(keys) != 0 {
		t.Fatalf("the retry left %v", keys)
	}
	if l := lifeOf(t, fx, "tmp-a"); l != nil {
		t.Fatalf("row = %+v, want gone", l)
	}
}
```

`fx.rel = only` in the last test repoints `tempApp`/`markerOf` at the one-app bucket; `trashedTemp` seeds through `fx.rel`. The fixture's `kass` row has no objects in that bucket and stays live: a live row with no marker is never touched.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestExpiry|TestEarlyPurge|TestSettleSweep' -count=1`
Expected: FAIL to compile: `fx.srv.expiryPass undefined`, `undefined: expiryActor`.

- [ ] **Step 3: Implement**

Create `internal/console/expirypass.go`:

```go
// The expiry pass (temporary static sites spec §5): the only actor that
// expires or early-purges anything. Its own ticker, beside economicspass.go
// and scanpass.go. Every step takes the per-app mutex keep, ttl, restore,
// trash and the purge door take, settles first, and re-reads the row: the
// candidate lists taken before the lock are only hints.
package console

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

const (
	expiryPassInterval = 5 * time.Minute
	// expiryActor is who the pass's trash markers and audit rows name.
	expiryActor = "expiry"
)

// StartExpiryPass runs the pass now and then every five minutes until ctx is
// done, StartScanPass's shape. It runs whether or not CARLOS_TEMPORARY_APPS is
// set: apps created while it was on must still expire after it is turned off.
func (s *Server) StartExpiryPass(ctx context.Context) {
	if s.cfg.Releases == nil {
		return
	}
	t := time.NewTicker(expiryPassInterval)
	defer t.Stop()
	for {
		s.expiryPass(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// expiryPass is one pass at the given clock.
//
// It lists apps/ once, for the tripwire and the settle sweep. With no
// evidence (spec §2, a tripped pass) it expires nothing and finalises nothing
// from absence, but it still runs the sweep's presence branch and still
// retries early purges: PurgeAppIfTrashedAt acts only on a marker whose clock
// matches the row, and a wrong, empty bucket has no such marker.
func (s *Server) expiryPass(ctx context.Context, now time.Time) {
	rows, err := s.store.TemporaryAppRows()
	if err != nil {
		log.Printf("console: expiry pass: list temporary apps: %v", err)
		return
	}
	due, err := s.store.PurgeDueApps(now)
	if err != nil {
		log.Printf("console: expiry pass: list purges due: %v", err)
		return
	}
	if len(rows) == 0 && len(due) == 0 {
		return
	}
	keys, listed, evidence := s.listEvidence(ctx)
	ev := func(context.Context) bool { return evidence }
	if !evidence {
		log.Printf("console: expiry pass: the apps/ listing holds nothing but trash markers, or could not be read; " +
			"expiring nothing and finalising nothing this pass. Is CARLOS_DEPLOYMENT_BUCKET pointing at the right bucket?")
	}
	if listed {
		s.settleSweep(ctx, rows, keys, now, ev)
	}
	if evidence {
		for _, r := range rows {
			if !r.Deleted && r.ExpiresAt > 0 && r.ExpiresAt <= now.Unix() {
				s.expireOne(ctx, r, now, ev)
			}
		}
	}
	for _, r := range due {
		s.purgeOne(ctx, r, now, ev)
	}
}

// settleSweep (spec §5, astra 8.1) compares every temporary row with the
// listing already taken: a row whose trash state disagrees with its marker,
// or that is mid-restore, is settled under its lock. This repairs a trash door
// that wrote the marker and failed its row update while the expiry is still
// far off. No extra listing; a GET only for the rows that disagree.
func (s *Server) settleSweep(ctx context.Context, rows []AppRow, keys []string, now time.Time, ev evidenceFunc) {
	markers := make(map[string]bool)
	for _, k := range keys {
		if isTrashMarkerKey(k) {
			markers[k] = true
		}
	}
	for _, r := range rows {
		if markers[release.AppTombstoneKey(r.Sqid, r.App)] == r.Deleted && !r.Restoring {
			continue
		}
		func() {
			defer s.lockApp(r.Sqid, r.App)()
			if err := s.settleApp(ctx, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
				log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
			}
		}()
	}
}

// expireOne is spec §5 "Expire", steps 1-4, for one candidate.
func (s *Server) expireOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc) {
	defer s.lockApp(r.Sqid, r.App)()
	if err := s.settleApp(ctx, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
		log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
		return
	}
	life, err := s.store.AppLife(r.AccountID, r.App)
	if err != nil {
		log.Printf("console: expiry pass: read %s/%s: %v", r.Sqid, r.App, err)
		return
	}
	// A keep that ran after the listing set expires_at = 0, which fails > 0.
	if life == nil || life.ExpiresAt <= 0 || life.ExpiresAt > now.Unix() || life.Trashed() || life.Restoring {
		return
	}
	acct := &Account{ID: r.AccountID, Sqid: r.Sqid}
	if life.ControlPlane {
		log.Printf("console: expiry pass: %s/%s is marked as the control plane; not expiring it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "expire-refused", "did not move "+r.App+" to the trash: it is marked as the control plane") // COPY-REVIEW C8.1
		return
	}
	if err := release.TrashApp(ctx, s.cfg.Releases, r.Sqid, r.App, expiryActor, now); err != nil {
		log.Printf("console: expiry pass: trash %s/%s: %v", r.Sqid, r.App, err)
		return // step 3 wrote nothing; the next pass tries again
	}
	// Create-only: a marker that already existed keeps its clock, the same
	// re-read handleAPITrashApp does.
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, r.Sqid, r.App)
	if err != nil || tomb == nil {
		log.Printf("console: expiry pass: re-read marker %s/%s: %v", r.Sqid, r.App, err)
		return
	}
	if ok, err := s.store.ExpireAppRow(r.AccountID, r.App, tomb.DeletedAt); err != nil || !ok {
		// The marker stands and the row is live. The next door or pass to
		// touch the app settles it, with the temporary window (spec §5).
		log.Printf("console: expiry pass: mark %s/%s trashed: changed=%v err=%v", r.Sqid, r.App, ok, err)
		return
	}
	s.audit(acct, r.App, expiryActor, "expire", "moved "+r.App+" to the trash: it reached its expiry") // COPY-REVIEW C8.2
	s.bumpSerial(ctx)
}

// purgeOne is spec §5 "Early purge" for one candidate.
func (s *Server) purgeOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc) {
	defer s.lockApp(r.Sqid, r.App)()
	if err := s.settleApp(ctx, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
		log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
		return
	}
	life, err := s.store.AppLife(r.AccountID, r.App)
	if err != nil {
		log.Printf("console: expiry pass: read %s/%s: %v", r.Sqid, r.App, err)
		return
	}
	if life == nil || !life.Trashed() || life.PurgeAfter <= 0 || life.PurgeAfter > now.Unix() || life.PurgeFor <= 0 {
		return // restored, purged, or never due: settling answered it
	}
	acct := &Account{ID: r.AccountID, Sqid: r.Sqid}
	// The backstops (spec §5). §4 makes both unreachable; if either is ever
	// reached, the app waits for a person at the console's purge door.
	if life.ControlPlane {
		log.Printf("console: expiry pass: %s/%s is marked as the control plane; not purging it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "purge-refused", "did not delete "+r.App+": it is marked as the control plane") // COPY-REVIEW C8.3
		return
	}
	switch estate, err := s.mailEstate(ctx, acct, r.App); {
	case err != nil:
		log.Printf("console: expiry pass: read email estate %s/%s: %v; not purging", r.Sqid, r.App, err)
		return
	case estate:
		log.Printf("console: expiry pass: %s/%s has email estate; not purging it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "purge-refused", "did not delete "+r.App+": it has email set up. Delete it from the Trash page") // COPY-REVIEW C8.4
		return
	}
	err = release.PurgeAppIfTrashedAt(ctx, s.cfg.Releases, s.cfg.ReleasePub, r.Sqid, r.App, time.Unix(life.PurgeFor, 0), now)
	switch {
	case err == nil:
		if err := s.store.PurgeAppRow(r.AccountID, r.App); err != nil {
			log.Printf("console: expiry pass: release the name %s/%s: %v", r.Sqid, r.App, err)
			return
		}
		s.audit(acct, r.App, expiryActor, "purge", "deleted "+r.App+" permanently, 3 days after it went to the trash") // COPY-REVIEW C8.5
	case errors.Is(err, release.ErrNotTrashed):
		// Not "restored" (spec §5, astra 2.4): a finished purge whose row
		// write failed, a box purge, a headless restore and a crashed
		// restore all look the same at the marker. settleApp tells them
		// apart by listing the prefix, under the tripwire.
		log.Printf("console: expiry pass: %s/%s left the trash before its purge; settling it", r.Sqid, r.App)
		if err := s.settleApp(ctx, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
			log.Printf("console: expiry pass: settle %s/%s after ErrNotTrashed: %v", r.Sqid, r.App, err)
		}
	default:
		// Interrupted, a clock mismatch, a production flag, store estate:
		// purge_after stays, and the next pass resumes or refuses again.
		log.Printf("console: expiry pass: early purge %s/%s: %v", r.Sqid, r.App, err)
	}
}

// mailEstate is the purge door's email test (ownership.go, handlePurgeApp):
// a provisioned sender, a standalone credential, or any domain claim. Unlike
// the door, an unreadable domain list is an error here: the pass acts on its
// own authority and fails toward keeping.
func (s *Server) mailEstate(ctx context.Context, acct *Account, app string) (bool, error) {
	rec, _, err := mail.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return false, err
	}
	if rec != nil && (rec.Provisioned != nil || len(rec.Standalone) > 0) {
		return true, nil
	}
	doms, err := s.mailAppDomains(ctx, acct, app)
	if err != nil {
		return false, err
	}
	return len(doms) > 0, nil
}
```

`cmd/console/main.go`, after `go srv.StartScanPass(...)` (line 372):

```go
	// The temporary-app expiry pass (internal/console/expirypass.go). Same
	// placement rule as every pass above: started here, never in NewServer.
	go srv.StartExpiryPass(context.Background())
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestExpiry|TestEarlyPurge|TestSettleSweep|TestSettleApp|TestMaterialize' -count=1`
Expected: PASS.

Run: `GOCACHE=$TMPDIR/gocache go build ./cmd/console/`
Expected: builds.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console cmd/console
git add internal/console/expirypass.go internal/console/expirypass_test.go cmd/console/main.go
git commit -m "console: the expiry pass expires, sweeps, and purges temporary apps at 3 days

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---
### Task 9: `ttl`, `keep` and `list` doors, and the Keep button

**Files:**
- Modify: `internal/console/apitemporary.go` (Task 5's file: helpers and handlers)
- Modify: `internal/console/authcli.go` (three routes after `/new-temporary`)
- Modify: `internal/console/server.go:1202` (browser route after `/rename`), `:1441` (`page`: `ExpiresAt`), `:2685-2702` (`appPage`)
- Modify: `internal/console/templates/appnav.html:2-5`
- Test: `internal/console/apitemporary_test.go`

**Interfaces:**
- Consumes: `lockApp`, `settleApp`, `doorEvidence` (Task 4); `temporaryTTL` (Task 5); `Store.AppLife`, `Store.KeepApp`, `Store.SetAppExpiry`, `Store.AppLivesIn`, `effectivePurgeAt` (Task 2); `apiAccountApp`, `apiPrincipalAccount`, `allowWrite`, `accountApp`.
- Produces:
  - `var errAppGone, errTemporaryInTrash, errNotTemporary error`
  - `func (s *Server) keepApp(ctx context.Context, acct *Account, app string, now time.Time) error`
  - `func (s *Server) setAppTTL(ctx context.Context, acct *Account, app string, ttl time.Duration, now time.Time) (time.Time, error)`
  - `func (s *Server) handleAPIAppKeep(w http.ResponseWriter, r *http.Request)`, `handleAPIAppTTL`, `handleAPIAppList`, `handleAppKeep` (browser)
  - `page.ExpiresAt time.Time` (zero for a permanent app)
  - Wire: `POST /api/cli/apps/{account}/{app}/ttl {"ttl_seconds": N}` → 200 `{"app", "expires_at"}`; `POST /api/cli/apps/{account}/{app}/keep` → 200 `{"app", "expires_at": null}`; `GET /api/cli/apps/{account}/list` → 200 JSON array of `{"app", "deleted_at", "expires_at", "purge_after"}`, RFC 3339 or null, trashed apps included, `purge_after` = `effectivePurgeAt` for trashed rows; `POST /a/{sqid}/apps/{app}/keep` (browser, any member, CSRF, no passkey)

- [ ] **Step 1: Write the failing tests**

Append to `internal/console/apitemporary_test.go` (add `"context"`, `"encoding/json"`, `"net/url"` and `release` to its imports if missing). `postJSON`/`getJSON` are only used where the door answers JSON; a door expected to answer `http.NotFound`'s plain text is driven with `rawReq` and checked with `assertNotFound` (apiinstances_test.go:42-96).

```go
func appURL(fx *consoleFixture, app, tail string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/" + app + tail
}

func TestKeepMakesATemporaryAppPermanent(t *testing.T) {
	fx, token := temporaryFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(time.Hour))
	status, out := postJSON(t, appURL(fx, "tmp-a", "/keep"), map[string]string{}, token)
	if status != http.StatusOK || out["app"] != "tmp-a" || out["expires_at"] != nil {
		t.Fatalf("keep = %d %v, want 200 with expires_at null", status, out)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.Temporary() {
		t.Fatalf("row = %+v, want permanent", l)
	}
}

func TestTTLMovesTheExpiry(t *testing.T) {
	fx, token := temporaryFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(time.Hour))
	before := time.Now()
	status, out := postJSON(t, appURL(fx, "tmp-a", "/ttl"), map[string]int64{"ttl_seconds": 5 * 86400}, token)
	if status != http.StatusOK {
		t.Fatalf("ttl = %d %v", status, out)
	}
	exp, _ := time.Parse(time.RFC3339, str(t, out, "expires_at"))
	if d := exp.Sub(before); d < 5*24*time.Hour-time.Minute || d > 5*24*time.Hour+time.Minute {
		t.Fatalf("expiry is %v away, want 5 days", d)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.ExpiresAt != exp.Unix() {
		t.Fatalf("row = %+v", l)
	}
}

// Review Focus 4.
func TestTTLAndKeepRefuseWhatTheyCannotChange(t *testing.T) {
	fx, token := temporaryFixture(t)
	for _, tail := range []string{"/keep", "/ttl"} {
		status, out := postJSON(t, appURL(fx, "kass", tail), map[string]int64{"ttl_seconds": 86400}, token)
		if status != http.StatusConflict {
			t.Errorf("%s on a permanent app = %d %v, want 409", tail, status, out)
		}
	}
	if l := lifeOf(t, fx, "kass"); l.Temporary() {
		t.Fatal("a door made a permanent app temporary")
	}
	tempApp(t, fx, "tmp-a", time.Now().Add(time.Hour))
	if status, _ := postJSON(t, appURL(fx, "tmp-a", "/ttl"), map[string]int64{"ttl_seconds": 3599}, token); status != http.StatusBadRequest {
		t.Errorf("ttl 3599 = %d, want 400", status)
	}
	if status, _ := postJSON(t, appURL(fx, "tmp-a", "/ttl"), map[string]int64{}, token); status != http.StatusBadRequest {
		t.Errorf("ttl with no ttl_seconds = %d, want 400", status)
	}
	fx.st.TrashAppRow(OpsAccountID, "tmp-a", time.Now())
	trashed := *lifeOf(t, fx, "tmp-a")
	// The live-app gate's answer is http.NotFound's plain text, not JSON, so
	// these go through rawReq (apiinstances_test.go:42): postJSON's doJSON
	// fails the test on any body that does not decode (authcli_test.go:62).
	for _, tail := range []string{"/keep", "/ttl"} {
		status, h, body := rawReq(t, http.MethodPost, appURL(fx, "tmp-a", tail), token, `{"ttl_seconds":86400}`)
		assertNotFound(t, tail+" on a trashed app", canonicalNotFound(t), status, h, body)
	}
	if l := lifeOf(t, fx, "tmp-a"); l == nil || *l != trashed {
		t.Fatalf("row = %+v after refused keep/ttl, want unchanged %+v", l, trashed)
	}
}

// Spec §9 "failure at step 4 followed by a keep": the marker is written and
// the row is live and expired. Keep settles first, finds the app in the
// Trash, and refuses; the row is left trashed with the 3-day window.
func TestKeepAfterAFailedExpiryStepFourIsRefused(t *testing.T) {
	fx, token := temporaryFixture(t)
	at := time.Now().Truncate(time.Second).Add(-time.Minute)
	tempApp(t, fx, "tmp-a", at)
	if err := release.TrashApp(context.Background(), fx.rel, fx.sqid, "tmp-a", expiryActor, at); err != nil {
		t.Fatal(err)
	}
	status, out := postJSON(t, appURL(fx, "tmp-a", "/keep"), map[string]string{}, token)
	if status != http.StatusConflict || !strings.Contains(str(t, out, "error"), "carlos apps restore") {
		t.Fatalf("keep = %d %v, want 409 pointing at carlos apps restore", status, out)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.DeletedAt != at.Unix() || l.PurgeAfter != at.Unix()+72*3600 || !l.Temporary() {
		t.Fatalf("row = %+v, want trashed at the marker's clock with the 3-day window, still temporary", l)
	}
}

// Spec §9 "/list": trashed apps shown; the accounts listing's []string
// unchanged; service-principal filtering matches.
func TestListShowsTheTrashAndFiltersServices(t *testing.T) {
	fx, token := temporaryFixture(t)
	now := time.Now().Truncate(time.Second)
	tempApp(t, fx, "tmp-live", now.Add(3*24*time.Hour))
	tempApp(t, fx, "tmp-gone", now.Add(time.Hour))
	fx.st.TrashAppRow(OpsAccountID, "tmp-gone", now)
	fx.st.TrashAppRow(OpsAccountID, "kass", now)

	list := func(tok string) map[string]map[string]any {
		t.Helper()
		status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/list", tok)
		if status != http.StatusOK {
			t.Fatalf("list = %d %s", status, body)
		}
		var rows []map[string]any
		if err := json.Unmarshal([]byte(body), &rows); err != nil {
			t.Fatalf("list is not a JSON array: %v\n%s", err, body)
		}
		out := map[string]map[string]any{}
		for _, r := range rows {
			out[r["app"].(string)] = r
		}
		return out
	}
	rows := list(token)
	if len(rows) != 3 {
		t.Fatalf("list = %v, want tmp-live, tmp-gone and kass", rows)
	}
	if r := rows["tmp-live"]; r["deleted_at"] != nil || r["purge_after"] != nil || r["expires_at"] != now.Add(3*24*time.Hour).UTC().Format(time.RFC3339) {
		t.Errorf("tmp-live = %v", r)
	}
	if r := rows["tmp-gone"]; r["purge_after"] != now.Add(72*time.Hour).UTC().Format(time.RFC3339) {
		t.Errorf("tmp-gone = %v, want purge_after 3 days after the trash", r)
	}
	if r := rows["kass"]; r["purge_after"] != now.Add(30*24*time.Hour).UTC().Format(time.RFC3339) || r["expires_at"] != nil {
		t.Errorf("kass = %v, want purge_after 30 days after the trash", r)
	}
	// The accounts listing keeps its []string of LIVE names.
	_, accts := getJSON(t, fx.ts.URL+"/api/cli/apps", token)
	for _, a := range accts["accounts"].([]any) {
		for _, name := range a.(map[string]any)["apps"].([]any) {
			if _, ok := name.(string); !ok || name == "kass" || name == "tmp-gone" {
				t.Errorf("accounts listing apps = %v, want live names only, as strings", a)
			}
		}
	}
	// An app-scoped service sees only its app.
	svc := serviceToken(t, fx.st, OpsAccountID, "live-ci", "tmp-live", svcrole.Publish)
	if rows := list(svc); len(rows) != 1 || rows["tmp-live"] == nil {
		t.Errorf("app-scoped list = %v, want only tmp-live", rows)
	}
}

func TestBrowserKeepButton(t *testing.T) {
	fx := newConsoleFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(time.Hour))
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-keep-button")
	if _, _, page := get(t, c, fx.u("/apps/tmp-a")); !strings.Contains(page, fx.path("/apps/tmp-a/keep")) {
		t.Fatal("the app page of a temporary app has no Keep form")
	}
	if _, _, page := get(t, c, fx.u("/apps/kass")); strings.Contains(page, "/apps/kass/keep") {
		t.Fatal("a permanent app shows a Keep form")
	}
	status, _, _ := postForm(t, c, fx.u("/apps/tmp-a/keep"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther {
		t.Fatalf("keep = %d, want 303", status)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.Temporary() {
		t.Fatal("the Keep button did not keep")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestKeep|TestTTL|TestListShowsTheTrashAndFiltersServices|TestBrowserKeepButton' -count=1`
Expected: FAIL: the `/keep`, `/ttl` and `/list` requests answer 404 or 405, and the app page has no Keep form.

- [ ] **Step 3: Implement**

Append to `internal/console/apitemporary.go` (add `"context"` and `"crypto/subtle"` to its imports):

```go
var (
	errAppGone          = errors.New("console: no such app")
	errTemporaryInTrash = errors.New("console: the app is in the trash")
	errNotTemporary     = errors.New("console: the app is permanent")
)

// temporaryLive takes the app's lock, settles, and returns the row if it is
// a live temporary app. The caller runs its update under the same lock.
// Settling first is what makes a keep after a failed expiry step 4 find the
// app in the Trash and refuse ("restore it first"), rather than succeed on a
// row the bucket has already trashed (spec §5).
func (s *Server) temporaryLive(ctx context.Context, acct *Account, app string, now time.Time) (*AppLife, error) {
	if err := s.settleApp(ctx, acct.ID, acct.Sqid, app, now, s.doorEvidence); err != nil {
		return nil, err
	}
	life, err := s.store.AppLife(acct.ID, app)
	switch {
	case err != nil:
		return nil, err
	case life == nil:
		return nil, errAppGone
	case life.Trashed() || life.Restoring:
		return nil, errTemporaryInTrash
	case !life.Temporary():
		return nil, errNotTemporary
	}
	return life, nil
}

// keepApp is `carlos apps keep` and the Keep button: expires_at = 0.
func (s *Server) keepApp(ctx context.Context, acct *Account, app string, now time.Time) error {
	defer s.lockApp(acct.Sqid, app)()
	if _, err := s.temporaryLive(ctx, acct, app, now); err != nil {
		return err
	}
	ok, err := s.store.KeepApp(acct.ID, app)
	if err != nil {
		return err
	}
	if !ok {
		return errTemporaryInTrash
	}
	return nil
}

// setAppTTL is `carlos apps ttl`: expires_at = now + ttl, live temporary
// apps only (spec §7). It never sets an expiry on a permanent row.
func (s *Server) setAppTTL(ctx context.Context, acct *Account, app string, ttl time.Duration, now time.Time) (time.Time, error) {
	defer s.lockApp(acct.Sqid, app)()
	if _, err := s.temporaryLive(ctx, acct, app, now); err != nil {
		return time.Time{}, err
	}
	exp := now.Add(ttl).Truncate(time.Second)
	ok, err := s.store.SetAppExpiry(acct.ID, app, exp)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		return time.Time{}, errTemporaryInTrash
	}
	return exp, nil
}

// lifecycleRefusal maps keepApp/setAppTTL's errors onto the JSON answer.
// It reports whether it wrote one.
func lifecycleRefusal(w http.ResponseWriter, r *http.Request, app string, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errAppGone):
		http.NotFound(w, r)
	case errors.Is(err, errTemporaryInTrash):
		jsonError(w, http.StatusConflict, app+" is in the Trash. Restore it first with: carlos apps restore "+app) // COPY-REVIEW C9.1
	case errors.Is(err, errNotTemporary):
		jsonError(w, http.StatusConflict, app+" is permanent. It has no expiry to move or keep") // COPY-REVIEW C9.2
	default:
		log.Printf("console: lifecycle %s: %v", app, err)
		jsonError(w, http.StatusInternalServerError, "could not change "+app+". Nothing was changed. Try again") // COPY-REVIEW C9.3
	}
	return true
}

func (s *Server) handleAPIAppKeep(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. Wait a minute and try again") // COPY-REVIEW C9.4
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if lifecycleRefusal(w, r, app, s.keepApp(ctx, acct, app, time.Now())) {
		return
	}
	s.audit(acct, app, addr, "keep", "made "+app+" permanent (cli)") // COPY-REVIEW C9.5
	writeJSON(w, http.StatusOK, map[string]any{"app": app, "expires_at": nil})
}

func (s *Server) handleAPIAppTTL(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. Wait a minute and try again") // COPY-REVIEW C9.4
		return
	}
	var req struct {
		TTLSeconds int64 `json:"ttl_seconds"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	ttl, err := temporaryTTL(req.TTLSeconds, false)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	exp, err := s.setAppTTL(ctx, acct, app, ttl, time.Now())
	if lifecycleRefusal(w, r, app, err) {
		return
	}
	s.audit(acct, app, addr, "ttl", "set "+app+" to expire "+exp.UTC().Format("2006-01-02 15:04 UTC")+" (cli)") // COPY-REVIEW C9.6
	writeJSON(w, http.StatusOK, map[string]any{"app": app, "expires_at": exp.UTC().Format(time.RFC3339)})
}

// handleAPIAppList is GET /api/cli/apps/{account}/list (spec §7): every app
// the caller can see in the account, trashed included, with its lifecycle
// times. New rather than a change to GET /api/cli/apps, whose "apps" field is
// a []string that clients decode as such. An app-scoped service sees its own
// app only, the filter handleAPIApps applies (apicli.go:532).
func (s *Server) handleAPIAppList(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiPrincipalAccount(w, r)
	if !ok {
		return
	}
	lives, err := s.store.AppLivesIn(acct.ID)
	if err != nil {
		log.Printf("console: api list %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not load apps") // COPY-REVIEW C9.7
		return
	}
	stamp := func(unix int64) any {
		if unix == 0 {
			return nil
		}
		return time.Unix(unix, 0).UTC().Format(time.RFC3339)
	}
	out := make([]map[string]any, 0, len(lives))
	for _, l := range lives {
		if p.Kind == PrincipalService && p.App != "" && l.App != p.App {
			continue
		}
		entry := map[string]any{"app": l.App, "deleted_at": stamp(l.DeletedAt), "expires_at": stamp(l.ExpiresAt), "purge_after": nil}
		if l.Trashed() {
			entry["purge_after"] = effectivePurgeAt(l.DeletedAt, l.PurgeAfter).Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAppKeep is the app page's Keep button (spec §7): any member, CSRF,
// no passkey, because keep only makes the app safer.
func (s *Server) handleAppKeep(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app), http.StatusSeeOther)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	switch err := s.keepApp(ctx, acct, app, time.Now()); {
	case err == nil:
	case errors.Is(err, errNotTemporary):
		back("ok", app+" is already permanent.") // COPY-REVIEW C9.8
		return
	case errors.Is(err, errTemporaryInTrash), errors.Is(err, errAppGone):
		back("err", app+" is in the Trash. Restore it from the Trash page first.") // COPY-REVIEW C9.9
		return
	default:
		log.Printf("console: keep %s/%s: %v", acct.Sqid, app, err)
		back("err", "Could not keep "+app+". Nothing was changed. Try again.") // COPY-REVIEW C9.10
		return
	}
	s.audit(acct, app, addr, "keep", "made "+app+" permanent") // COPY-REVIEW C9.5
	back("ok", app+" is permanent now. It will not expire.") // COPY-REVIEW C9.11
}
```

`internal/console/authcli.go`, after the `/new-temporary` route:

```go
	s.cliRoute("GET /api/cli/apps/{account}/list", svcrole.Allow(svcrole.Publish), s.handleAPIAppList)
	s.cliRoute("POST /api/cli/apps/{account}/{app}/ttl", svcrole.Allow(svcrole.Publish), s.handleAPIAppTTL)
	s.cliRoute("POST /api/cli/apps/{account}/{app}/keep", svcrole.Allow(svcrole.Publish), s.handleAPIAppKeep)
```

`internal/console/server.go`, after `POST /a/{sqid}/apps/{app}/rename` (line 1201):

```go
	s.mux.HandleFunc("POST /a/{sqid}/apps/{app}/keep", s.handleAppKeep)
```

`page` struct, next to `Trashed` (line 1441):

```go
	// ExpiresAt is when a temporary app moves to the Trash; zero for a
	// permanent one. appnav shows it with the Keep button.
	ExpiresAt time.Time
```

`appPage` (server.go), after `p.Detail = &views[0]` (line 2685):

```go
	if life, err := s.store.AppLife(acct.ID, app); err != nil {
		log.Printf("console: app lifecycle %s/%s: %v", acct.Sqid, app, err)
	} else if life != nil && life.Temporary() {
		p.ExpiresAt = time.Unix(life.ExpiresAt, 0).UTC()
	}
```

`internal/console/templates/appnav.html`, the `pagehead` block becomes:

```html
<div class="pagehead">
  <p class="eyebrow">App · {{.Account.Name}}</p>
  <h1>{{.AppName}}</h1>
  {{if not .ExpiresAt.IsZero}}
  <!-- COPY-REVIEW C9.12 -->
  <p class="small">Temporary. It moves to the Trash on {{fmtTime .ExpiresAt}}, and is deleted 3 days after that.</p>
  <form method="post" action="{{.Base}}/apps/{{.AppName}}/keep">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <!-- COPY-REVIEW C9.13 -->
    <button type="submit">Keep this app</button>
  </form>
  {{end}}
</div>
```

(`.Base` is what every form posts under, server.go:1432; `.CSRF` is on every account page.)

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestKeep|TestTTL|TestListShowsTheTrashAndFiltersServices|TestBrowserKeepButton|TestEveryCLIDoorNamesItsRoles|TestAPIApps|TestAppsListForAService' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/console
git add internal/console/apitemporary.go internal/console/apitemporary_test.go internal/console/authcli.go internal/console/server.go internal/console/templates/appnav.html
git commit -m "console: ttl, keep and list doors, and a Keep button on temporary apps

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 10: One deadline, everywhere it is shown

Spec §5 "One deadline, everywhere": the Trash view, the trash API's `restorable_until`, the browser delete confirmation and the CLI all show `effectivePurgeAt`, and direct-mode delete stops promising a window it cannot know.

**Files:**
- Modify: `internal/console/store.go:1509-1540` (`TrashedApp`, `TrashedAppsIn`)
- Modify: `internal/console/view.go:475-494` (`TrashedApps`)
- Modify: `internal/console/templates/trash.html:10-11, :35-39, :51-52`
- Modify: `internal/console/templates/app_settings.html:488-493` (the delete confirmation's restore window), `internal/console/templates/apps.html:24-25` (the account page's Trash link)
- Modify: `internal/console/server.go:71-73` (template funcs: add `temporaryCooloffDays` beside `trashCooloffDays`)
- Modify: `internal/console/apicli.go:1279-1295` (`handleAPITrashApp` response)
- Modify: `internal/console/appsettings.go:1052-1054` (`handleAppDelete` flash)
- Modify: `apps.go:84-120` (`appsUsage`: lines 88, 94 and 120 promise 30 days), `:222-243` (`runAppsDelete`), `:262-294` (`headlessTrash`), `:302-308` (`printTrashed`), `:384-385` (`runAppsRestore`'s headless line)
- Create: `temporary.go` (package main: `inDuration`)
- Test: `internal/console/deletion_test.go`, `apps_test.go`

**Interfaces:**
- Consumes: `effectivePurgeAt`, `Store.AppLife` (Task 2); `release.TemporaryCooloff` (Task 1).
- Produces:
  - `TrashedApp.PurgeAfter int64`
  - `func inDuration(d time.Duration) string` (package main): `in 3d`, `in 5h`, `in 12m`, `soon` for d <= 0
  - `func restoreHint(app string) string` (package main): delete's line about getting the app back, which never names `carlos add` for a `tmp-` app
  - `func printTrashed(app, restorableUntil string, now time.Time)` (was `printTrashed(app, restorableUntil string)`)
  - `func headlessTrash(ctx context.Context, store release.Store, pub ed25519.PublicKey, acct, app string, now time.Time) (time.Time, error)` now returns the marker's `DeletedAt` (was `DeletedAt + TrashCooloff`)
  - `func headlessTrashLines(app string, deletedAt, now time.Time) []string`
  - template func `temporaryCooloffDays` (3, from `release.TemporaryCooloff`); the delete confirmation picks it when `.ExpiresAt` (Task 9's `page` field, set by `appPage`) is non-zero

Every surface that promised 30 days was found with `grep -rn "trashCooloffDays\|TrashCooloff\|30 days\|30-day\|thirty" internal/console/*.go internal/console/templates/ *.go docs/site/cli.md` (excluding tests and the unrelated mail, analytics and session hits). The user-facing ones and where each is handled: `trash.html:10, :35, :52` (this task), `app_settings.html:492` (this task), `apps.html:25` (this task), `appsettings.go:1058` browser delete flash (this task), `apicli.go:1295` `restorable_until` (this task), `view.go:492` Trash view (this task), `apps.go:88, :94, :120` usage and `apps.go:307` headless (this task), `docs/site/cli.md:130` (Task 11). The rest are code comments.

- [ ] **Step 1: Write the failing tests**

Append to `internal/console/deletion_test.go`:

```go
// Spec §9 "Deadline display": a temporary and a permanent app trashed
// together show 3 and 30 days, on the Trash page and in the trash API.
func TestTrashShowsEachAppsOwnDeadline(t *testing.T) {
	fx := newConsoleFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(24*time.Hour))
	token := cliToken(t, fx, "paul@keymail.dev", "code-deadlines")
	until := map[string]time.Time{}
	for _, app := range []string{"tmp-a", "kass"} {
		status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/"+app+"/delete", map[string]string{}, token)
		if status != http.StatusOK {
			t.Fatalf("delete %s = %d %v", app, status, out)
		}
		u, err := time.Parse(time.RFC3339, str(t, out, "restorable_until"))
		if err != nil {
			t.Fatal(err)
		}
		until[app] = u
	}
	tmp, kass := lifeOf(t, fx, "tmp-a"), lifeOf(t, fx, "kass")
	if want := time.Unix(tmp.DeletedAt, 0).Add(72 * time.Hour); !until["tmp-a"].Equal(want) {
		t.Errorf("tmp-a restorable_until = %v, want %v", until["tmp-a"], want)
	}
	if want := time.Unix(kass.DeletedAt, 0).Add(30 * 24 * time.Hour); !until["kass"].Equal(want) {
		t.Errorf("kass restorable_until = %v, want %v", until["kass"], want)
	}
	c, _ := signInAs(t, fx, "paul@keymail.dev", "code-deadlines-web")
	_, _, page := get(t, c, fx.u("/trash"))
	for app, u := range until {
		if !strings.Contains(page, u.UTC().Format("2006-01-02 15:04 UTC")) {
			t.Errorf("the Trash page does not show %s's deadline %v", app, u)
		}
	}
}
```

Also append to `internal/console/deletion_test.go`:

```go
// Astra plan round 3: the delete confirmation on Settings promises the window
// the app will actually get, before anything is deleted: 3 days for a
// temporary app, 30 for a permanent one. The number sits in its own element
// so the assertion survives any rewording of the sentence around it.
func TestDeleteConfirmationNamesEachAppsWindow(t *testing.T) {
	fx := newConsoleFixture(t)
	tempApp(t, fx, "tmp-a", time.Now().Add(24*time.Hour))
	c, _ := signInAs(t, fx, "paul@keymail.dev", "code-delete-window")
	for app, days := range map[string]string{"tmp-a": "3", "kass": "30"} {
		status, _, page := get(t, c, fx.u("/apps/"+app+"/settings/delete"))
		if status != http.StatusOK {
			t.Fatalf("%s delete settings = %d", app, status)
		}
		if want := `class="restore-days">` + days + ` days<`; !strings.Contains(page, want) {
			t.Errorf("%s: the delete confirmation does not promise %s days (want %q in the page)", app, days, want)
		}
	}
}
```

Replace `TestHeadlessTrashHappyPathWritesMarkerAndReturnsItsWindow` (apps_test.go:426) and add the display tests:

```go
func TestHeadlessTrashReturnsTheMarkersClock(t *testing.T) {
	store, _, pub := newHeadlessTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	deletedAt, err := headlessTrash(ctx, store, pub, "bab", "myapp", now)
	if err != nil {
		t.Fatalf("headlessTrash: %v", err)
	}
	if !deletedAt.Equal(now) {
		t.Fatalf("deletedAt = %v, want the marker's %v", deletedAt, now)
	}
	// A retry two days in re-reads the marker: the clock never restarts.
	again, err := headlessTrash(ctx, store, pub, "bab", "myapp", now.Add(48*time.Hour))
	if err != nil || !again.Equal(now) {
		t.Fatalf("retry = %v %v, want the first trash's clock %v", again, err, now)
	}
}

// Spec §5 "Direct mode" and §9: both dates from the marker, and a date
// already passed is said as such.
func TestHeadlessTrashLinesNameBothWindows(t *testing.T) {
	at := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	tmp, perm := "2026-08-07 12:00 UTC", "2026-09-03 12:00 UTC"
	for _, now := range []time.Time{at, at.Add(48 * time.Hour)} {
		out := strings.Join(headlessTrashLines("myapp", at, now), "\n")
		if !strings.Contains(out, tmp) || !strings.Contains(out, perm) || !strings.Contains(out, "carlos apps list") {
			t.Fatalf("at %v:\n%s\nwant both %s and %s, and carlos apps list", now, out, tmp, perm)
		}
	}
	out := strings.Join(headlessTrashLines("myapp", at, at.Add(4*24*time.Hour)), "\n")
	if strings.Contains(out, tmp) || !strings.Contains(out, perm) {
		t.Fatalf("after 3 days:\n%s\nwant the temporary date replaced by 'may be purged at any time'", out)
	}
}

func TestPrintTrashedSaysHowLong(t *testing.T) {
	buf := captureStdout(t)
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	printTrashed("tmp-a", now.Add(72*time.Hour).Format(time.RFC3339), now)
	if out := buf.String(); !strings.Contains(out, "in 3d") || !strings.Contains(out, "2026-09-29 12:00 UTC") || !strings.Contains(out, "carlos apps restore tmp-a") {
		t.Fatalf("printTrashed:\n%s", out)
	}
}

func TestRestoreHintNeverSendsATmpAppToCarlosAdd(t *testing.T) {
	if h := restoreHint("tmp-a"); strings.Contains(h, "carlos add") {
		t.Errorf("restoreHint(tmp-a) = %q: carlos add refuses every tmp- name", h)
	}
	if h := restoreHint("docs"); !strings.Contains(h, "carlos add") {
		t.Errorf("restoreHint(docs) = %q, want the carlos add advice kept for ordinary apps", h)
	}
	buf := captureStdout(t)
	printTrashed("tmp-a", "2026-09-29T12:00:00Z", time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC))
	if strings.Contains(buf.String(), "carlos add") {
		t.Errorf("delete of a temporary app points at carlos add:\n%s", buf.String())
	}
}

func TestInDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		72 * time.Hour: "in 3d", 71 * time.Hour: "in 2d", 5 * time.Hour: "in 5h",
		12 * time.Minute: "in 12m", 10 * time.Second: "in 1m", 0: "soon", -time.Hour: "soon",
	} {
		if got := inDuration(d); got != want {
			t.Errorf("inDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
```

`captureStdout(t)` (apimode_test.go:35) swaps the package's `stdout` (cli.go:45) for a buffer and restores it on cleanup.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTrashShowsEachAppsOwnDeadline|TestDeleteConfirmationNamesEachAppsWindow' -count=1`
Expected: FAIL: `tmp-a restorable_until = <30 days>, want <3 days>`, the Trash page lacks the 3-day date, and neither delete confirmation has a `restore-days` element.

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestHeadlessTrash|TestPrintTrashedSaysHowLong|TestInDuration|TestRestoreHintNeverSendsATmpAppToCarlosAdd' -count=1`
Expected: FAIL to compile: `undefined: headlessTrashLines`, `undefined: inDuration`, `printTrashed` has too many arguments.

- [ ] **Step 3: Implement**

`internal/console/store.go`, `TrashedApp` and `TrashedAppsIn` (lines 1509-1540):

```go
type TrashedApp struct {
	App        string
	DeletedAt  time.Time
	PurgeAfter int64 // Unix seconds; 0 = the ordinary 30 days (effectivePurgeAt)
}

func (s *Store) TrashedAppsIn(accountID int64) ([]TrashedApp, error) {
	rows, err := s.db.Query(`SELECT app, deleted_at, purge_after FROM apps WHERE account_id = ? AND deleted_at != 0 ORDER BY app`,
		accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrashedApp
	for rows.Next() {
		var t TrashedApp
		var deletedAt int64
		if err := rows.Scan(&t.App, &deletedAt, &t.PurgeAfter); err != nil {
			return nil, err
		}
		t.DeletedAt = time.Unix(deletedAt, 0).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}
```

`internal/console/view.go`, in `TrashedApps` (line 491), replace `v.PurgesAt = v.DeletedAt.Add(release.TrashCooloff)` with:

```go
		// One deadline, everywhere (temporary static sites spec §5): the
		// row's purge_after when the app was temporary at trash time, else
		// the marker's clock plus the 30-day cooloff.
		v.PurgesAt = effectivePurgeAt(v.DeletedAt.Unix(), row.PurgeAfter)
```

`internal/console/templates/trash.html`: the opening paragraph (lines 6-9) keeps its text, which is true for an ordinary app, and is followed by one new sentence for temporary ones, which carlos add refuses:

```html
<!-- COPY-REVIEW C10.17 -->
<p class="small">A temporary app (named tmp-...) needs no carlos add: its instance records are kept
  in the Trash, so hosts serve it again on their own once it is restored.</p>
```

Then the line 10-11 paragraph, the line 35 sentence, and the empty-state paragraph at 51-52 become:

```html
<!-- COPY-REVIEW C10.1 -->
<p class="small">Left alone, the platform destroys a trashed app on its own on the date in the last column:
  30 days after it was deleted, or 3 days for a temporary app. That is permanent. The objects go, and the
  name is free for anyone in this account to claim again.</p>
```

```html
<!-- COPY-REVIEW C10.2 -->
<p class="small">Deleting now does what the wait would do on its own, immediately and
  permanently: every object the app owns is destroyed and its name is freed. There is no undo
  and no copy anywhere. Type the app's name to confirm, then confirm with your passkey. A
  signed-in browser on its own is not enough. An app still marked as production cannot be
  permanently deleted, whatever you type. Turn its safety delay off first.</p>
```

```html
<!-- COPY-REVIEW C10.3 -->
<p>Nothing here. An app deleted with <code>carlos apps delete</code> waits in this Trash,
  restorable the whole time, until the platform destroys it: 30 days for most apps, 3 days for a
  temporary one.</p>
```

`internal/console/server.go`, template funcs, beside `trashCooloffDays` (line 73):

```go
	// temporaryCooloffDays is a temporary app's restore window, in days: the
	// delete confirmation shows it for an app with an expiry (temporary static
	// sites spec §5, "the delete confirmation in the browser").
	"temporaryCooloffDays": func() int { return int(release.TemporaryCooloff.Hours() / 24) },
```

`internal/console/templates/app_settings.html:488-493`, the delete paragraph becomes (`.ExpiresAt` is non-zero exactly when the app is temporary, set by `appPage` in Task 9):

```html
<!-- COPY-REVIEW C10.14 -->
<p class="small">Deleting puts {{.Detail.App}} in the account's
<a href="{{.Nav}}/trash">trash</a>: hosts stop serving it on their next pass
(custom domains included), and it is restorable for
<strong class="restore-days">{{if .ExpiresAt.IsZero}}{{trashCooloffDays}}{{else}}{{temporaryCooloffDays}}{{end}} days</strong>
before the platform destroys its releases for good.{{if not .ExpiresAt.IsZero}} It is a temporary app, so its
window is shorter than usual.{{end}}{{if .Detail.Production.On}} It is marked as production right now, which
blocks deletion — turn the safety delay off on the <a href="{{.Nav}}/apps/{{.AppName}}/releases">{{.DeploymentsCopy.History}}</a> tab first.{{end}}</p>
```

(The production clause is existing copy, kept byte for byte.)

`internal/console/templates/apps.html:24-25`, the account page's Trash link, which cannot know a single window for a mixed Trash:

```html
<!-- COPY-REVIEW C10.15 -->
{{if .TrashN}}<p class="small"><a href="{{.Nav}}/trash">Trash ({{.TrashN}})</a>: deleted apps you can still
  restore, each until the date shown there.</p>{{end}}
```

`handleAPITrashApp` (apicli.go), after `TrashAppRow` succeeds (line 1285), compute the deadline from the row and use it in the response:

```go
	// One deadline, everywhere (spec §5). If the row cannot be read back,
	// promise the SHORTER window: under-promising a restore deadline is
	// harmless, over-promising is the one outcome a deletion must not produce.
	until := deletedAt.Add(release.TemporaryCooloff)
	if life, lerr := s.store.AppLife(acct.ID, app); lerr == nil && life != nil {
		until = effectivePurgeAt(life.DeletedAt, life.PurgeAfter)
	} else if lerr != nil {
		log.Printf("console: api trash %s/%s: read back the deadline: %v", acct.Sqid, app, lerr)
	}
```

and the response's `"restorable_until"` becomes `until.UTC().Format(time.RFC3339)`.

`handleAppDelete` (appsettings.go:1052-1054): the same `until` computation after `TrashAppRow`, and the flash becomes:

```go
	s.setFlash(w, "ok", "Moved "+app+" to the trash. You can restore it there until "+
		until.UTC().Format("2006-01-02 15:04 UTC")+". Hosts stop serving it on their next pass.") // COPY-REVIEW C10.4
```

Create `temporary.go` (package main) with the relative-time helper the CLI shares and delete's restore hint (Task 11 adds to this file):

```go
// temporary.go: the CLI side of temporary apps (temporary static sites spec
// §7) and the one relative-time format every lifecycle line prints.
package main

import (
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// restoreHint is what `carlos apps delete` says about getting the app back.
// carlos add refuses every tmp- name (appRail, cli.go), kept ones included,
// so a tmp- app is told what actually happens: its instance records are kept
// through the trash, and hosts mint its routes again once it is restored
// (internal/provision/reconcile.go:903).
func restoreHint(app string) string {
	if release.IsTemporaryName(app) {
		return "restoring brings back its releases and channels, and hosts bring its routes back from its instance records" // COPY-REVIEW C10.16
	}
	return "restoring brings back its releases and channels, but no routes. carlos add <host> serves it again" // COPY-REVIEW C10.7
}

// inDuration says how far away d is, in the largest whole unit: "in 3d",
// "in 5h", "in 12m". Floors, so it never promises more time than there is.
// Anything already due is "soon".
func inDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return "soon" // COPY-REVIEW C10.5
	case d >= 24*time.Hour:
		return fmt.Sprintf("in %dd", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("in %dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("in %dm", max(int(d/time.Minute), 1))
	}
}
```

`apps.go`:

`headlessTrash`'s last line (line 293) returns the marker's clock:

```go
	return tomb.DeletedAt, nil
```

(and its doc comment's last bullet now says it returns the marker's own `DeletedAt`, so a retry never restarts the clock).

`printTrashed` (line 302) and the headless lines:

```go
// printTrashed is the signed-in delete's output: the console's own deadline
// (effectivePurgeAt), how far off it is, and the restore command.
func printTrashed(app, restorableUntil string, now time.Time) {
	when, rel := restorableUntil, ""
	if t, err := time.Parse(time.RFC3339, restorableUntil); err == nil {
		when, rel = t.UTC().Format("2006-01-02 15:04 UTC"), inDuration(t.Sub(now))
	}
	fmt.Fprintf(stdout, "%s %s. It is purged %s, at %s. Until then, carlos apps restore %s brings it back.\n", // COPY-REVIEW C10.6
		colorFor(stdout).ok("trashed"), app, rel, when, app)
	mutedf(stdout, "%s", restoreHint(app))
}

// headlessTrashLines is direct mode's delete output (spec §5, astra 7.4 and
// 8.2). There is no console row here, so it cannot know whether the app is
// temporary, and the tmp- prefix does not say (a kept app keeps it). It names
// both windows from the marker's own clock, and a date already passed as
// "may be purged at any time".
func headlessTrashLines(app string, deletedAt, now time.Time) []string {
	when := func(t time.Time) string {
		if !t.After(now) {
			return "may be purged at any time" // COPY-REVIEW C10.8
		}
		return "is purged at " + t.UTC().Format("2006-01-02 15:04 UTC") // COPY-REVIEW C10.9
	}
	return []string{
		fmt.Sprintf("%s has been in the Trash since %s.", app, deletedAt.UTC().Format("2006-01-02 15:04 UTC")), // COPY-REVIEW C10.10
		fmt.Sprintf("If it is a temporary app it %s. If not, it %s.", // COPY-REVIEW C10.11
			when(deletedAt.Add(release.TemporaryCooloff)), when(deletedAt.Add(release.TrashCooloff))),
		"carlos apps list against the console shows which.", // COPY-REVIEW C10.12
	}
}
```

`runAppsDelete`: the signed-in branch calls `printTrashed(app, res.RestorableUntil, time.Now())`; the headless branch (lines 238-242) becomes:

```go
	deletedAt, err := headlessTrash(context.Background(), store, pub, acctID, app, time.Now())
	if err != nil {
		log.Fatalf("apps delete: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("trashed"), app)
	for _, line := range headlessTrashLines(app, deletedAt, time.Now()) {
		fmt.Fprintln(stdout, line)
	}
	mutedf(stdout, "%s", restoreHint(app))
```

`runAppsRestore`'s headless branch (apps.go:384-385) keeps its line for every other app and says the true thing for a `tmp-` one, placed after the `restored` line and before the existing `mutedf`:

```go
	if release.IsTemporaryName(app) {
		mutedf(stdout, "%s is restored with its releases and channels intact. Its instance records were kept, "+
			"so hosts bring its routes back on their next pass", app) // COPY-REVIEW C10.18
		return
	}
```

The signed-in branch prints the console's own note, which Task 7 already makes right.

`appsUsage`'s `delete` and `restore` paragraphs (apps.go:88, :94) say "restorable for 30 days" and "within the 30-day window", and its last paragraph (apps.go:120) says "Headless deployments wait out the 30 days". Change the first two to "restorable for 30 days, or 3 for a temporary app" and the third to "Headless deployments wait out the window: 30 days, or 3 for a temporary app" (`COPY-REVIEW C10.13`; the usage text is a const, so the marker is a plan annotation only).

The `restore` paragraph (apps.go:94-97) also tells every app to run `carlos add <host>` afterwards, which Task 3 refuses for every `tmp-` name, kept ones included. Append to that paragraph, after "to serve it again.", this sentence (also `COPY-REVIEW C10.13`):

```text
                  A tmp- app needs none of that: its instance records
                  are kept in the Trash, so hosts bring its routes back
                  on their next pass.
```

Regression, added to Step 1's test file (`apps_test.go`):

```go
func TestAppsUsageNeverSendsATmpAppToCarlosAdd(t *testing.T) {
	i := strings.Index(appsUsage, "restore [flags] <app>")
	if i < 0 {
		t.Fatal("appsUsage has no restore paragraph")
	}
	para := appsUsage[i:]
	if j := strings.Index(para, "\n\n"); j >= 0 {
		para = para[:j]
	}
	if !strings.Contains(para, "tmp- app needs none of that") {
		t.Errorf("restore usage does not tell a tmp- app its routes come back on their own:\n%s", para)
	}
}
```

Add `TestAppsUsageNeverSendsATmpAppToCarlosAdd` to Step 4's `-run` pattern for package `.`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/console/ -run 'TestTrashShowsEachAppsOwnDeadline|TestDeleteConfirmationNamesEachAppsWindow|TestTrashPage|TestAPITrash|TestDeleteNow|TestAppDelete|TestAppSettings' -count=1`
Expected: PASS.

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestHeadlessTrash|TestPrintTrashedSaysHowLong|TestInDuration|TestRestoreHintNeverSendsATmpAppToCarlosAdd|TestAppsUsageNeverSendsATmpAppToCarlosAdd|TestAPISessionTrashApp' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
gofmt -l . 
git add internal/console/store.go internal/console/view.go internal/console/server.go internal/console/templates/trash.html internal/console/templates/app_settings.html internal/console/templates/apps.html internal/console/apicli.go internal/console/appsettings.go internal/console/deletion_test.go apps.go apps_test.go temporary.go
git commit -m "console, cli: one purge deadline everywhere; direct mode names both windows

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---
### Task 11: The CLI: `carlos deploy --temporary`, `carlos apps ttl|keep|list`, and the docs

**Files:**
- Modify: `temporary.go` (package main, created in Task 10)
- Modify: `apimode.go` (after `restoreApp`, line 1622)
- Modify: `deploy.go:37-66` (flags, usage), `:84-93` (create before app resolution), `:121` (expiry line for an existing temporary app), imports
- Modify: `apps.go:36-106` (`appsUsage`), `:109-128` (`RunApps`)
- Modify: `docs/site/cli.md:112-160` (`### carlos apps`), `:211-245` (`### carlos deploy`)
- Test: `temporary_test.go` (new, package main)

**Interfaces:**
- Consumes: `inDuration` (Task 10); `release.IsTemporaryName`, `release.TemporaryAppPrefix`, `release.ValidApp` (Task 1); the four console doors and their wire shapes (Tasks 5, 9); `apiSession.postJSON`, `getJSON`, `apiPath`, `apiErrorFromBody`, `resolveMode`, `resolvedAccount`, `printUsing`, `appFlag`, `consoleOption`, `flagUsage`, `flagWasSet`, `mutedf`, `colorFor`, `stdout`; test helper `newTestSession` (apimode_test.go:209).
- Produces:
  - `const ttlFloor = time.Hour`, `const ttlCeiling = 30 * 24 * time.Hour`, `const ttlDefault = 7 * 24 * time.Hour`, `const temporaryNameAttempts = 5`
  - `func parseTTL(s string) (time.Duration, error)`
  - `func temporaryAppName(app string, random func() string) (string, error)`, `func randomTemporaryLabel() string`
  - `func temporaryDeployFlags(temporary, ttlSet bool, ttlRaw, host string, kindSet bool, kind string, nargs int) (bool, time.Duration, error)` (`ttlSet` is `flagWasSet(fs, "ttl")`, flags.go:98)
  - `func createTemporary(ctx context.Context, sess *apiSession, acct apiAcct, appFlag string, ttl time.Duration, random func() string) (apiCreateTemporaryResult, error)`
  - `func printTemporaryExpiry(ctx context.Context, sess *apiSession, acct apiAcct, app string)`
  - `func appLifeLine(l apiAppLife, now time.Time) string`
  - `func requireSignedInApps(verb, consoleFlag string) *apiSession`
  - `func runAppsTTL(args []string)`, `func runAppsKeep(args []string)`, `func runAppsList(args []string)`
  - apimode.go: `type apiCreateTemporaryResult struct { Account, App, URL string; ExpiresAt time.Time }`, `type apiAppLife struct { App string; DeletedAt, ExpiresAt, PurgeAfter *time.Time }`, `var errTemporaryUnavailable, errTemporaryNameTaken, errTemporaryNotConfirmed, errListUnavailable error`, `func (s *apiSession) createTemporaryApp(ctx context.Context, a apiAcct, app string, ttl time.Duration) (apiCreateTemporaryResult, error)`, `func (s *apiSession) appTTL(ctx context.Context, a apiAcct, app string, ttl time.Duration) (time.Time, error)`, `func (s *apiSession) appKeep(ctx context.Context, a apiAcct, app string) error`, `func (s *apiSession) appList(ctx context.Context, a apiAcct) ([]apiAppLife, error)`

- [ ] **Step 1: Write the failing tests**

```go
// temporary_test.go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Review Focus 1.
func TestParseTTL(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"3d": 72 * time.Hour, "3D": 72 * time.Hour, " 30d ": 30 * 24 * time.Hour,
		"1h": time.Hour, "90m": 90 * time.Minute, "72h30m": 72*time.Hour + 30*time.Minute,
	} {
		if got, err := parseTTL(in); err != nil || got != want {
			t.Errorf("parseTTL(%q) = %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "d", "1.5d", "-1d", "31d", "59m", "0", "7", "9999999999999d", "3 days"} {
		if _, err := parseTTL(in); err == nil {
			t.Errorf("parseTTL(%q) accepted", in)
		}
	}
}

// Review Focus 2.
func TestTemporaryAppName(t *testing.T) {
	gen := func() string { return "a1b2c3" }
	for in, want := range map[string]string{
		"": "tmp-a1b2c3", "acme-docs": "tmp-acme-docs", "tmp-acme": "tmp-acme", " TMP-Acme ": "tmp-acme",
	} {
		if got, err := temporaryAppName(in, gen); err != nil || got != want {
			t.Errorf("temporaryAppName(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{strings.Repeat("a", 29), "acme_docs", "acme-", "tmp-", "tmp-abc-"} {
		if got, err := temporaryAppName(in, gen); err == nil {
			t.Errorf("temporaryAppName(%q) = %q, want a refusal", in, got)
		}
	}
	for i := 0; i < 50; i++ {
		label := randomTemporaryLabel()
		if len(label) != 6 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			t.Fatalf("randomTemporaryLabel() = %q, want 6 lowercase letters and digits", label)
		}
	}
}

// Spec §9 "CLI": --ttl implies --temporary; local refusals.
func TestTemporaryDeployFlags(t *testing.T) {
	if temp, ttl, err := temporaryDeployFlags(false, true, "3d", "", false, "binary", 1); err != nil || !temp || ttl != 72*time.Hour {
		t.Errorf("--ttl 3d alone = %v %v %v, want temporary for 3d", temp, ttl, err)
	}
	if temp, ttl, err := temporaryDeployFlags(true, false, "", "", false, "binary", 1); err != nil || !temp || ttl != ttlDefault {
		t.Errorf("--temporary alone = %v %v %v, want 7d", temp, ttl, err)
	}
	if temp, _, err := temporaryDeployFlags(false, false, "", "www.example.com", true, "binary", 1); err != nil || temp {
		t.Errorf("an ordinary deploy = %v %v, want untouched", temp, err)
	}
	// Astra plan R1 finding 5: --ttl given is --ttl given, whatever its value.
	// An empty or blank value is an invalid TTL, never an ordinary deploy.
	for _, raw := range []string{"", "   ", "\t"} {
		if temp, _, err := temporaryDeployFlags(false, true, raw, "", false, "binary", 1); err == nil || temp {
			t.Errorf("--ttl %q = %v %v, want a refusal", raw, temp, err)
		}
	}
	for name, c := range map[string]struct {
		host    string
		kindSet bool
		kind    string
		nargs   int
	}{
		"--host":        {"www.example.com", false, "binary", 1},
		"--kind binary": {"", true, "binary", 1},
		"no site dir":   {"", false, "binary", 0},
	} {
		if _, _, err := temporaryDeployFlags(true, false, "", c.host, c.kindSet, c.kind, c.nargs); err == nil {
			t.Errorf("--temporary with %s was accepted", name)
		}
	}
}

// TestDeployRefusesABlankTTL drives the real entry point: flag parsing, the
// flagWasSet presence check and the refusal, before any session is resolved
// or anything is created. The binary runs with carlosTestEnv (no login) in a
// scratch dir, so reaching the ordinary deploy path would fail differently
// (no console) and not name --ttl.
func TestDeployRefusesABlankTTL(t *testing.T) {
	bin := buildCarlos(t)
	for _, args := range [][]string{
		{"deploy", "--ttl", "", "./site"},
		{"deploy", "--ttl=", "./site"},
		{"deploy", "--ttl", "   ", "./site"},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("carlos %q: want a non-zero exit, got 0\n%s", args, out)
		}
		if !strings.Contains(string(out), "--ttl") {
			t.Fatalf("carlos %q: the refusal does not name --ttl:\n%s", args, out)
		}
	}
}

// fakeTemporaryConsole answers /new-temporary with the statuses given, in
// order, and counts every request it sees.
func fakeTemporaryConsole(t *testing.T, statuses ...int) (*apiSession, *atomic.Int32, *[]string) {
	t.Helper()
	var n atomic.Int32
	var mu sync.Mutex
	var names []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		var in struct {
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		names = append(names, in.Name)
		mu.Unlock()
		st := statuses[min(i, len(statuses)-1)]
		switch st {
		case http.StatusOK:
			json.NewEncoder(w).Encode(map[string]string{"account": "bab", "app": in.Name, "expires_at": "2026-10-03T12:00:00Z"})
		case http.StatusConflict:
			w.WriteHeader(st)
			json.NewEncoder(w).Encode(map[string]string{"error": "that name is taken", "code": "name_taken"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL), &n, &names
}

// Spec §9 "CLI": generated name shape and retry.
func TestCreateTemporaryRetriesGeneratedNames(t *testing.T) {
	labels := []string{"aaaaaa", "bbbbbb", "cccccc"}
	i := 0
	gen := func() string { l := labels[i]; i++; return l }
	sess, n, names := fakeTemporaryConsole(t, http.StatusConflict, http.StatusConflict, http.StatusOK)
	res, err := createTemporary(context.Background(), sess, apiAcct{Seg: "bab"}, "", ttlDefault, gen)
	if err != nil || res.App != "tmp-cccccc" || n.Load() != 3 {
		t.Fatalf("createTemporary = %+v %v after %d requests (%v), want tmp-cccccc on the third", res, err, n.Load(), *names)
	}
	// A name the caller chose is never retried under another name.
	sess, n, _ = fakeTemporaryConsole(t, http.StatusConflict)
	if _, err := createTemporary(context.Background(), sess, apiAcct{Seg: "bab"}, "acme-docs", ttlDefault, gen); !errors.Is(err, errTemporaryNameTaken) || n.Load() != 1 {
		t.Fatalf("taken --app = %v after %d requests, want errTemporaryNameTaken after 1", err, n.Load())
	}
	// Generated names give up after temporaryNameAttempts.
	sess, n, _ = fakeTemporaryConsole(t, http.StatusConflict)
	if _, err := createTemporary(context.Background(), sess, apiAcct{Seg: "bab"}, "", ttlDefault, func() string { return "zzzzzz" }); err == nil || n.Load() != temporaryNameAttempts {
		t.Fatalf("all taken = %v after %d requests, want an error after %d", err, n.Load(), temporaryNameAttempts)
	}
}

// Spec §9: the CLI against a console without the route creates nothing.
func TestCreateTemporaryAgainstAConsoleWithoutTheRoute(t *testing.T) {
	sess, n, _ := fakeTemporaryConsole(t, http.StatusNotFound)
	_, err := createTemporary(context.Background(), sess, apiAcct{Seg: "bab"}, "", ttlDefault, func() string { return "aaaaaa" })
	if !errors.Is(err, errTemporaryUnavailable) || n.Load() != 1 {
		t.Fatalf("older console = %v after %d requests, want errTemporaryUnavailable after exactly 1", err, n.Load())
	}
}

// Spec §3: the CLI checks the response carries a non-zero expires_at before
// it ships.
func TestCreateTemporaryRequiresTheExpiryEcho(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"account": "bab", "app": "tmp-docs"})
	}))
	defer ts.Close()
	_, err := newTestSession(ts.URL).createTemporaryApp(context.Background(), apiAcct{Seg: "bab"}, "tmp-docs", ttlDefault)
	if !errors.Is(err, errTemporaryNotConfirmed) || !strings.Contains(err.Error(), "carlos apps delete tmp-docs") {
		t.Fatalf("no expires_at = %v, want errTemporaryNotConfirmed naming the cleanup", err)
	}
}

func TestAPISessionLifecycleDoors(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/ttl"):
			var in struct {
				TTLSeconds int64 `json:"ttl_seconds"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			if in.TTLSeconds != 5*86400 {
				t.Errorf("ttl_seconds = %d, want %d", in.TTLSeconds, 5*86400)
			}
			json.NewEncoder(w).Encode(map[string]string{"app": "tmp-a", "expires_at": "2026-10-01T12:00:00Z"})
		case strings.HasSuffix(r.URL.Path, "/keep"):
			json.NewEncoder(w).Encode(map[string]any{"app": "tmp-a", "expires_at": nil})
		default:
			w.Write([]byte(`[{"app":"tmp-a","deleted_at":null,"expires_at":"2026-10-01T12:00:00Z","purge_after":null},` +
				`{"app":"kass","deleted_at":"2026-09-26T12:00:00Z","expires_at":null,"purge_after":"2026-10-26T12:00:00Z"}]`))
		}
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	ctx, acct := context.Background(), apiAcct{Seg: "bab"}
	if exp, err := s.appTTL(ctx, acct, "tmp-a", 5*24*time.Hour); err != nil || exp.Format(time.RFC3339) != "2026-10-01T12:00:00Z" {
		t.Fatalf("appTTL = %v %v", exp, err)
	}
	if err := s.appKeep(ctx, acct, "tmp-a"); err != nil {
		t.Fatalf("appKeep = %v", err)
	}
	lives, err := s.appList(ctx, acct)
	if err != nil || len(lives) != 2 || lives[0].ExpiresAt == nil || lives[1].DeletedAt == nil || lives[1].PurgeAfter == nil {
		t.Fatalf("appList = %+v %v", lives, err)
	}
	want := []string{"POST /api/cli/apps/bab/tmp-a/ttl", "POST /api/cli/apps/bab/tmp-a/keep", "GET /api/cli/apps/bab/list"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %v, want %v", got, want)
	}
}

func TestAppLifeLine(t *testing.T) {
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	if line := appLifeLine(apiAppLife{App: "tmp-a", ExpiresAt: at(72 * time.Hour)}, now); !strings.Contains(line, "live") || !strings.Contains(line, "expires in 3d") {
		t.Errorf("live temporary = %q", line)
	}
	if line := appLifeLine(apiAppLife{App: "tmp-b", ExpiresAt: at(-time.Hour), DeletedAt: at(-time.Hour), PurgeAfter: at(49 * time.Hour)}, now); !strings.Contains(line, "trashed") || !strings.Contains(line, "purged in 2d") {
		t.Errorf("trashed temporary = %q", line)
	}
	if line := appLifeLine(apiAppLife{App: "kass"}, now); strings.Contains(line, "expires") || strings.Contains(line, "purged") {
		t.Errorf("live permanent = %q, want no time", line)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestParseTTL|TestTemporaryAppName|TestTemporaryDeployFlags|TestDeployRefusesABlankTTL|TestCreateTemporary|TestAPISessionLifecycleDoors|TestAppLifeLine' -count=1`
Expected: FAIL to compile: `undefined: parseTTL`, `undefined: temporaryAppName`, `undefined: createTemporary`, `s.appTTL undefined`.

- [ ] **Step 3: Implement**

Append to `temporary.go` (its imports become `context`, `crypto/rand`, `errors`, `flag`, `fmt`, `log`, `strconv`, `strings`, `time`, and `internal/release`):

```go
// The bounds match the console's (temporary static sites spec ruling 3).
// Checked here too so a typo costs no create budget.
const (
	ttlFloor   = time.Hour
	ttlCeiling = 30 * 24 * time.Hour
	ttlDefault = 7 * 24 * time.Hour
	// temporaryNameAttempts bounds retries of a GENERATED name on "taken".
	temporaryNameAttempts = 5
)

var errTTL = errors.New("a temporary app lives from 1h to 30d. Give a whole number of days like 3d, or a duration like 36h or 90m") // COPY-REVIEW C11.1

// parseTTL reads --ttl and `carlos apps ttl`'s argument: Go durations plus
// whole days ("3d"). Days are bounded before they are multiplied, so no
// input overflows.
func parseTTL(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	var d time.Duration
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 0 || days > int(ttlCeiling/(24*time.Hour)) {
			return 0, errTTL
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, errTTL
		}
	}
	if d < ttlFloor || d > ttlCeiling {
		return 0, errTTL
	}
	return d, nil
}

const temporaryLabelAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// randomTemporaryLabel is six random lowercase letters and digits (spec §7).
func randomTemporaryLabel() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("deploy: no randomness for a temporary app name: %v", err)
	}
	for i := range b {
		b[i] = temporaryLabelAlphabet[int(b[i])%len(temporaryLabelAlphabet)]
	}
	return string(b)
}

// temporaryAppName is spec §7's naming: no --app gives tmp- plus a random
// label; --app acme-docs gives tmp-acme-docs; an --app already starting tmp-
// is used as given. The result must be a valid app name and a DNS label (it
// becomes the first label of the platform host), so a trailing hyphen or a
// name past 32 characters is refused here, before any request.
func temporaryAppName(app string, random func() string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(app))
	switch {
	case name == "":
		name = release.TemporaryAppPrefix + random()
	case !release.IsTemporaryName(name):
		name = release.TemporaryAppPrefix + name
	}
	if name == release.TemporaryAppPrefix || !release.ValidApp(name) || strings.HasSuffix(name, "-") {
		return "", fmt.Errorf("%q cannot name a temporary app: it would be %s, and a temporary app's name is tmp- followed by "+
			"lowercase letters, digits and dashes, 32 characters in all, ending in a letter or digit", app, name) // COPY-REVIEW C11.2
	}
	return name, nil
}

// temporaryDeployFlags applies spec §7's rules to deploy's flags: --ttl alone
// implies --temporary, and --host, --kind binary and a missing site
// directory are refused locally, before anything is created.
//
// ttlSet is whether --ttl was GIVEN (flagWasSet), not whether its value is
// blank: `--ttl ""` is a TTL the caller asked for and got wrong, and must be
// refused, never read as "no --ttl" and turned into an ordinary deploy.
func temporaryDeployFlags(temporary, ttlSet bool, ttlRaw, host string, kindSet bool, kind string, nargs int) (bool, time.Duration, error) {
	if ttlSet {
		temporary = true
	}
	if !temporary {
		return false, 0, nil
	}
	ttl := ttlDefault
	if ttlSet {
		d, err := parseTTL(ttlRaw)
		if err != nil {
			return false, 0, fmt.Errorf("--ttl %q: %w", ttlRaw, err)
		}
		ttl = d
	}
	switch {
	case host != "":
		return false, 0, errors.New("--temporary cannot be used with --host. A temporary app is served only at its own platform address") // COPY-REVIEW C11.3
	case kindSet && kind != "static":
		return false, 0, errors.New("--temporary deploys a static site, so it cannot be used with --kind binary") // COPY-REVIEW C11.4
	case nargs == 0:
		return false, 0, errors.New("--temporary needs the site directory to deploy, for example: carlos deploy --temporary ./dist") // COPY-REVIEW C11.5
	}
	return true, ttl, nil
}

// createTemporary creates the app through /new-temporary, retrying a
// GENERATED name that is taken. A name the caller chose is tried once.
func createTemporary(ctx context.Context, sess *apiSession, acct apiAcct, appFlag string, ttl time.Duration, random func() string) (apiCreateTemporaryResult, error) {
	attempts := 1
	if strings.TrimSpace(appFlag) == "" {
		attempts = temporaryNameAttempts
	}
	var last error
	for i := 0; i < attempts; i++ {
		name, err := temporaryAppName(appFlag, random)
		if err != nil {
			return apiCreateTemporaryResult{}, err
		}
		res, err := sess.createTemporaryApp(ctx, acct, name, ttl)
		if errors.Is(err, errTemporaryNameTaken) && attempts > 1 {
			last = err
			continue
		}
		return res, err
	}
	return apiCreateTemporaryResult{}, fmt.Errorf("%d generated names in a row were taken. Try again, or name the app with --app: %w", attempts, last) // COPY-REVIEW C11.6
}

// printTemporaryExpiry is spec §7's "carlos deploy to an existing temporary
// app: expiry unchanged, printed". Best effort: a console without /list says
// nothing rather than something it cannot back up.
func printTemporaryExpiry(ctx context.Context, sess *apiSession, acct apiAcct, app string) {
	lives, err := sess.appList(ctx, acct)
	if err != nil {
		return
	}
	for _, l := range lives {
		if l.App == app && l.ExpiresAt != nil && l.DeletedAt == nil {
			mutedf(stdout, "%s is temporary. It moves to the Trash %s, at %s. This deploy does not change that", // COPY-REVIEW C11.7
				app, inDuration(time.Until(*l.ExpiresAt)), l.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"))
		}
	}
}

// appLifeLine is one line of `carlos apps list` (spec §7): name, live or
// trashed, and "expires in 3d", "purged in 2d" or nothing.
func appLifeLine(l apiAppLife, now time.Time) string {
	state, note := "live", "" // COPY-REVIEW C11.8
	switch {
	case l.DeletedAt != nil:
		state = "trashed" // COPY-REVIEW C11.8
		if l.PurgeAfter != nil {
			note = "purged " + inDuration(l.PurgeAfter.Sub(now)) // COPY-REVIEW C11.8
		}
	case l.ExpiresAt != nil:
		note = "expires " + inDuration(l.ExpiresAt.Sub(now)) // COPY-REVIEW C11.8
	}
	return strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %s", l.App, state, note), " ")
}

// requireSignedInApps refuses direct mode by name for the apps verbs that
// only the console can answer.
func requireSignedInApps(verb, consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatalf("carlos apps %s works through a console, and this shell is in direct bucket mode "+
			"(CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). Temporary apps are recorded by the console, "+
			"which direct mode never reads. Unset the store variables and run: carlos auth login --console <url>", verb) // COPY-REVIEW C11.9
	}
	return sess
}

// appsLifecycleFlags is the flag set the three verbs share. Not accountFlags:
// that also registers --registry for direct mode, which these never use.
func appsLifecycleFlags(name string) (fs *flag.FlagSet, app, acctRaw, acctIDRaw, consoleFlag *string) {
	fs = flag.NewFlagSet(name, flag.ExitOnError)
	app = appFlag(fs, "app name")
	acctRaw = fs.String("account", "", "account (sqid or name) the app is in (default: your only account, or the configured/chosen one)")
	acctIDRaw = fs.String("account-id", "", "account sqid, matched as a sqid only; supersedes --account")
	consoleFlag = consoleOption(fs, "console to use (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	return fs, app, acctRaw, acctIDRaw, consoleFlag
}

func runAppsTTL(args []string) {
	fs, app, acctRaw, acctIDRaw, consoleFlag := appsLifecycleFlags("apps ttl")
	fs.Parse(args)
	if strings.TrimSpace(*app) == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos apps ttl --app <name> <1h to 30d, e.g. 5d> [--account <sqid|name>] [--console <origin>]") // COPY-REVIEW C11.10
	}
	ttl, err := parseTTL(fs.Arg(0))
	if err != nil {
		log.Fatalf("apps ttl: %v", err)
	}
	sess := requireSignedInApps("ttl", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	exp, err := sess.appTTL(context.Background(), acct, *app, ttl)
	if err != nil {
		log.Fatalf("apps ttl: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s moves to the Trash %s, at %s\n", colorFor(stdout).ok("expiry set"), // COPY-REVIEW C11.11
		*app, inDuration(time.Until(exp)), exp.UTC().Format("2006-01-02 15:04 UTC"))
}

func runAppsKeep(args []string) {
	fs, app, acctRaw, acctIDRaw, consoleFlag := appsLifecycleFlags("apps keep")
	fs.Parse(args)
	if strings.TrimSpace(*app) == "" || fs.NArg() != 0 {
		log.Fatal("usage: carlos apps keep --app <name> [--account <sqid|name>] [--console <origin>]") // COPY-REVIEW C11.12
	}
	sess := requireSignedInApps("keep", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := sess.appKeep(context.Background(), acct, *app); err != nil {
		log.Fatalf("apps keep: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s is permanent now. It keeps its name\n", colorFor(stdout).ok("kept"), *app) // COPY-REVIEW C11.13
}

func runAppsList(args []string) {
	fs, _, acctRaw, acctIDRaw, consoleFlag := appsLifecycleFlags("apps list")
	fs.Parse(args)
	if fs.NArg() != 0 {
		log.Fatal("usage: carlos apps list [--account <sqid|name>] [--console <origin>]") // COPY-REVIEW C11.14
	}
	sess := requireSignedInApps("list", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	lives, err := sess.appList(context.Background(), acct)
	if err != nil {
		log.Fatalf("apps list: %v", err)
	}
	if len(lives) == 0 {
		mutedf(stdout, "no apps in this account") // COPY-REVIEW C11.15
		return
	}
	now := time.Now()
	for _, l := range lives {
		fmt.Fprintln(stdout, appLifeLine(l, now))
	}
}
```

Append to `apimode.go` after `restoreApp` (line 1622):

```go
// ---- temporary apps (temporary static sites spec §3, §7) --------------------

// apiCreateTemporaryResult is handleAPICreateTemporaryApp's success shape,
// with expires_at parsed. It is only returned once the expiry is confirmed.
type apiCreateTemporaryResult struct {
	Account   string
	App       string
	URL       string
	ExpiresAt time.Time
}

// apiAppLife is one row of GET /api/cli/apps/{account}/list.
type apiAppLife struct {
	App        string     `json:"app"`
	DeletedAt  *time.Time `json:"deleted_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	PurgeAfter *time.Time `json:"purge_after"`
}

var (
	errTemporaryUnavailable  = errors.New("this console does not offer temporary apps, or the account was not found (it answered 404). Nothing was created") // COPY-REVIEW C11.16
	errTemporaryNameTaken    = errors.New("that name is taken") // COPY-REVIEW C11.17
	errTemporaryNotConfirmed = errors.New("the console did not confirm an expiry")
	errListUnavailable       = errors.New("this console does not offer carlos apps list yet (it answered 404). The console needs upgrading first") // COPY-REVIEW C11.18
)

// createTemporaryApp is POST /new-temporary. A 404 is an older console (or a
// switched-off one, or a wrong account) and nothing was created: the caller
// stops there (spec §3, astra 2.7). A 409 with code name_taken is
// errTemporaryNameTaken, which a generated name retries. A 200 without a
// usable expires_at is a console that did not make the app temporary, and
// the caller must not ship.
func (s *apiSession) createTemporaryApp(ctx context.Context, a apiAcct, app string, ttl time.Duration) (apiCreateTemporaryResult, error) {
	in := struct {
		Name       string `json:"name"`
		TTLSeconds int64  `json:"ttl_seconds"`
	}{app, int64(ttl / time.Second)}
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
			return apiCreateTemporaryResult{}, fmt.Errorf("%w: %s", errTemporaryNameTaken, app)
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
	if res.App == "" {
		res.App = app
	}
	exp, perr := time.Parse(time.RFC3339, res.ExpiresAt)
	if perr != nil || exp.Unix() <= 0 {
		return apiCreateTemporaryResult{App: res.App}, fmt.Errorf("the console created %s but did not confirm it is temporary, so nothing was shipped. "+
			"If you do not want it, delete it with: carlos apps delete %s (%w)", res.App, res.App, errTemporaryNotConfirmed) // COPY-REVIEW C11.19
	}
	return apiCreateTemporaryResult{Account: res.Account, App: res.App, URL: res.URL, ExpiresAt: exp}, nil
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
```

`apps.go`, `RunApps` (lines 115-126) gains three cases:

```go
	case "ttl":
		runAppsTTL(args[1:])
	case "keep":
		runAppsKeep(args[1:])
	case "list":
		runAppsList(args[1:])
```

and `appsUsage` becomes `usage: carlos apps <create|place|build-probe|delete|restore|ttl|keep|list> [flags] <app>` with these paragraphs added after `restore` (`COPY-REVIEW C11.20`):

```
  ttl --app <name> <1h to 30d>   move a temporary app's expiry to that long
                  from now, e.g. 5d or 36h. Temporary apps only.

  keep --app <name>   make a temporary app permanent. It keeps its tmp- name,
                  and everything a temporary app cannot do (custom domains,
                  binaries, storage, email) opens up.

  list            every app in the account, the Trash included: live or
                  trashed, and when it expires or is purged.
```

`deploy.go`:

Add `"github.com/carlosframework/platform/internal/release"` to the imports. After `notes := ...` (line 58):

```go
	temporary := fs.Bool("temporary", false, "create a new temporary app for this static site: named tmp-..., it moves to the Trash after --ttl and is purged 3 days later") // COPY-REVIEW C11.21
	ttlFlag := fs.String("ttl", "", "how long a temporary app lives, 1h to 30d (default 7d); implies --temporary") // COPY-REVIEW C11.22
```

The usage string (lines 61-64) gains `[--temporary] [--ttl 7d]` after `[--notes <text>]` (`COPY-REVIEW C11.23`). Directly after it:

```go
	temp, ttl, terr := temporaryDeployFlags(*temporary, flagWasSet(fs, "ttl"), *ttlFlag, *hostFlag, flagWasSet(fs, "kind"), *kind, fs.NArg())
	if terr != nil {
		log.Fatalf("deploy: %v", terr)
	}
	if temp {
		*kind = "static"
	}
```

After `ctx := context.Background()` (line 86), before `newly`:

```go
	// A temporary app is created here, through /new-temporary, before
	// anything ships (spec §3, §7). An older console answers 404 and nothing
	// is created; a console that does not echo an expiry stops the deploy.
	if temp {
		res, err := createTemporary(ctx, sess, acct, *app, ttl, randomTemporaryLabel)
		if err != nil {
			log.Fatalf("deploy: %v", err)
		}
		*app = res.App
		fmt.Fprintf(stdout, "%s %s, a temporary app. It moves to the Trash %s, at %s\n", // COPY-REVIEW C11.24
			colorFor(stdout).ok("created"), res.App, inDuration(time.Until(res.ExpiresAt)), res.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"))
		mutedf(stdout, "carlos apps keep --app %s makes it permanent", res.App) // COPY-REVIEW C11.25
	}
```

After the `capsSet == nil` block (line 121):

```go
	if !temp && release.IsTemporaryName(*app) {
		printTemporaryExpiry(ctx, sess, acct, *app)
	}
```

`docs/site/cli.md`. In `### carlos apps`, the Trash sentence at lines 129-134 gains the temporary window, and a new block follows the `build-probe` paragraph (all `COPY-REVIEW C11.26`):

```markdown
`carlos apps delete` moves an app to the Trash. Every route drops, custom
domains included, the name stays reserved, and you have thirty days to
`carlos apps restore` it, or three for a temporary app. Restoring brings back
releases, channels and the production flag exactly as they were, but no
routes at all, not even the platform apex, so plan on adding those again.
A temporary app is different: its instance records are kept in the Trash, so
its hosts put its routes back on their next pass after a restore, with nothing
to add by hand. Delete is refused while the app is flagged production. Clear
the flag first.
```

```markdown
`carlos apps list` shows every app in the account, the Trash included: whether
each one is live or trashed, and when it expires or is purged.

A temporary app is one `carlos deploy --temporary` created. When its time is
up it moves to the Trash, and it is purged 3 days later instead of 30.
`carlos apps ttl` moves its expiry, anywhere from an hour to 30 days from now.
`carlos apps keep` makes it permanent, and it keeps its `tmp-` name.

```sh
carlos apps list
carlos apps ttl --app tmp-docs 5d
carlos apps keep --app tmp-docs
```
```

In `### carlos deploy`, after the `--host www.example.com` example (line 245), add (`COPY-REVIEW C11.27`):

```markdown
`--temporary` creates a new app for a static site that cleans up after
itself. It is named `tmp-` plus six random letters and digits, or
`tmp-<name>` with `--app <name>`, and lives 7 days unless `--ttl` says
otherwise (1h to 30d). `--ttl` on its own implies `--temporary`. A temporary
app is served only at its own platform address, so `--host` and
`--kind binary` are refused with it, and an account holds at most 20 of them.

```sh
carlos deploy --temporary --ttl 3d ./dist
```
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test . -run 'TestParseTTL|TestTemporaryAppName|TestTemporaryDeployFlags|TestDeployRefusesABlankTTL|TestCreateTemporary|TestAPISessionLifecycleDoors|TestAppLifeLine|TestDeploy|TestApps' -count=1`
Expected: PASS.

Run: `GOCACHE=$TMPDIR/gocache go test ./internal/docsite/ -count=1`
Expected: PASS (the fences name `carlos apps` and `carlos deploy`, both real verbs).

- [ ] **Step 5: Commit**

```bash
gofmt -l .
git add temporary.go temporary_test.go apimode.go deploy.go apps.go docs/site/cli.md
git commit -m "cli: carlos deploy --temporary, carlos apps ttl|keep|list, docs

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 12: Full gate, landing, and the rollout

This task is release steps, not code (spec §3 "Rollout: enforcement first, then the scan, then the switch", astra 7.1). The console ships with the create route **off**. It is switched on only after every writer that could put a `tmp-` name into a registry has been upgraded and every registry and the console's tables have been scanned clean.

Everything below that touches production (box binaries, the console unit's environment) needs Paul's explicit approval for the scoped work first (AGENTS.md "Production infrastructure needs scoped approval"). The platform roll itself is the routine, preauthorized recipe; turning `CARLOS_TEMPORARY_APPS` on is a separate ask.

- [ ] **Step 1: The full gate on the branch**

Run, each on its own line so a failure is attributable:

```bash
GOCACHE=$TMPDIR/gocache go build ./...
GOCACHE=$TMPDIR/gocache go vet ./...
gofmt -l .
mkdir -p /tmp/g && TMPDIR=/tmp/g GOCACHE=/tmp/g/gocache go test ./... -count=1
GOOS=darwin GOCACHE=$TMPDIR/gocache go build ./...
GOOS=windows GOCACHE=$TMPDIR/gocache go build ./...
```

Expected: builds, vet clean, `gofmt -l` prints nothing, every package passes, both cross builds succeed.

- [ ] **Step 2: Review, squash and land on amadan**

Request the whole-branch review (superpowers:requesting-code-review; Opus or Fable per AGENTS.md's delegation policy, since this touches destruction on the console's own authority). Then follow AGENTS.md's five steps: push the branch to the remote pointing at amadan.net, `amadan branch describe carlos/platform <branch> -body -` (what, why, how tested, the rollout below), squash to one commit whose message ends with the Co-Authored-By line, wait for `amadan ci status carlos/platform -branch <branch>` to exit 0, then `amadan branch merge carlos/platform <branch> -expect <tip> -message "..."`. Read `main`'s run afterwards.

- [ ] **Step 3: Upgrade every box (enforcement first)**

Cut and roll the platform release from `main` by the platform release and roll recipes (README "Releasing the platform"; the pinfra per-box `update-platform-binary.sh`, consoles rolled with `roll-console.sh` after the boxes). On each box confirm the running binary carries the reservation:

```bash
carlos add -registry /tmp/tmp-check.db -app tmp-check -kind service -addr 127.0.0.1:9 tmp-check.invalid; echo "exit=$?"
```

Expected: a refusal naming the `tmp-` reservation and a non-zero exit. (It writes only to a throwaway registry file in `/tmp`; delete it afterwards.) `carlos add` is box-local and runs the box's own installed binary, so upgrading the box upgrades the writer.

- [ ] **Step 4: Scan every registry and the console's tables**

On each box, read-only:

```bash
sqlite3 -readonly /data/registry.db "SELECT host, app, account FROM routes WHERE app LIKE 'tmp-%';"
```

On each console:

```bash
sqlite3 -readonly /data/console/console.db "SELECT account_id, app, expires_at FROM apps WHERE app LIKE 'tmp-%'; SELECT address, app FROM owners WHERE app LIKE 'tmp-%';"
```

Expected: no rows anywhere. This is platform work below the API, which AGENTS.md allows; no user ever runs it. If any row appears, stop: a permanent `tmp-` route or row must be renamed or removed by an operator before the switch, because an expiry would drop it.

- [ ] **Step 5: Record the scan**

Post the result per box and per console, with the binary version each box reported, to the rollout discussion on amadan (`amadan discuss reply carlos/platform <id> -body -`, or `amadan discuss new carlos/platform -title "Temporary static sites rollout" -body -` if none exists yet).

- [ ] **Step 6: Switch it on, per deployment, with approval**

Only after Steps 3-5 are complete for that deployment and Paul has approved: add `CARLOS_TEMPORARY_APPS=1` to the console unit's environment through the deployment's pinfra config, restart the console, and verify end to end with the binary you built (AGENTS.md "Verify against the thing you changed"):

```bash
carlos deploy --temporary --ttl 1h ./some-site
carlos apps list
carlos apps keep --app <the tmp- name printed>
carlos apps delete <the tmp- name>
```

Expected: the deploy prints `created tmp-...` with an expiry an hour out and goes live at the app's platform address; `list` shows it `live` with `expires in ...`; `keep` makes it permanent; `delete` prints the 30-day date (it is permanent now). Then a second `carlos deploy --temporary --ttl 1h` left alone should be trashed by the pass within five minutes of its hour and gone three days later.

---
## Appendix A: Copy inventory for Task 0

Drafts only. `<app>`, `<date>` (`2006-01-02 15:04 UTC`), `<in>` (`in 3d`, `in 5h`, `in 12m`, or `soon`) and `<action>` are filled in at run time. Where one id appears at several call sites, the approved text is used at all of them.

| id | ships in | draft |
|---|---|---|
| C3.1 | browser create form flash; rename form error; rename flash | Names starting with tmp- are kept for temporary sites. Choose another name. |
| C3.2 | `/new` 409; `carlos apps create` local refusal | names starting with tmp- are kept for temporary sites. Use carlos deploy --temporary, or choose another name |
| C3.3 | `console grant` error (operator CLI) | names starting with tmp- belong to temporary apps. A grant, a rename or a permanent claim cannot create one |
| C3.4 | `carlos add` refusal | --app <app>: names starting with tmp- belong to temporary apps, which get their routes from the console. carlos add cannot route one |
| C5.1 | `/new-temporary` and `/ttl` 400 | ttl_seconds must be between 1 hour (3600) and 30 days (2592000) |
| C5.2 | cap refusal (API 409, browser restore flash) | this account already has <n> temporary apps, the most it can hold. Make one permanent with carlos apps keep, or delete one with carlos apps delete. They are: |
| C5.3 | cap refusal, one line per app | `  <app>  expires <date>` |
| C5.4 | `/new-temporary` 429 | app creation limit reached for today. Try again tomorrow, or deploy to an app you already have |
| C5.5 | `/new-temporary` 400 | a temporary app's name is tmp- followed by lowercase letters, digits and dashes, 32 characters in all, ending in a letter or digit |
| C5.6 | `/new-temporary` 503 | this console has no deployment bucket, so it cannot create a temporary app |
| C5.7 | `/new-temporary` 500 | could not count this account's temporary apps. Nothing was created. Try again |
| C5.8 | `/new-temporary` 502 | could not check the routes for that name, so nothing was created. Try again |
| C5.9 | `/new-temporary` 409 | a route in this account already serves <app>, so it cannot be a temporary app. Choose another name |
| C5.10 | `/new-temporary` 502 | could not check the release store. Nothing was created. Try again |
| C5.11 | `/new-temporary` 500 | could not create the app. Try again |
| C5.12 | `/new-temporary` 500 | the app was created but its expiry could not be read back. Check carlos apps list before you ship to it |
| C5.13 | Activity tab | created temporary app <app>, expiring <date> (cli) |
| C6.1 | every §4 door, row unreadable (503) | Could not check whether <app> is temporary. Nothing was changed. Try again. |
| C6.2 | every §4 door (409 / flash) | <app> is temporary, so you cannot <action>. Make it permanent first with: carlos apps keep --app <app> |
| C6.3 | action: ship | ship a binary release to it |
| C6.4 | action: instance create | serve anything but a static site at <app>'s own platform address |
| C6.5 | action: instances-manifest | give its instances private storage |
| C6.6 | action: store create, provision, grant, shared provisioning | give it object storage |
| C6.7 | action: domain attach (API and browser) | attach a domain to it |
| C6.8 | action: email domains add, enable, credentials | give it email |
| C6.9 | action: production on | mark it as production |
| C6.10 | action: promote's safety-delay checkbox (appended to the promote flash) | turn its safety delay on |
| C6.11 | action: rename | rename it |
| C6.12 | action: move | move it to another account |
| C6.13 | action: control-plane set | mark it as the control plane |
| C6.14 | rename flash from the store refusal | This app is temporary, so it cannot be renamed. Make it permanent first with carlos apps keep. |
| C6.15 | move flash from the store refusal | This app is temporary, so it cannot move. Make it permanent first with carlos apps keep. |
| C6.16 | `console migrate-app` error (operator CLI) | the app is temporary. Make it permanent first with carlos apps keep |
| C7.1 | browser delete, marker unreadable under the lock | Could not confirm the trash marker. Nothing was changed. Try again. |
| C7.2 | browser delete, row gone while the request waited | <app> no longer exists. |
| C7.3 | restore note (API) and flash (browser), `tmp-` apps | <app> is restored with its releases and channels intact. Its instance records were kept, so hosts bring its routes back on their next pass. |
| C8.1 | Activity tab | did not move <app> to the trash: it is marked as the control plane |
| C8.2 | Activity tab | moved <app> to the trash: it reached its expiry |
| C8.3 | Activity tab | did not delete <app>: it is marked as the control plane |
| C8.4 | Activity tab | did not delete <app>: it has email set up. Delete it from the Trash page |
| C8.5 | Activity tab | deleted <app> permanently, 3 days after it went to the trash |
| C9.1 | `/ttl`, `/keep` 409 | <app> is in the Trash. Restore it first with: carlos apps restore <app> |
| C9.2 | `/ttl`, `/keep` 409 | <app> is permanent. It has no expiry to move or keep |
| C9.3 | `/ttl`, `/keep` 500 | could not change <app>. Nothing was changed. Try again |
| C9.4 | `/ttl`, `/keep` 429 | too many requests. Wait a minute and try again |
| C9.5 | Activity tab | made <app> permanent (cli) / made <app> permanent |
| C9.6 | Activity tab | set <app> to expire <date> (cli) |
| C9.7 | `/list` 500 | could not load apps |
| C9.8 | Keep button flash | <app> is already permanent. |
| C9.9 | Keep button flash | <app> is in the Trash. Restore it from the Trash page first. |
| C9.10 | Keep button flash | Could not keep <app>. Nothing was changed. Try again. |
| C9.11 | Keep button flash | <app> is permanent now. It will not expire. |
| C9.12 | app page header | Temporary. It moves to the Trash on <date>, and is deleted 3 days after that. |
| C9.13 | app page button | Keep this app |
| C10.1 | Trash page | Left alone, the platform destroys a trashed app on its own on the date in the last column: 30 days after it was deleted, or 3 days for a temporary app. That is permanent. The objects go, and the name is free for anyone in this account to claim again. |
| C10.2 | Trash page, Delete now | Deleting now does what the wait would do on its own, immediately and permanently: every object the app owns is destroyed and its name is freed. There is no undo and no copy anywhere. Type the app's name to confirm, then confirm with your passkey. A signed-in browser on its own is not enough. An app still marked as production cannot be permanently deleted, whatever you type. Turn its safety delay off first. |
| C10.3 | Trash page, empty | Nothing here. An app deleted with carlos apps delete waits in this Trash, restorable the whole time, until the platform destroys it: 30 days for most apps, 3 days for a temporary one. |
| C10.4 | browser delete flash | Moved <app> to the trash. You can restore it there until <date>. Hosts stop serving it on their next pass. |
| C10.5 | relative time, already due | soon |
| C10.6 | `carlos apps delete` (signed in) | trashed <app>. It is purged <in>, at <date>. Until then, carlos apps restore <app> brings it back. |
| C10.7 | `carlos apps delete` (both modes) | restoring brings back its releases and channels, but no routes. carlos add <host> serves it again |
| C10.8 | `carlos apps delete` (direct mode) | may be purged at any time |
| C10.9 | `carlos apps delete` (direct mode) | is purged at <date> |
| C10.10 | `carlos apps delete` (direct mode) | <app> has been in the Trash since <date>. |
| C10.11 | `carlos apps delete` (direct mode) | If it is a temporary app it <C10.8 or C10.9>. If not, it <C10.8 or C10.9>. |
| C10.12 | `carlos apps delete` (direct mode) | carlos apps list against the console shows which. |
| C10.13 | `carlos apps` usage, delete, restore and the headless note | restorable for 30 days, or 3 for a temporary app / Headless deployments wait out the window: 30 days, or 3 for a temporary app / A tmp- app needs none of that: its instance records are kept in the Trash, so hosts bring its routes back on their next pass. |
| C10.14 | Settings, delete confirmation | ...it is restorable for <3 or 30> days before the platform destroys its releases for good. It is a temporary app, so its window is shorter than usual. |
| C10.16 | `carlos apps delete`, `tmp-` apps | restoring brings back its releases and channels, and hosts bring its routes back from its instance records |
| C10.17 | Trash page, temporary apps | A temporary app (named tmp-...) needs no carlos add: its instance records are kept in the Trash, so hosts serve it again on their own once it is restored. |
| C10.18 | `carlos apps restore` headless, `tmp-` apps | <app> is restored with its releases and channels intact. Its instance records were kept, so hosts bring its routes back on their next pass |
| C10.15 | account page, Trash link | Trash (<n>): deleted apps you can still restore, each until the date shown there. |
| C11.1 | `--ttl`, `carlos apps ttl` | a temporary app lives from 1h to 30d. Give a whole number of days like 3d, or a duration like 36h or 90m |
| C11.2 | `carlos deploy --temporary --app` | "<input>" cannot name a temporary app: it would be <name>, and a temporary app's name is tmp- followed by lowercase letters, digits and dashes, 32 characters in all, ending in a letter or digit |
| C11.3 | deploy local refusal | --temporary cannot be used with --host. A temporary app is served only at its own platform address |
| C11.4 | deploy local refusal | --temporary deploys a static site, so it cannot be used with --kind binary |
| C11.5 | deploy local refusal | --temporary needs the site directory to deploy, for example: carlos deploy --temporary ./dist |
| C11.6 | deploy, generated names exhausted | <n> generated names in a row were taken. Try again, or name the app with --app |
| C11.7 | deploy to an existing temporary app | <app> is temporary. It moves to the Trash <in>, at <date>. This deploy does not change that |
| C11.8 | `carlos apps list` columns | live / trashed / expires <in> / purged <in> |
| C11.9 | `carlos apps ttl|keep|list` in direct mode | carlos apps <verb> works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). Temporary apps are recorded by the console, which direct mode never reads. Unset the store variables and run: carlos auth login --console <url> |
| C11.10 | usage | usage: carlos apps ttl --app <name> <1h to 30d, e.g. 5d> [--account <sqid\|name>] [--console <origin>] |
| C11.11 | `carlos apps ttl` | expiry set <app> moves to the Trash <in>, at <date> |
| C11.12 | usage | usage: carlos apps keep --app <name> [--account <sqid\|name>] [--console <origin>] |
| C11.13 | `carlos apps keep` | kept <app> is permanent now. It keeps its name |
| C11.14 | usage | usage: carlos apps list [--account <sqid\|name>] [--console <origin>] |
| C11.15 | `carlos apps list`, empty | no apps in this account |
| C11.16 | deploy against a console without the route | this console does not offer temporary apps, or the account was not found (it answered 404). Nothing was created |
| C11.17 | deploy, name taken | that name is taken: <name> |
| C11.18 | `carlos apps list` against an older console | this console does not offer carlos apps list yet (it answered 404). The console needs upgrading first |
| C11.19 | deploy, no expiry echoed | the console created <app> but did not confirm it is temporary, so nothing was shipped. If you do not want it, delete it with: carlos apps delete <app> |
| C11.20 | `carlos apps` usage | the ttl, keep and list paragraphs in Task 11 |
| C11.21 | `--temporary` flag help | create a new temporary app for this static site: named tmp-..., it moves to the Trash after --ttl and is purged 3 days later |
| C11.22 | `--ttl` flag help | how long a temporary app lives, 1h to 30d (default 7d); implies --temporary |
| C11.23 | `carlos deploy` usage | [--temporary] [--ttl 7d] |
| C11.24 | deploy, created | created <app>, a temporary app. It moves to the Trash <in>, at <date> |
| C11.25 | deploy, created | carlos apps keep --app <app> makes it permanent |
| C11.26 | `docs/site/cli.md`, carlos apps | the two paragraphs and example in Task 11 |
| C11.27 | `docs/site/cli.md`, carlos deploy | the paragraph and example in Task 11 |
