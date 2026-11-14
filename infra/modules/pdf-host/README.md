# pdf-host: a Gotenberg box for a deployment's console

This module runs one Gotenberg container on a Debian arm64 EC2 box. The
console sends PDF requests to its private address. TCP 3000 accepts only the
console’s security group and any groups in `additional_client_security_group_ids`. Administration uses SSM Session Manager; the role
explicitly denies every SSM parameter read and has no bucket grants.

```hcl
module "pdf" {
  source                   = "git::https://github.com/carlosframework/platform.git//infra/modules/pdf-host?ref=<release-tag>"
  name                     = "carlos-flagship-pdf"
  ami_id                   = module.host_ie.ami_id
  client_security_group_id = module.host_ie.security_group_id
  region                   = "eu-west-1"
}
```

Replace `<release-tag>` with the platform release you are deploying. Pass the
console box's base AMI and security group. The default instance is
`t4g.medium`, with a 20 GiB encrypted gp3 root volume. For a non-default VPC,
pass `subnet_id` in the client security group's VPC. The subnet needs internet
access for packages, the image and public page assets. It must provide a private
IPv4 address; IPv6-only subnets are unsupported.

## A standby console

Allow both security groups from the start if the console can fail over to a
standby box. A failover then needs no change here:

```hcl
  client_security_group_id             = module.host_ie.security_group_id
  additional_client_security_group_ids = [module.standby_ie.security_group_id]
```

Every additional group must be in the client’s VPC. Adding or removing a group
changes the ingress rule in place. The box and its private address stay the
same.

## Wiring and replacement

Set the console's `CARLOS_PDF_ADDR` to the module's `pdf_addr` output
(`http://<private_ip>:3000`) and restart the console after the acceptance
checks below. The other outputs are `instance_id` and `security_group_id`.

An AMI change, an init-script edit, a new `gotenberg_image` or a changed
`api_timeout` or `memory_max` does not update a running box. Replace it explicitly:

```sh
tofu apply -replace=module.pdf.aws_instance.pdf
```

Replacement changes the private address. Update `CARLOS_PDF_ADDR` and restart
the console again. Production infrastructure changes require scoped approval.

## Container fence

The container uses Docker's default bridge. A separate nftables table checks
forwarded container traffic before Docker's filter rules and checks traffic
from the container to the host. It blocks every IPv4 destination from
`internal/caps/render.go`'s `docEngineEgressDeny` and drops all container IPv6
traffic, including global IPv6 addresses and NAT64. It also reads every
associated VPC IPv4 CIDR from instance metadata and drops those destinations,
including VPC ranges outside the fixed list. The VPC resolver on UDP and TCP
port 53 is the only destination exception. Its address is the primary VPC
CIDR's base plus two, even when the instance uses a secondary CIDR. IPv4
replies to incoming console requests and host health probes can return.

The host keeps its own metadata and private-network access, so Session
Manager can work. The instance requires IMDSv2 with a hop limit of one.
Gotenberg's published port binds only to the private IPv4 address. The network
fence permits other public IPv4 destinations on all ports and protocols.
Peered-VPC or transit-gateway destinations outside the fixed deny list and
this VPC's own CIDRs remain reachable. Scope those routes separately before
using this module where they expose private services on public IPv4 ranges.

`pdf-fence.service` reads metadata and loads the rules before Docker on every
boot. Docker requires that unit and repeats the metadata read and table load
before every start. Unreadable metadata, empty or invalid VPC CIDRs, a list
missing the primary CIDR, or a failed rule load prevents startup. CIDRs added
while Docker is running enter the fence on its next start. The
generic nftables service is masked so it cannot flush the table during boot.
Docker's own rules live outside this table. The image starts with
`--restart=always`; the API timeout defaults to `55s`. `memory_max` defaults to
`3g`: the container has a 3 GiB RAM limit and no extra swap allowance, leaving
1 GiB of the default t4g.medium's memory for the host and SSM agent. Set this
limit for the instance size when overriding the default. The container drops
all Linux capabilities and uses `no-new-privileges`; no capabilities are added
back.

## Version checked

The default is Gotenberg **8.39.0**, pinned to the multi-architecture index
`sha256:13672f317b443c793e972b1bd2155ec62a3e7b6891b411e8196442cc053ee5f5`.
Its linux/arm64 manifest is
`sha256:7d84f99323c1a9052f5d89881fcada68f8efcde32b64daf3c029f99cab23fd26`.

The registry index was fetched and its SHA-256 checked without downloading
image layers. The flag declarations at tag `v8.39.0` confirm `--api-timeout`,
`--chromium-deny-list`, `--chromium-deny-private-ips`,
`--api-download-from-deny-private-ips` and `--webhook-disable`. Chromium and
`downloadFrom` reject private IP destinations inside the engine as a second
layer. Webhooks are disabled, so the former webhook deny-list is redundant
and removed. The Chromium pattern keeps Gotenberg 8.39.0’s default
file rule `^file:(?!//\/tmp/).*` and also blocks loopback addresses and names.
This stops a rendered page from calling the engine’s own API on port 3000.
The private-IP flags are a separate layer and do not replace the pattern.
These are source checks; the image was not run here.

All 15 routes in the console's allow-list were checked against that tag's
route definitions and registration: Chromium convert and screenshot for
HTML, URL and Markdown; LibreOffice convert; PDF engines merge, split,
flatten, convert, metadata read/write, encrypt and embed. The version's other
routes remain outside the console allow-list.

Sources:

- [https://hub.docker.com/v2/repositories/gotenberg/gotenberg/tags/8.39.0](https://hub.docker.com/v2/repositories/gotenberg/gotenberg/tags/8.39.0)
- [https://github.com/gotenberg/gotenberg/tree/v8.39.0/pkg/modules](https://github.com/gotenberg/gotenberg/tree/v8.39.0/pkg/modules)

## Acceptance checks on the first real box

Run these before wiring the console, as required by spec section 4.2. Record
the results for the deployment.

1. Render HTML referencing the metadata service, the console's private IP,
   another box's private IP, the bridge gateway and the VPC resolver on port
   80. None may be fetched. Check the targets or packet counters as well as
   the output: a successful PDF response alone does not prove a blocked fetch.
2. Render a page with a public image addressed by hostname. It must load.
   Check DNS over both UDP and TCP to the VPC resolver.
3. Confirm Session Manager opens a session. Check that the console, and a box
   in each additional client group, can reach port 3000, and that a box in
   none of those groups cannot.
4. Restart Docker and reboot the box. Repeat the fetch checks and verify the
   fence is active before the container starts. In a controlled acceptance
   test, force the fence loader's nft invocation to fail, then separately make
   its metadata read fail. After each failure, reboot and confirm Docker stays
   stopped, port 3000 is closed and SSM still works. Restore the loader and
   repeat the checks. The loader regenerates `fence.nft` on startup, so editing
   only that generated file does not exercise a failed load.
5. `ss -ltn` shows Docker publishing only the private IPv4 address on port
   3000. Confirm the container has no global IPv6 address and
   `sysctl net.ipv6.conf.all.forwarding` reports `0`.
6. With the private-IP flags, capability drop and memory cap enabled, convert
   uploaded HTML (its `file://` input under `/tmp`) and a LibreOffice document.
   Both must succeed; a public image by hostname must still load.
7. Render HTML that references
   [http://127.0.0.1:3000/health](http://127.0.0.1:3000/health),
   `http://x.localhost:3000/health`, `http://ip6-localhost:3000/health`,
   `http://[::ffff:7f00:1]:3000/health`, and `http://0.0.0.0:3000/health`.
   Also make a JavaScript `fetch` POST to `/forms/chromium/convert/html` on
   each origin. None of the requests may be fetched. Check the engine log.
   No second request may reach the engine.

First boot logs `PDF-HOST READY` or `PDF-HOST FAILED` in cloud-init output and,
where available, the serial console. A ready message confirms the health
endpoint answered; it does not replace the acceptance checks.

---

