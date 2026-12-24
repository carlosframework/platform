# Per-fleet permissions boundary Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A managed fleet user's own policy, however wrong, can never open another fleet's bucket.

**Architecture:** One shared boundary stays, but it names the bucket through `${aws:username}`. That needs each fleet user's name to be the hash suffix of its bucket, so new users are named `<suffix>` instead of `managed-fleet-<suffix>`.

**Tech Stack:** Go (`internal/awsmanaged`), OpenTofu (`infra/modules/region-host`).

**Spec:** Discussion #2039 item 6; `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` (branch `design-managed-fleets-457`) §8 check 4.

Source baseline: origin/main `47ee249ea`.

## Global Constraints

- Paul approved the build on 2026-12-24. Merge, release and every infra apply each need his own go.
- Opus implements, Astra reviews.
- The bucket name, IAM path, boundary name and ARN, inline policy and console grant do not change. No new IAM or S3 action for anyone.
- No AWS import outside `internal/awsmanaged`. Captured AWS responses stay as recorded.
- Commit subjects under 80 characters, blank line before the body. Targeted tests only; CI runs the full suites.

## Review Focus

1. **A deployment still has a user with the old name when the boundary is applied.** It loses its bucket at once. Expected: the rollout check finds it first. Owner: Task 3 Step 1.
2. **The module is applied before the console release.** New fleets then fail their readiness check and launch nothing useful; no other fleet is exposed. Owner: Task 3, order of steps.
3. **A fleet's storage was deleted by hand but the console still holds its row.** The row keeps `prepared = 1` and a saved key, so adding a box to that name launches it with a key that no longer exists. Expected: the name is never used again. Owner: Task 3 Steps 1 and 4.
4. **The variable does not resolve for a real access key.** Expected: a drill box's own bucket read and write proves it before any deployment relies on it. Owner: Task 3 Step 4.

## What it does and does not cover

It holds against a wrong or widened identity policy on a fleet user. It does not contain a compromised console host, which can mint keys for any fleet user. It does not cover a bucket policy that names a user directly, which the console has no permission to write. It applies only with `managed_fleets_legacy_boundary = false`; the legacy store boundary keeps its wildcard.

Tags were rejected: they need `iam:TagUser`, which could also retag a user later.

No migration is built. The rollout requires a deployment with no fleet users and no fleet buckets, and the module's `managed_fleets_legacy_boundary` text says that users with the old names are removed, not moved.

---

### Task 1: Name fleet users by suffix

**Files:** Modify `internal/awsmanaged/storage.go`, `storage_test.go`, `contract_test.go`, `integration_test.go`.

**Interfaces:**
- Produces: `fleetResourceNames` keeps its signature and returns user = the 24-character suffix alone, so `bucket == cfg.BucketPrefix + user`. `fleetUserPrefix` is removed.

- [ ] **Step 1: Write the failing test** `TestFleetUserNamesItsBucket` in `storage_test.go`: for two deployments, two prefixes and three fleets, `bucket == prefix+user`, the user matches `^[0-9a-f]{24}$`, the twelve buckets are distinct, and there are six distinct users, the same for both prefixes of a deployment and fleet. Update the pinned user name in the existing names test.
- [ ] **Step 2: Run** `go test ./internal/awsmanaged/ -run 'TestFleetUserNames' -count=1`. Expected: FAIL, the user starts with `managed-fleet-`.
- [ ] **Step 3: Implement.** In `contract_test.go`, rewrite the recorded user name and ARN in one central place while replaying (`GetUser`, `GetUserPolicy`, `ListAccessKeys`, `CreateUser`, `CreateAccessKey` and the edited cases), so the fixture files stay as captured. In `integration_test.go`, replace the prefix check with equality to the derived name.
- [ ] **Step 4: Run** `go test ./internal/awsmanaged/ -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `awsmanaged: name fleet users by their bucket suffix`.

### Task 2: Narrow the boundary

**Files:** Modify `infra/modules/region-host/managed_fleets.tf`, `infra/modules/region-host/tests/managed_fleets/managed_fleets.tftest.hcl`, `internal/awsmanaged/infra_policy_test.go`, `internal/awsmanaged/testdata/managed-boundary-policy.json`, `internal/objstore/termination_credentials_test.go` (pins the boundary's source text). Create `internal/awsmanaged/testdata/managed-legacy-boundary-policy.json`, a copy of today's `managed-boundary-policy.json`.

**Interfaces:**
- Consumes: Task 1's `bucket == prefix + user`.
- Produces: `managed_user_bucket_arn = "arn:aws:s3:::${var.managed_fleet_bucket_prefix}$${aws:username}"`, and `managed_user_boundary_statements`, which is `managed_boundary_statements` with every `managed_bucket_arn` replaced by it (`jsondecode(replace(jsonencode(...), ...))`, so there is one list to maintain). Only `aws_iam_policy.managed_fleet_user_boundary` uses the new list.
- `managed_boundary_statements` itself does not change, because `main.tf` also puts it in the legacy store boundary, whose users have the old names. The console grant does not change either.

- [ ] **Step 1: Write the failing tests:**
  - In `managed_fleets.tftest.hcl`, a run `boundary_names_one_bucket` with managed fleets enabled: exactly one boundary exists, it has the same statement IDs, actions and conditions as `managed-legacy-boundary-policy.json`, every boundary resource starts with the literal prefix then `${aws:username}`, and none contains the prefix followed by `*`. Add `iam:TagUser` and `iam:UpdateUser` to the grant's forbidden actions where they are missing. Point `legacy_transition` and `legacy_transition_with_store` at the legacy fixture for the store boundary, and require the legacy document to equal today's byte for byte.
  - In `infra_policy_test.go`, `TestManagedFleetBoundaryOneBucket`: take an identity policy allowing `s3:*` on `<prefix>*` with no deny, substitute `aws:username`, and assert through the existing `grants` helper that each boundary action, with the context its condition needs (`s3:prefix`, `s3:if-none-match`), is allowed on the user's own bucket and refused on a second fleet's. Run the same cases against `managed-legacy-boundary-policy.json` and require the second bucket to be reachable in each.
  - Update the boundary-resource assertions in `TestManagedFleetRenderedPolicyIsolation`.
- [ ] **Step 2: Run** `tofu test -test-directory=tests/managed_fleets` in `infra/modules/region-host`, and `go test ./internal/awsmanaged/ -run TestManagedFleet -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**, regenerate `managed-boundary-policy.json`, and rewrite the comments that say the user's own inline policy is what narrows it to one bucket (the file header, the boundary statements and the policy's `description`). Changing `description` replaces an IAM policy, so leave that string as it is and say so in a comment.
- [ ] **Step 4: Run** both again, plus `tofu test` for the module. Expected: PASS, with `managed-console-policy.json` unchanged.
- [ ] **Step 5: Commit** `region-host: one bucket per fleet user in the boundary`.
- [ ] **Step 6: Census.** `make census-card`, write the claims file, `make census-propose`, and get an independent reviewer's approval on #280 at the reviewed tip.

### Task 3: Rollout (each step on Paul's go)

- [ ] **Step 1: Close provisioning** with `carlos system managed-fleets set` (`enabled` false) before the console release, and keep it closed until Step 4. Wait for open operations to settle. Check now, and again immediately before the apply: no user under the fleet path, old name or new; no fleet bucket; no open managed operation; the running console's boundary ARN and bucket prefix equal the module's outputs; no row in the console's `managed_fleet_storage` table whose user or bucket is gone, except names on the retired list; `managed_fleets_legacy_boundary = false`. The retired list is kept in the private rollout record: every fleet whose storage was deleted by hand, here or in an earlier pilot. Fleet removal keeps the storage row and the registry fleet, so the name stays taken and only its own account could add a box to it. Before provisioning opens for an account that owns a retired name, that account is told not to use it, or the row is cleared by an approved clean-up.
- [ ] **Step 2: Release the console first.** A new console works under the old, wider boundary; an old console would create users the new boundary cuts off.
- [ ] **Step 3: Apply the module on dev.** Expected plan: one IAM policy changed in place, nothing destroyed.
- [ ] **Step 4: Check on dev.** `aws iam simulate-custom-policy` with an identity policy allowing `s3:*` on the whole prefix, the applied boundary as `--permissions-boundary-policy-input-list`, and `aws:username` as context: `s3:GetObject` on `instances/x` is allowed in the user's own bucket and denied in another. With the old boundary document both are allowed, which proves the check can fail. Then open provisioning to the drill account only and create a one-box fleet, whose readiness check reads and writes its bucket with a real key. The approval request for this step names the fleet, how long it stays and its clean-up: remove the fleet, then delete its key, user and emptied bucket by hand, confirm the account is empty again, and put the fleet's name on the retired list. A later drill uses a new name.
- [ ] **Step 5: The flagship**, while managed fleets are still off for everyone.
- [ ] **Step 6: Other deployments**, each on its owner's go, after Step 1 on every account it uses. Anything left from a pilot is cleared first and its fleet name goes on the retired list.

**Going back:** close provisioning and let open operations settle, then revert the module, then the console. Clean up as in Step 4, retired names included, before reopening. Go back to an older console only while no fleet user with a new name exists: it could still add a box using a saved key, but could not rotate or repair that key later.
