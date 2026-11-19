# Review brief: video conversion, revision 3 (round 3 of 3, the last)

Review `docs/superpowers/specs/2026-11-16-video-conversion-design.md` at
commit fa76108a on branch `design-video-conversion`. The fixed points,
priorities and report format of `CODEX-REVIEW-BRIEF-VIDEO.md` still
apply. Round history: round 1 (`CODEX-FINDINGS-VIDEO.md`) 5 P1 and 5
P2, all accepted; round 2 (`CODEX-FINDINGS-VIDEO-R2.md`) 1 P1 and 5 P2.

Two new rulings by Paul are fixed and not up for review (amadan
discussion 1120): **R-L**, the engine runs on AWS Lambda (an arm64
container image with ffmpeg, invoked synchronously by the console, in a
VPC with an S3 gateway endpoint and no internet route; a non-AWS
deployment runs the same image as a one-shot container). **R-C**, under
AGENTS.md stopping rule 2: cancel, terminal DELETE and requeue are cut
from v1, and the whole job lifecycle is one console-database row changed
only in transactions, checked by a randomized interleaving simulation.

First check that each round-2 finding is closed. Then look hardest at
what revision 3 introduces: Lambda execution-environment reuse and what
a compromised ffmpeg can reach from inside the function; the one-row
lifecycle and its stated invariants (discoverable until settled, charged
exactly once, never undercharged, cleanup retained until done) under
console restart, lost invokes, app purge and account deletion; the store
provenance verification; the image build, pinning and rollback. Do not
re-raise closed findings. This is the last round: a P1 here goes to Paul
as a choice to cut, simplify or refuse up front, so make each P1's fix
the smallest that holds. End with a verdict: accept, or revise.
