# AWS contract fixtures

These are HTTP responses for every EC2, S3 and IAM call the `awsmanaged`
adapters make. `contract_test.go` replays them through the real SDK clients,
so the tests see what the SDK hands the adapters when it parses AWS's own
bytes. Each file is a status line, headers, a blank line and the body as
AWS sent it.

The other tests in this package build SDK structs or write XML by hand, and
so share their author's idea of the wire. That is how #1579 reached a dev
drill: IAM sends a permissions boundary's type as `Policy`, the SDK's
constant says `PermissionsBoundaryPolicy`, and every fake used the
constant.

## How they were captured

On 2026-12-06, from the dev account, region eu-west-1. A small Go program
used the SDK versions in this module's go.mod with a recording HTTP client.
Every call was read-only (Describe, Get, List), except RunInstances, which
was sent with `DryRun`. The program and the raw recordings were kept out of
the repository.

The resources read were the managed-fleet drill's own: fleet `drill-2b` in
deployment `dev`. Its bucket and IAM user are named from
SHA-256("dev/drill-2b"), so the adapter derives the same bucket name AWS
returned. The user is recorded as `managed-fleet-` and the hash; the adapter
names it by the hash alone, and `contract_test.go` rewrites that one name as
it replays.

## What was changed before committing

- The account ID is replaced with `123456789012`.
- Request IDs and S3 host IDs, in headers and bodies, are replaced with
  placeholders.
- The IAM user ID is replaced with `AIDAEXAMPLE0000000001`, and access key
  IDs with AWS's documentation key `AKIAIOSFODNN7EXAMPLE`.
- The instance's public IPv4 address and DNS names use 203.0.113.10 (a
  documentation range).
- The dev account's EC2 identifiers are replaced with neutral placeholders,
  the same way in every fixture and in `contract_test.go`:

  | Real kind | Placeholder |
  | --- | --- |
  | drill instance ID | `i-0a1b2c3d4e5f60718` |
  | long-gone instance ID (the NotFound capture) | `i-0f1e2d3c4b5a69788` |
  | reservation ID | `r-0a1b2c3d4e5f60719` |
  | VPC ID | `vpc-0a1b2c3d4e5f6071a` |
  | subnet ID | `subnet-0a1b2c3d4e5f6071b` |
  | security group ID | `sg-0a1b2c3d4e5f6071c` |
  | network interface ID | `eni-0a1b2c3d4e5f6071d` |
  | network interface attachment ID | `eni-attach-0a1b2c3d4e5f6071e` |
  | volume ID | `vol-0a1b2c3d4e5f6071f` |
  | private IPv4 address | `10.0.0.10` (and `ip-10-0-0-10` in DNS names) |
  | MAC address | `02:00:00:00:00:01` |
  | launch client token | `00000000-0000-4000-8000-000000000001` |
  | `Name` tag value and security group name | `example-box` |

  The Debian AMI ID, its snapshot ID and its owner are public and kept.
- `Content-Length`, `Transfer-Encoding` and `Connection` headers are
  dropped, and chunked bodies are joined. The body ends where the file ends.

Field names, element order, whitespace, enum spellings and encodings are
unchanged.

## Captured, with some content substituted

Each of these files is a real AWS response. Some values in it were swapped
so that one fixture set describes a single fleet:

| File | What was substituted |
| --- | --- |
| `iam/ListUserPolicies-one.http` | Captured for a dev object-store user that has one inline policy. The policy name is changed to `carlos-fleet-data`. |
| `iam/GetUserPolicy.http` | Captured from the same user. The policy name and user name are changed, and the document is replaced with the fleet-data policy for this bucket. The new document is encoded the way IAM encoded the original: RFC 3986, with everything except `A-Z a-z 0-9 - . _ ~` percent-encoded. |
| `iam/ListAccessKeys-one.http` | Captured from the same user. The user name is changed and the key ID scrubbed. |
| `iam/ListAttachedUserPolicies-one.http` | Captured for a dev user with one AWS managed policy attached. The answer names no user or account, so nothing is substituted. |
| `s3/GetBucketLocation-NoSuchBucket.http` | A bucket that does not exist. The echoed bucket name is changed to the fleet bucket's. |
| `s3/GetBucketTagging-NoSuchTagSet.http`, `s3/GetBucketLifecycleConfiguration-NoSuchLifecycleConfiguration.http` | Another dev bucket that has no tags and no lifecycle rules. The echoed bucket name is changed. |
| `s3/GetBucketVersioning-never-set.http` | Another dev bucket whose versioning was never set. Nothing is substituted. |
| `s3/GetBucketLifecycleConfiguration-other-rule.http` | Another dev bucket's lifecycle rule. Nothing is substituted. |
| `s3/GetBucketLocation-AccessDenied.http` | The fleet bucket, read with another account as `ExpectedBucketOwner`. |
| `ec2/DescribeInstances-InvalidInstanceID.NotFound.http` | An instance that was terminated long ago. |
| `ec2/DescribeInstances-InvalidInstanceID.Malformed.http`, `ec2/DescribeImages-InvalidAMIID.Malformed.http` | Sent for `i-0000000000000000f` and `ami-0000000000000000f`, which the bodies echo. EC2 calls them malformed even though the adapter's ID patterns accept them. (It said the same of the documentation IDs `i-0123456789abcdef0` and `ami-0123456789abcdef0`; those answers were not kept.) Nothing is substituted. |
| `ec2/GetConsoleOutput.http` | The real output was a Postgres box's boot log. It is replaced with a few synthetic lines, still base64-encoded with CRLF line ends, as EC2 sends it. The real answer was 87,548 base64 characters, which decode to 65,661 bytes in 690 lines. That is more than 64 KiB, and the adapter refused it until this capture; `TestContractConsoleOutput` checks a synthetic answer of exactly that size. |
| `ec2/DescribeInstances.http` | This is the drill's Postgres box, not a managed instance, so it carries no `carlos:` identity tags. Tests that need a managed instance swap in the four identity tags. |

Every other file without `.doc` in its name is a captured response with
only the scrubbing listed above.

## Doc-shaped, not captured

These calls change AWS state, so they can't be captured with read-only
calls. Their bodies follow the AWS API reference examples and the SDK's
response shapes. Each uses the same envelope, namespace and formatting as
the captured responses from the same service.

- `iam/CreateUser.doc.http`
- `iam/CreateUser-EntityAlreadyExists.doc.http` (the 409 error)
- `iam/PutUserPolicy.doc.http`
- `iam/CreateAccessKey.doc.http` (AWS's documentation key pair)
- `iam/DeleteAccessKey.doc.http`
- `iam/ListGroupsForUser-one.doc.http`: the dev account has no IAM groups,
  so no non-empty answer can be read. The captured empty answer's envelope,
  with one `Group` member (`Path`, `GroupName`, `GroupId`, `Arn`,
  `CreateDate`) in the member-list layout of the captured IAM lists.
- `s3/CreateBucket.doc.http`
- `s3/CreateBucket-BucketAlreadyOwnedByYou.doc.http`
- `s3/CreateBucket-BucketAlreadyExists.doc.http`
- `s3/PutBucketVersioning.doc.http`, `s3/PutBucketEncryption.doc.http`,
  `s3/PutPublicAccessBlock.doc.http`,
  `s3/PutBucketLifecycleConfiguration.doc.http`
- `s3/GetBucketEncryption-ServerSideEncryptionConfigurationNotFoundError.doc.http`:
  S3 has given every bucket default encryption since January 2023, so no
  bucket returns this error any more.
- `s3/GetPublicAccessBlock-NoSuchPublicAccessBlockConfiguration.doc.http`:
  every bucket in the dev account has a public access block.
- `ec2/RunInstances.doc.http`: the `RunInstancesResponse` envelope from the
  API reference, wrapped around the captured instance item. Its state is
  set to `pending`, its type to `t4g.small`, and its tags to the launch
  request's identity tags.
- `ec2/TerminateInstances.doc.http`

## Recapturing

Use only read-only calls, plus RunInstances with `DryRun`. Scrub the
recordings as described above before committing them. If you replace a
`.doc` file with a real capture, drop `.doc` from its name and update this
file.
