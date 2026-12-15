# Code review brief: never saved, round 1 of at most 3 (#1969)

Review `git diff origin/main...HEAD` on `never-saved-start-1969`. Read only:
change nothing, run no servers, no network. You may read anything in the
repo. Design: `docs/superpowers/specs/2026-12-14-no-saved-copy-ask-the-owner.md`.

## Decided. Do not reopen

Paul's rulings 46 and 47: the platform asks the owner and never guesses; there
is no "confirm once and start empty"; `--stateless` is the only self-service
way out; an app that keeps a database and has no saved copy stays refused and
its owner contacts support. Unknown counts as no known copy. Wording is
reviewed separately by Paul, so report text only when it is false.

## The invariant

**INV: an instance never starts empty after a tie or a move unless its release
keeps no database.** A finding that breaks INV is a P1. So is data loss, a
start refused that starts today, and a door that changes something before it
answers 409.

## Look hardest at these

They changed after the last design round, or while building, and nobody else
has reviewed them.

1. `internal/activator/activator.go`, `stateless.go`: the rescue of a refused
   start by a verified stateless build, with swaps off. It asks the live exec
   gate (the known-failed-build check) before it gives the lease back. Can a
   build that is not the verified stateless one start? Is a held or pinned
   instance rescued only on its own build? Can the rescue loop?
2. `withoutSavedCopy`, `savedCopyKnown`, `startsStateless`
   (`internal/console/nosavedcopy.go`): a pinned or held instance with any
   doubt is named. Is there an instance that would be refused after the change
   and is not named?
3. `lease.StoreID` (`internal/lease/storeid.go`): the same storage must give
   the same id on every box, or a healthy fleet is listed and owners learn to
   accept without reading. Two different storages must not share an id. Check
   the region and partition handling, custom endpoints, and no region known.
4. The store is compared with the box an instance goes to, not with every
   active box, and with no destination yet, with every other box still
   reporting.
5. The word of a silent box counts while its check is under 26 hours old. Is
   there a way a copy is gone, or belongs to another instance, inside that
   time?
6. Cut: tying new instances while a managed box is being added. The tie door
   names them later.
7. Records of trashed apps in a drain plan have no box entry, so they are
   always named. Accepted noise, unless it blocks something.
8. Maintenance end moves back only the records that were judged, and the own
   box add now holds the fleet lock to the end. Lock order is fleet, then
   hosts. Look for deadlocks and for a pass that moves a record nobody judged.
9. The box's sweep and book (`internal/activator/savedcopy.go`): request cost,
   a start slowed by the check, a refusal that outlives its cause, a copy
   credited to a record made after it.
10. The CLI (`nosavedcopy_cli.go`): it must send back only what the person was
    shown, never accept for them, and treat Ctrl-C and end of input as no.

Also: security (the facts printed as shell commands come from the console),
private data in public feeds, old CLI with new console and the reverse, old
box with new console and the reverse, and tests that would pass without the
change.

## Answer

Findings only, most severe first: severity (P1 blocks, P2 should fix, P3
minor), file and line, the concrete sequence that goes wrong, the smallest
fix. Say which of the ten points you checked and found sound. End with READY
or NOT READY.
