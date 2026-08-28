# 🤖 CARLOS infra modules

> 🤖 Written by an LLM (Claude), per factor X.

Reusable OpenTofu modules for a CARLOS deployment. Our own stacks
(`infra/flagship/`, `infra/tito/`) consume them by relative path
(`source = "../modules/region-host"`); a self-hoster — or Tito, from its
own repo — consumes the exact same modules by git source URL:

```hcl
source = "git::https://github.com/carlosframework/platform.git//infra/modules/region-host?ref=main"
```

The division of labour is unchanged by modularisation: **tofu owns boxes,
buckets, IAM, and static DNS; the platform owns apps, releases,
instances, and dynamic DNS.** Nothing account-shaped (tenant hostnames,
routes) may ever enter tofu state — `tofu apply` must always be safe.
Providers, backends, and DNS records stay in your root module: they are
deployment-specific, the modules are not.

## deployment-buckets

The durable pair: the **deployment bucket** (apps, releases, channels,
instance records, host config — routing metadata only, nothing
customer-shaped) and one **regional data bucket** (parked databases, WAL
streams, leases, blobs — the residency promise). Both get versioning,
AES256 SSE, a full public-access block, and `prevent_destroy`. Boxes are
disposable; these buckets are not.

| Variable | Description |
|---|---|
| `deployment_bucket_name` | Name of the deployment bucket. |
| `data_bucket_name` | Name of the regional data bucket. |

Outputs: `deployment_bucket`, `deployment_bucket_arn`, `data_bucket`,
`data_bucket_arn`.

Adding a second region later means a second `deployment-buckets`-shaped
data bucket; for now each deployment is one region, so the module is a
pair.

## region-host

One region of a deployment: a Debian arm64 (Graviton) box running
`carlos agent`, behind an Elastic IP. Provides the AMI lookup, a security
group admitting 80/443 only (**no SSH** — admin access is SSM Session
Manager, and the carlos binary arrives from the deployment bucket, not
over scp), an IAM role scoped to exactly the deployment bucket + this
region's data bucket + the deployment's SSM parameter prefix, the
instance profile with `AmazonSSMManagedInstanceCore` attached, the
instance (encrypted gp3 root), and the EIP.

Residency is enforced by construction: a host in another region gets a
different module instance whose role does not include this region's data
bucket, so a wrong-region wake fails loudly at the IAM layer.

| Variable | Description |
|---|---|
| `name` | Security group name + `Name` tag (e.g. `carlos-flagship-ie`). |
| `sg_description` | SG description (changing it forces SG replacement — keep it stable). |
| `iam_name` | IAM role + instance profile name; inline policy is `<iam_name>-buckets`. |
| `instance_type` | arm64 instance type, e.g. `t4g.small`. |
| `root_volume_size` | Root gp3 volume size, GiB. |
| `user_data` | First-boot init script *content* (pass `file("${path.module}/host-init.sh")`). Changes never replace the instance. |
| `deployment_bucket_arn` | ARN of the deployment bucket. |
| `data_bucket_arn` | ARN of THIS region's data bucket. |
| `ssm_parameter_arn` | SSM parameter ARN pattern the host may read, e.g. `arn:aws:ssm:<region>:<account>:parameter/carlos/*`. |
| `route53_zone_ids` | Hosted zones the box may publish ACME DNS-01 challenge TXTs into (wildcard certs). Bare `Z...` ids; empty = no Route53 access. |
| `steering_zone_ids` | Hosted zones the DNS-steering converger may write latency A records into, plus the health checks that withdraw a dead edge. Bare `Z...` ids; empty = no steering grant (the default — steering also needs `CARLOS_STEERING_ZONE_ID` in the box env). |
| `steering_record_names` | Name bound on that grant, e.g. `["*.oncarlos.com"]`. Empty (default) grants A-record UPSERT/DELETE on the WHOLE zone, apex included — set it. |
| `ami_name_pattern` | AMI name filter (default `debian-13-arm64-*`). |
| `ami_owner` | AMI owner account (default `136693071363`, Debian). |
| `alerts_email` | Email for the host's `MemAvailablePercent < 15% for 3 min` alarm (memory-pressure spec §2.4). The module creates a same-region SNS topic + subscription per host (an alarm cannot notify a topic in another region). Empty (default): no topic, no alarm. Set it only once the box is publishing — missing data is treated as breaching. The `cloudwatch:PutMetricData` grant on namespace `Carlos/Host` is unconditional, so the agent's memwatch duty publishes either way. |
| `enable_auto_recovery` | Arm the EC2 auto-recovery alarm (HA ladder rung 0) — a system-status-check failure recovers the instance onto healthy hardware, same instance id, EIP and volumes. Default `true`; set `false` only where an external supervisor owns recovery. |

Outputs: `eip_public_ip` (point your DNS here), `instance_id`,
`security_group_id` (for sibling services that admit fleet traffic
only), `role_arn`, `role_name`, `ami_id`.

Not a module: Tito's `svc/pdf` box stays in `infra/tito/svc-pdf.tf` — it
is deliberately deployment-local (a stateless Gotenberg whose SG admits
only the fleet, with *no* bucket or parameter grants; statelessness is
imposed, not promised). Generalise it only when a second deployment
wants one.

## region-remote-host

What an off-cloud CARLOS host (customer fleets and tito's hq)
needs from AWS when there is no EC2 instance profile to lean on: a region
data bucket plus a scoped IAM user + access key, limited to this region's
data bucket always, plus the deployment bucket only when
`deployment_bucket_arn` is set — the same wrong-region-fails-at-IAM
residency property `region-host` gives cloud hosts. Fleet-API consumers
(issue #73) omit `deployment_bucket_arn` entirely: the box reaches the
platform's deployment bucket over the console's edge with its tunnel
token, not a direct IAM grant. Consumed by customer fleets (paulca/pi-fleet
is the live example) and the platform's tito hq; the module is reusable
as-is for both.

| Variable | Description |
|---|---|
| `region_code` | Short region code this host serves (e.g. `pi`, `hq`). |
| `data_bucket_name` | Name of this region's data bucket (created here). |
| `deployment_bucket_arn` | ARN of the existing deployment bucket the host reads releases/status from and writes heartbeats to. |

Outputs: `bucket_name`, `access_key_id`, `secret_access_key` (sensitive).

## Self-hosting from your own repo

A minimal root module — backend + providers + the two module blocks + a
DNS record. State backend, AWS profile, names, and DNS are yours; the
shapes are these modules.

```hcl
terraform {
  required_version = ">= 1.10"
  backend "s3" {
    bucket       = "my-tfstate-<account-id>"
    key          = "carlos/terraform.tfstate"
    region       = "eu-west-1"
    use_lockfile = true
  }
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region = "eu-west-1"
}

locals { account = "123456789012" }

module "buckets" {
  source                 = "git::https://github.com/carlosframework/platform.git//infra/modules/deployment-buckets?ref=main"
  deployment_bucket_name = "carlos-myco-platform-${local.account}"
  data_bucket_name       = "carlos-myco-ie-${local.account}"
}

module "host_ie" {
  source                = "git::https://github.com/carlosframework/platform.git//infra/modules/region-host?ref=main"
  name                  = "carlos-myco-ie"
  sg_description        = "carlos myco IE host"
  iam_name              = "carlos-myco-host-ie"
  instance_type         = "t4g.small"
  root_volume_size      = 20
  user_data             = file("${path.module}/host-init.sh")
  deployment_bucket_arn = module.buckets.deployment_bucket_arn
  data_bucket_arn       = module.buckets.data_bucket_arn
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:${local.account}:parameter/carlos/*"
}

resource "aws_route53_record" "ie" {
  zone_id = data.aws_route53_zone.mine.zone_id
  name    = "ie.carlos.example.com"
  type    = "A"
  ttl     = 300
  records = [module.host_ie.eip_public_ip]
}
```

Copy a `host-init.sh` from `infra/flagship/` or `infra/tito/` as your
starting point, then `tofu init && tofu plan`. Pin `?ref=` to a tag or
commit rather than `main` once you're live.
