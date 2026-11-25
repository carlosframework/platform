Reviewed `e0f582ef6e0d096bb383523a84aee170da85fa82`, limited to `bf7273de` and the brief’s specified tests and design section.

1. **P1 — C: The deny families leave additional object operations open to direct session grants.**

   **Evidence:** [writecred.go:263](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred.go:263) covers neither `s3:ListObjectAnnotations`, `s3:PutObjectAnnotation`, nor `s3:UpdateObjectEncryption`. For an object inside the prefix, the `NotResource` deny at line 289 also does not apply.

   These are documented in the locally cached, pinned AWS SDK. [ListObjectAnnotations:15](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/service/s3@v1.105.0/api_op_ListObjectAnnotations.go:15) lists annotations using `s3:ListObjectAnnotations`; [PutObjectAnnotation:16](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/service/s3@v1.105.0/api_op_PutObjectAnnotation.go:16) attaches payloads to objects or specific versions using `s3:PutObjectAnnotation`.

   **Failure scenario:** A same-account bucket policy grants `s3:*` directly to the federated session—the scenario already modeled by the test. The credential can then list and write annotations within its prefix. Neither operation requires enabling ACLs or configuring replication. The writer’s and boundary’s implicit denials do not constrain that direct grant. Encryption updates are another uncovered permission, although completing that operation also requires KMS permissions.

   **Test gap:** [writecred_policy_test.go:275](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred_policy_test.go:275) checks a manually selected request list that omits these actions. It therefore cannot establish that only the three documented exceptions remain. An offline policy calculation confirmed all three additional permissions become allowed with the direct grant.

   **Fix:** Restore the AWS production policy’s explicit `NotAction` restriction to the three permitted actions. Keep any necessary MinIO compatibility handling separate. Add regression cases for these omitted actions under a direct session grant.

   **Fault family:** The write-only credential boundary must survive resource policies granting directly to its session.

The deny families do not match the three intended write actions. The maximum policy size calculates to 1,082 bytes, within the STS limit. Targeted Go tests could not start because the sandbox refused creation of Go’s work directory. No files changed, network calls, subagents, or full suites.

This is round 3 of 3. Cutting the MinIO-driven weakening from the AWS production policy removes this P1. Keeping issuance refused also prevents exposure, but does not establish that this policy is safe to enable. The deferred rollback finding remains closed for this review.

**NOT READY**