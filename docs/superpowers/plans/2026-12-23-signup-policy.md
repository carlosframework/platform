# Sign-up policy plan

**Goal:** `CONSOLE_SIGNUPS=closed` lets only operators open accounts.
**Spec:** `docs/superpowers/specs/2026-12-23-signup-policy-design.md`
**How:** one session builds it; one Astra review of the whole branch.

## Constraints

- Unset means `open`, and `open` changes nothing.
- Every sentence a person reads goes through copy review before the merge.

## Review focus

1. A person invited by email with no account: signs in through
   `/?next=/invite/<token>`, accepts, and lands in the account.
2. An operator who has only the `grant --operator` bit, before a restart.
3. A person whose only account is deleted: the refusal page, not a loop.
4. A store error while checking for an operator: "try again", never an account
   and never "invitation only".
5. A member who opens `/accounts/new` by hand.

## Tasks

- [x] 1. `internal/console/signups.go`: `Config.SignupsClosed`,
      `errSignupsClosed`, `mayOpenAccount(addr) (bool, error)`, the gate at the
      top of `mintAccount`. Tests in `signups_test.go` for each kind of
      operator and for everyone else.
- [x] 2. The doors: landing, `/?next=`, the form and its POST, the CLI, both
      demo-claim doors, and the three links to "New account".
- [x] 3. `cmd/console/main.go`: `signupsClosed()` parses the setting; a boot
      line when it is closed with no operator.
- [x] 4. README setting, the approved copy, Astra review, CI.
