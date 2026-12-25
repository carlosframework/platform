module github.com/carlosframework/platform

go 1.26.0

require (
	github.com/aws/aws-sdk-go-v2 v1.51.2
	github.com/aws/aws-sdk-go-v2/config v1.34.3
	github.com/aws/aws-sdk-go-v2/credentials v1.22.3
	github.com/aws/aws-sdk-go-v2/service/acm v1.56.2
	github.com/aws/aws-sdk-go-v2/service/autoscaling v1.84.3
	github.com/aws/aws-sdk-go-v2/service/cloudwatch v1.79.3
	github.com/aws/aws-sdk-go-v2/service/costexplorer v1.78.3
	github.com/aws/aws-sdk-go-v2/service/ec2 v1.358.0
	github.com/aws/aws-sdk-go-v2/service/ecs v1.109.2
	github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2 v1.68.3
	github.com/aws/aws-sdk-go-v2/service/iam v1.72.3
	github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi v1.44.3
	github.com/aws/aws-sdk-go-v2/service/route53 v1.76.2
	github.com/aws/aws-sdk-go-v2/service/s3 v1.119.3
	github.com/aws/aws-sdk-go-v2/service/sesv2 v1.83.2
	github.com/aws/aws-sdk-go-v2/service/sqs v1.55.3
	github.com/aws/aws-sdk-go-v2/service/ssm v1.86.3
	github.com/aws/aws-sdk-go-v2/service/sts v1.57.3
	github.com/aws/smithy-go v1.32.1
	github.com/benbjohnson/litestream v0.5.14
	github.com/mattn/go-isatty v0.0.24
	github.com/pion/logging v0.2.4
	github.com/pion/stun/v3 v3.1.7
	github.com/pion/turn/v4 v4.1.4
	github.com/superfly/ltx v0.5.1
	golang.org/x/crypto v0.62.0
	golang.org/x/crypto/x509roots/fallback v0.0.0-20261222204925-9fdfd382df7f
	golang.org/x/image v0.49.0
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.8.2 // indirect
	github.com/aws/aws-sdk-go-v2/feature/s3/manager v1.20.18 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.20 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.20 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.20 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.32 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.11.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.20 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.21.2 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.16.3 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hanwen/go-fuse/v2 v2.12.1 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/lmittmann/tint v1.2.1 // indirect
	github.com/markusmobius/go-dateparser v1.4.8 // indirect
	github.com/markusmobius/go-dateutil/v2 v2.9.1 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/ncruces/go-strftime v1.2.2 // indirect
	github.com/pandatix/go-abnf v0.6.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.22 // indirect
	github.com/pion/dtls/v3 v3.1.16 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/transport/v4 v4.1.3 // indirect
	github.com/pion/transport/v5 v5.1.7 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.75.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/psanford/sqlite3vfs v0.0.0-20260519004904-f9180fa2acc9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/ulikunitz/xz v0.5.18 // indirect
	github.com/wasilibs/go-re2 v1.13.0 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/sync v0.25.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

require (
	amadan.net/carlos/platform.git/launchctx v0.0.0
	github.com/KarpelesLab/squashfs v1.2.0
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.17
	github.com/aws/aws-sdk-go-v2/service/sns v1.50.3
	github.com/aws/aws-sdk-go-v2/service/sso v1.41.3
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.46.3
	github.com/klauspost/compress v1.21.0
	github.com/oschwald/maxminddb-golang v1.13.1
	golang.org/x/crypto/openpgp v0.1.0-deprecated
	golang.org/x/mod v0.44.0
	golang.org/x/term v0.49.0
	golang.org/x/text v0.45.0
	golang.org/x/tools v0.54.0
)

replace amadan.net/carlos/platform.git/launchctx => ./launchctx

// litestream 0.5.14 and ltx 0.5.1 with two upstream fixes backported
// (#1443), and two of ours in ltx's decoder: a truncated LTX file fails
// with io.ErrUnexpectedEOF instead of panicking or passing
// (sqlite-integrity-safe), and a read error that comes with a page's last
// lz4 bytes fails that DecodePage call instead of passing (#1685); see the
// CARLOS patch comments in third_party. The 0.5.18
// upgrade changes the LTX page format and waits for a readers-first
// rollout (branch litestream-0518-1443).
replace github.com/benbjohnson/litestream => ./third_party/litestream

replace github.com/superfly/ltx => ./third_party/ltx

// x/net v0.64.0 asks for x/sys v0.50.0, whose ParseDirent also returns
// Linux entries with inode 0 (FUSE, old XFS) that v0.49.0 skipped. Root's
// tree remover (internal/instancefs/dirs_linux.go) reads names through it,
// so v0.50.0 would let root open entries it skips today: the census rejected
// it (go-1-26-12-xnet, round 1). Hold v0.49.0 until a change that wants the
// new behaviour reviews that call site.
replace golang.org/x/sys => golang.org/x/sys v0.49.0
