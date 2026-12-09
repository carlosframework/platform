# Review brief: branch releases-tab-ux (discussion #1776), round 1 of 3

Repo carlos/platform, branch `releases-tab-ux`, tip named in the
reviewer's prompt. Under review: the diff `3f79f7a8f..<tip>` (merge base
with main is 3f79f7a8f). Authorities: AGENTS.md on main ("Console
mockups use the kit", "Every UI change gets a UX pass", "Console security
gates are ordered", the stopping rules), `docs/console-styleguide.md`,
and discussion #1776 (`amadan discuss show carlos/platform 1776`). Do not
review against unmerged branches.

You are an independent reviewer. Read the diff, then the code it
touches, and check every claim below against that code.

## What the branch does

The console app's Releases tab (`internal/console/templates/app_releases.html`)
and the shared `pending` partial (`templates/pending.html`, rendered on
both Releases and Overview):

- Versions rows carry state, computed by `decorateVersions`
  (`internal/console/releasesview.go`): a Live chip (one chip per channel,
  "Live on <channel>", on apps with several channels), a "Before" chip on
  a one-channel app's previously live build (the pointer's History[0],
  where Roll back lands), a "Proposed" chip on a build a pending promote
  would make live. The live row is tinted and, on a one-channel app, has
  no Make live button. Other rows' Make live is `btn-sm btn-secondary`.
- Built is a `<time>` in words (`agoWords`: "3 hours ago", "yesterday",
  "4 Dec") with the exact UTC time in its title; nothing in a version or
  time cell wraps.
- Label is hidden when it only repeats the version ("commit dc6cbf47"
  beside dc6cbf47-jit, `labelRepeatsVersion`). Kind is shown only when the
  page holds more than one kind.
- Live now gains a Before column and a "<when> by <who>" line from the
  channel pointer; its header "Should run" becomes "Live".
- A pending promote (or rollback) proposal renders as a card at the top:
  live now -> proposed, proposer, when, n of m confirmed, expiry
  (`inWords`), Confirm and Reject. Other pending kinds keep the one-line
  list. `pendingChangeViews` gains a channels argument to fill
  LiveVersion.
- `ChannelView.Previous`, `deploymentTarget.Previous/PromotedAt/Actor`,
  and display-only `VersionView` fields tagged `json:"-"`.

All user-facing strings are drafts in copy review with Paul; they will be
swapped verbatim when approved. Do not review wording.

## Fixed: do not re-argue

- Paul's direction on #1776 (live chip, no action on the live row, quiet
  Make live elsewhere, relative Built with UTC tooltip, label and kind
  hiding, pending card at the top). Report only mechanisms that fail it.
- No release manifest carries a source URL, so the plan's "link the
  commit if a source URL is known" has nothing to link; not a finding.
- The card shows the existing `pendingSummary` line ("roll back edge to
  v1", "promote v3 to edge (hotfix ...)") for hotfix and rollback
  proposals, as the old list did. Its wording and its channel name on a
  one-channel app are pre-existing; P3 at most.

## What to check

1. **No new authority path.** The card's Confirm and Reject post to the
   existing `POST .../pending/{id}/confirm|reject` doors with the CSRF
   token, exactly as the old list did. No route, door, role check or gate
   is added or changed; who may confirm or reject is decided by the doors
   alone. Any change to that is a P1.
2. **No control lost or gained by mistake.** Apart from the live row on a
   one-channel app, every row that offered Make live or Promote before
   still does, under the same conditions (`ShowPromoteColumn`,
   `OneChannelPipeline`). The Live now Roll back condition is unchanged.
   When the channel pointer cannot be read (`ChannelView.Err`), no row is
   marked live and all keep their control.
3. **decorateVersions and pendingChangeViews correctness**: errored or
   empty channels, a build live on several channels, Previous only on a
   one-channel app and never on a live row, Proposed never on a live row,
   a promote payload that fails to parse (falls back to the one-line list),
   LiveVersion from an errored channel.
4. **Overview.** The partial also renders there (`handleApp`); check
   `.Detail` and the fields the card reads exist on that page.
5. **Escaping and markup.** Proposer, Actor, Label and version strings
   reach HTML and attributes through html/template; nothing is marked
   safe. Real buttons, `th scope`, the visually hidden Actions header,
   aria-labels on Make live, Confirm and Reject.
6. **Time helpers** (`agoWords`, `inWords`): zero times, clock skew
   (future instants), UTC day boundaries, year change, rounding.
7. **Wire shapes.** No JSON a CLI or box reads changes shape
   (`VersionView` additions are `json:"-"`; `PendingChangeView` is
   template-only, check that).
8. **Tests.** The new tests (`releasesview_test.go`) and the updated ones
   (`appframe_test.go`, `deployments_test.go`, `pendingflow_test.go`,
   `pipelinepage_test.go`) assert what they claim; an updated assertion
   that became vacuous is a P2.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
