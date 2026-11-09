No P1, P2 or P3 findings in `60ec807c..b1abd1d1`.

Compared against `7f4bdf3a`: root-side arguments and check order are preserved; `router` fallbacks and demos parsing remain equivalent. Census assessment: argument routing only, no root-read added.

The corpus adds 194 cases, including every Task 7 required extra, without changing or removing existing cases. `git diff --check` passes.

Focused Go tests could not start because the sandbox refused creation of Go’s work directory. Runtime replay remains unverified in this review. No files changed.

READY