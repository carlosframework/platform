#!/usr/bin/env python3
"""Shared disposable-runner lifecycle for the G2 witnesses."""
import sys

sys.dont_write_bytecode = True

import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import tempfile
import time
import urllib.request
import uuid

PROFILE, REGION, ACCOUNT = "kass", "eu-west-1", "640012953448"
BUCKET = "carlos-dev-640012953448"
AMI, SUBNET = "ami-071babd89cea53fa3", "subnet-0975dda9ac0e65347"
VPC, RUNNER_SG = "vpc-02212d67a9fca3b20", "sg-0c328faf839a02986"
INSTANCE_PROFILE = "carlos-root-runner"
MINIO_URL = ("https://github.com/minio/minio/releases/download/RELEASE.2025-09-07T16-13-09Z/"
             "minio.linux-arm64.RELEASE.2025-09-07T16-13-09Z")
MINIO_SHA = "5c83cd2cf151717ba0243f73e1c7802ff36e272b67144bdd7f1f7d684fd6f03d"
PASS = "PASS TestRootG2PoolIngress"
ENVIRONMENT_NOT_READY = "G2_ENVIRONMENT_NOT_READY"
FIXTURE_ERROR = "G2_FIXTURE_ERROR"
REQUIRED_CASES = (["signed-hop-ineligible", "concurrent-posts", "eligible-low-headroom",
                   "no-eligible-peer", "host-advertised-wrong-pool"] +
                  [f"{projection}/{shape}" for projection in ("old-row-startup", "row-absent")
                   for shape in ("held", "clean", "unclean", "absent", "absent-leftover", "alias", "regional")] +
                  ["withdrawal/" + fault for fault in ("clean", "blocked-stop", "pending-release")])
USER_DATA = """#!/bin/sh
set -eu
shutdown -h +85
install -d -m 700 /var/lib/g2fix-boot
curl --fail --silent --show-error --location --max-time 180 -o /var/lib/g2fix-boot/ssm.deb https://s3.eu-west-1.amazonaws.com/amazon-ssm-eu-west-1/latest/debian_arm64/amazon-ssm-agent.deb
dpkg -i /var/lib/g2fix-boot/ssm.deb
rm /var/lib/g2fix-boot/ssm.deb
systemctl enable --now amazon-ssm-agent
"""


def digest(path):
    with open(path, "rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def command(argv, **kw):
    return subprocess.run(argv, check=True, text=True, capture_output=True, timeout=900, **kw).stdout.strip()


def validate_tip(worktree, expected):
    if not re.fullmatch(r"[0-9a-f]{40}", expected):
        raise ValueError("expected-tip must be a full lowercase commit SHA")
    if command(["git", "rev-parse", "HEAD"], cwd=worktree) != expected:
        raise ValueError("expected-tip does not match HEAD")
    if command(["git", "status", "--porcelain", "--untracked-files=normal"], cwd=worktree):
        raise ValueError("worktree must be clean")


def verify_environment(log):
    failures = [line for line in log.splitlines() if ENVIRONMENT_NOT_READY in line or FIXTURE_ERROR in line]
    if failures:
        raise RuntimeError("\n".join(failures))


def verify_result(result, log, phase):
    verify_environment(log)
    if phase == "mutant":
        if result["Status"] == "Success" or "G2_POOL_VIOLATION" not in log:
            raise RuntimeError("mutation must fail the pool assertion, not an infrastructure prerequisite")
        return
    missing = [name for name in REQUIRED_CASES if f"CASE {name} PASS" not in log]
    if (result["Status"] != "Success" or "--- PASS: TestRootG2PoolIngress " not in log or
            "--- SKIP:" in log or missing):
        raise RuntimeError(f"{phase} witness did not pass without skips; missing cases: {missing}")


def mutant_overlay(worktree, scratch):
    # An overlay leaves the reviewed checkout byte-identical, including on interruption.
    source = worktree / "internal/activator/backend_exec.go"
    before = "return b.ServedPools != nil && b.ServedPools().Serves(rt.Pool)"
    body = source.read_text()
    if body.count(before) != 1:
        raise ValueError("pool mutation anchor changed; inspect the guard before running")
    replacement = scratch / "backend_exec.go"
    replacement.write_text(body.replace(before, "return true // G2 witness mutation, never shipped"))
    overlay = scratch / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
    return overlay


class Run:
    test_name = "TestRootG2PoolIngress"
    pass_line = PASS
    work_minutes = 70
    witness_timeout = 1000
    peer_minutes = 18
    test_minutes = 16
    phases = (("baseline", "carlos", "all"), ("mutant", "carlos-mutant", "all"),
              ("restored", "carlos", "all"))
    mutation_names = ("carlos-mutant",)
    mutation_failures = {"mutant": "G2_POOL_VIOLATION"}

    def build_mutants(self, worktree, scratch):
        return {"carlos-mutant": mutant_overlay(worktree, scratch)}

    def verify(self, result, log, phase):
        verify_result(result, log, phase)

    def __init__(self, args):
        self.args = args
        self.run = dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ-") + uuid.uuid4().hex[:10]
        self.prefix = f"root-runner/g2fix-{self.run}/"
        self.sg = None
        self.instances = []
        self.volumes = []
        self.enis = []
        self.deadline = time.monotonic() + self.work_minutes * 60
        self.cleanup_mode = False
        self.cloud_started = False
        self.group_attempted = False
        self.launch_attempts = 0
        self.evidence = Path(args.evidence_dir).resolve()
        self.manifest = {"run": self.run, "tip": args.expected_tip, "account": ACCOUNT,
                         "region": REGION, "prefix": self.prefix, "instances": [],
                         "minio_sha256": MINIO_SHA, "checks": [],
                         "usage_bound": {"instance_hours": 3, "gp3_gib_hours": 90,
                                         "lifetime_minutes": 90}}
        self.expires = (dt.datetime.now(dt.timezone.utc) + dt.timedelta(minutes=90)).isoformat()

    def save(self):
        if not self.args.dry_run:
            target = self.evidence / "ownership.json"
            temporary = target.with_suffix(".new")
            temporary.write_text(json.dumps(self.manifest, indent=2) + "\n")
            temporary.replace(target)

    def aws(self, *args, allow_missing=False):
        if not self.cleanup_mode and time.monotonic() > self.deadline:
            raise TimeoutError("witness time budget exhausted; cleaning up")
        argv = ["aws", "--profile", PROFILE, "--region", REGION, "--no-cli-pager", *args]
        if args[:2] != ("s3", "presign"):
            argv += ["--output", "json"]
        if self.args.dry_run:
            print("DRY RUN " + shlex.join(argv))
            return self.simulated(args)
        p = subprocess.run(argv, text=True, capture_output=True, timeout=60)
        with (self.evidence / "aws-calls.jsonl").open("a") as f:
            # Presigned URLs and SSM parameters contain run-local secrets.
            f.write(json.dumps({"service": args[0], "operation": args[1], "code": p.returncode,
                                "at": dt.datetime.now(dt.timezone.utc).isoformat()}) + "\n")
        if p.returncode:
            if allow_missing and any(code in p.stderr for code in
                                     ("InvalidGroup.NotFound", "InvalidVolume.NotFound", "InvalidNetworkInterfaceID.NotFound", "InvocationDoesNotExist")):
                return None
            raise RuntimeError(f"AWS {args[0]} {args[1]}: {p.stderr.strip()}")
        if args[:2] == ("s3", "presign"):
            return p.stdout.strip()
        return json.loads(p.stdout) if p.stdout.strip() else {}

    def simulated(self, args):
        op = args[:2]
        if op == ("sts", "get-caller-identity"):
            return {"Account": ACCOUNT}
        if op == ("ec2", "describe-subnets"):
            return {"Subnets": [{"SubnetId": SUBNET, "VpcId": VPC}]}
        if op == ("ec2", "create-security-group"):
            return {"GroupId": "sg-DRYRUN-owned"}
        if op == ("ec2", "run-instances"):
            return {"Instances": [{"InstanceId": f"i-DRYRUN-{len(self.instances)}"}]}
        if op == ("ec2", "describe-instances"):
            return {"Reservations": [{"Instances": [
                {"InstanceId": iid, "State": {"Name": "terminated" if self.cleanup_mode else "running"},
                 "PrivateIpAddress": f"10.0.0.{10+i}", "PublicIpAddress": f"203.0.113.{10+i}", "SubnetId": SUBNET,
                 "Tags": self.tags(), "BlockDeviceMappings": [{"Ebs": {"VolumeId": f"vol-DRYRUN-{i}", "DeleteOnTermination": True}}],
                 "NetworkInterfaces": [{"NetworkInterfaceId": f"eni-DRYRUN-{i}"}]} for i, iid in enumerate(self.instances)]}]}
        if op == ("ec2", "describe-security-groups"):
            if "--filters" in args:
                return {"SecurityGroups": [{"GroupId": self.sg, "VpcId": VPC}]} if self.sg else {"SecurityGroups": []}
            if self.cleanup_mode:
                return None
            return {"SecurityGroups": [{"GroupId": RUNNER_SG, "VpcId": VPC}]}
        if op in (("ec2", "describe-volumes"), ("ec2", "describe-network-interfaces")):
            if "--filters" in args:
                return {"Volumes": [], "NetworkInterfaces": []}
            return None
        if op == ("ssm", "describe-instance-information"):
            return {"InstanceInformationList": [{"PingStatus": "Online"}]}
        if op == ("ssm", "send-command"):
            return {"Command": {"CommandId": "DRYRUN-command"}}
        if op == ("ssm", "get-command-invocation"):
            return {"Status": "Success", "StandardOutputContent": PASS}
        if op == ("s3", "presign"):
            return "https://DRYRUN.invalid/presigned"
        if op == ("s3api", "list-objects-v2"):
            return {"Contents": []}
        return {}

    def tags(self, name=None):
        values = {"purpose": "g2fix-witness", "g2fix-run": self.run, "expires-at": self.expires}
        if name:
            values["Name"] = name
        return [{"Key": key, "Value": val} for key, val in values.items()]

    def ssm(self, iid, script, label, timeout=900):
        if iid not in self.instances:
            raise ValueError("SSM target not owned by this run")
        cid = self.aws("ssm", "send-command", "--instance-ids", iid,
                       "--document-name", "AWS-RunShellScript", "--timeout-seconds", str(timeout),
                       "--output-s3-bucket-name", BUCKET, "--output-s3-key-prefix", self.prefix + "logs/" + label,
                       "--parameters", json.dumps({"commands": [script], "executionTimeout": [str(timeout)]}))["Command"]["CommandId"]
        until = time.monotonic() + timeout + 60
        while time.monotonic() < until:
            result = self.aws("ssm", "get-command-invocation", "--command-id", cid, "--instance-id", iid, allow_missing=True)
            if result and result.get("Status") in ("Success", "Failed", "TimedOut", "Cancelled", "Cancelling"):
                if not self.args.dry_run:
                    (self.evidence / (label + ".json")).write_text(json.dumps(result, indent=2))
                return result
            time.sleep(3)
        raise TimeoutError(f"SSM {label} did not complete")

    def require_ssm(self, iid, script, label, timeout=900):
        result = self.ssm(iid, script, label, timeout)
        if result.get("Status") != "Success":
            raise RuntimeError(f"{label}: {result}")
        return result

    def full_log(self, label):
        self.aws("s3", "sync", f"s3://{BUCKET}/{self.prefix}logs/{label}/",
                 str(self.evidence / label), "--only-show-errors")
        if self.args.dry_run:
            return ""
        return "\n".join(p.read_text(errors="replace") for p in (self.evidence / label).rglob("stdout"))

    def launch(self):
        self.deadline = time.monotonic() + self.work_minutes * 60
        self.cloud_started = True
        if self.aws("sts", "get-caller-identity")["Account"] != ACCOUNT:
            raise ValueError("refusing account mismatch")
        subnets = self.aws("ec2", "describe-subnets", "--subnet-ids", SUBNET)["Subnets"]
        if len(subnets) != 1 or subnets[0]["VpcId"] != VPC:
            raise ValueError("refusing subnet/VPC mismatch")
        groups = self.aws("ec2", "describe-security-groups", "--group-ids", RUNNER_SG)["SecurityGroups"]
        if len(groups) != 1 or groups[0]["VpcId"] != VPC:
            raise ValueError("refusing runner SG/VPC mismatch")
        # Start the resource lifetime after the local download and builds.
        self.expires = (dt.datetime.now(dt.timezone.utc) + dt.timedelta(minutes=90)).isoformat()
        self.manifest["expires_at"] = self.expires
        self.group_attempted = True
        self.sg = self.aws("ec2", "create-security-group", "--group-name", "g2fix-" + self.run,
                           "--description", "G2 pool witness private peer traffic", "--vpc-id", VPC,
                           "--tag-specifications", json.dumps([{"ResourceType": "security-group", "Tags": self.tags()}]))["GroupId"]
        self.manifest["security_group"] = self.sg
        self.save()
        self.aws("ec2", "authorize-security-group-ingress", "--group-id", self.sg, "--ip-permissions",
                 json.dumps([{"IpProtocol": "tcp", "FromPort": 1, "ToPort": 65535,
                              "UserIdGroupPairs": [{"GroupId": self.sg}]}]))
        for role in ("A", "B"):
            self.launch_attempts += 1
            expiry = dt.datetime.fromisoformat(self.expires).strftime("%Y-%m-%d %H:%M:%S UTC")
            user_data = USER_DATA.replace("shutdown -h +85\n", "shutdown -h +85\n" +
                "systemd-run --unit=g2fix-expiry --on-calendar=" + shlex.quote(expiry) + " /sbin/shutdown -h now\n")
            result = self.aws("ec2", "run-instances", "--client-token", f"g2fix-{self.run}-{role}",
                              "--image-id", AMI, "--instance-type", "t4g.small", "--count", "1",
                              "--network-interfaces", json.dumps([{"DeviceIndex": 0, "SubnetId": SUBNET,
                                 "Groups": [RUNNER_SG, self.sg], "AssociatePublicIpAddress": True, "DeleteOnTermination": True}]),
                              "--iam-instance-profile", f"Name={INSTANCE_PROFILE}",
                              "--instance-initiated-shutdown-behavior", "terminate",
                              "--metadata-options", "HttpTokens=required,HttpEndpoint=enabled",
                              "--block-device-mappings", json.dumps([{"DeviceName": "/dev/xvda", "Ebs": {
                                  "VolumeSize": 30, "VolumeType": "gp3", "DeleteOnTermination": True}}]),
                              "--user-data", user_data, "--tag-specifications", json.dumps([
                                  {"ResourceType": kind, "Tags": self.tags("g2fix-witness-" + role)}
                                  for kind in ("instance", "volume", "network-interface")]))
            iid = result["Instances"][0]["InstanceId"]
            self.instances.append(iid)
            self.manifest["instances"] = self.instances.copy()
            self.save()
            print(f"{role}={iid}", flush=True)
        until = time.monotonic() + 600
        while not all(i["State"]["Name"] == "running" for i in self.describe_owned()):
            if time.monotonic() > until:
                raise TimeoutError("instance running readback timed out")
            time.sleep(5)
        instances = self.describe_owned()
        for instance in instances:
            if not instance.get("PublicIpAddress") or instance["SubnetId"] != SUBNET:
                raise ValueError("runner has unexpected networking")
            for mapping in instance["BlockDeviceMappings"]:
                if not mapping["Ebs"]["DeleteOnTermination"]:
                    raise ValueError("runner volume is not delete-on-termination")
                self.volumes.append(mapping["Ebs"]["VolumeId"])
            self.enis.extend(nic["NetworkInterfaceId"] for nic in instance["NetworkInterfaces"])
        self.manifest.update(volumes=self.volumes, interfaces=self.enis, addresses={i["InstanceId"]: i["PrivateIpAddress"] for i in instances})
        self.save()
        for iid in self.instances:
            until = time.monotonic() + 600
            while True:
                online = self.aws("ssm", "describe-instance-information", "--filters", f"Key=InstanceIds,Values={iid}")
                if any(i["PingStatus"] == "Online" for i in online.get("InstanceInformationList", [])):
                    break
                if time.monotonic() > until:
                    raise TimeoutError(f"SSM unavailable on {iid}")
                time.sleep(5)

    def describe_owned(self):
        result = self.aws("ec2", "describe-instances", "--instance-ids", *self.instances)
        found = [i for reservation in result["Reservations"] for i in reservation["Instances"]]
        if {i["InstanceId"] for i in found} != set(self.instances):
            raise ValueError("incomplete instance readback")
        for instance in found:
            tags = {x["Key"]: x["Value"] for x in instance.get("Tags", [])}
            if tags.get("g2fix-run") != self.run or tags.get("purpose") != "g2fix-witness":
                raise ValueError("ownership tag mismatch")
        return found

    def cleanup(self):
        self.cleanup_mode = True
        failures = []
        # Finish cleanup even if another termination signal arrives.
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            signal.signal(sig, signal.SIG_IGN)
        # A creation response can be lost after AWS commits it. Recover only
        # resources carrying this invocation's unguessable run tag.
        try:
            for attempt in range(4):
                result = self.aws("ec2", "describe-instances", "--filters", f"Name=tag:g2fix-run,Values={self.run}",
                                  "Name=tag:purpose,Values=g2fix-witness")
                count = sum(len(r["Instances"]) for r in result.get("Reservations", []))
                if count >= self.launch_attempts or self.args.dry_run:
                    break
                time.sleep(5)
            if count < self.launch_attempts:
                failures.append(f"LEAKED possible unacknowledged launch for run {self.run}; inventory incomplete")
            for reservation in result.get("Reservations", []):
                for instance in reservation["Instances"]:
                    iid = instance["InstanceId"]
                    if iid not in self.instances:
                        self.instances.append(iid)
                    for mapping in instance.get("BlockDeviceMappings", []):
                        volume = mapping["Ebs"]["VolumeId"]
                        if volume not in self.volumes:
                            self.volumes.append(volume)
                    for nic in instance.get("NetworkInterfaces", []):
                        eni = nic["NetworkInterfaceId"]
                        if eni not in self.enis:
                            self.enis.append(eni)
            groups = self.aws("ec2", "describe-security-groups", "--filters", f"Name=tag:g2fix-run,Values={self.run}",
                              f"Name=vpc-id,Values={VPC}").get("SecurityGroups", [])
            if self.group_attempted and not self.sg and not groups:
                failures.append(f"LEAKED possible unacknowledged group creation for run {self.run}")
            if len(groups) > 1 or (groups and self.sg and groups[0]["GroupId"] != self.sg):
                raise RuntimeError("unexpected owned security group inventory")
            if groups:
                self.sg = groups[0]["GroupId"]
            volumes = self.aws("ec2", "describe-volumes", "--filters", f"Name=tag:g2fix-run,Values={self.run}")
            for volume in volumes.get("Volumes", []):
                if volume["VolumeId"] not in self.volumes:
                    self.volumes.append(volume["VolumeId"])
            interfaces = self.aws("ec2", "describe-network-interfaces", "--filters", f"Name=tag:g2fix-run,Values={self.run}")
            for nic in interfaces.get("NetworkInterfaces", []):
                if nic["NetworkInterfaceId"] not in self.enis:
                    self.enis.append(nic["NetworkInterfaceId"])
            self.manifest.update(instances=self.instances, volumes=self.volumes, interfaces=self.enis, security_group=self.sg)
            self.save()
        except Exception as exc:
            failures.append(f"LEAKED possible unacknowledged resources for run {self.run}: {exc}")
        terminated = not self.instances
        if self.instances:
            try:
                self.describe_owned()
                for attempt in range(5):
                    try:
                        self.aws("ec2", "terminate-instances", "--instance-ids", *self.instances)
                        break
                    except Exception:
                        if attempt == 4:
                            raise
                        time.sleep(3)
                until = time.monotonic() + 600
                while True:
                    if all(i["State"]["Name"] == "terminated" for i in self.describe_owned()):
                        terminated = True
                        break
                    if time.monotonic() > until:
                        raise TimeoutError("termination readback timed out")
                    time.sleep(5)
            except Exception as exc:
                failures.append(str(exc))
                for iid in self.instances:
                    print(f"LEAKED {iid}", file=sys.stderr, flush=True)
        if terminated:
            for operation, flag, identifiers in (("describe-volumes", "--volume-ids", self.volumes),
                                                 ("describe-network-interfaces", "--network-interface-ids", self.enis)):
                for identifier in identifiers:
                    try:
                        until = time.monotonic() + 120
                        while self.aws("ec2", operation, flag, identifier, allow_missing=True) is not None:
                            if time.monotonic() > until:
                                raise RuntimeError("still present")
                            time.sleep(3)
                    except Exception as exc:
                        failures.append(f"LEAKED {identifier}: {exc}")
            if self.sg:
                try:
                    self.aws("ec2", "delete-security-group", "--group-id", self.sg)
                    if self.aws("ec2", "describe-security-groups", "--group-ids", self.sg, allow_missing=True) is not None:
                        raise RuntimeError("group still present")
                except Exception as exc:
                    failures.append(f"LEAKED {self.sg}: {exc}")
        elif self.sg:
            failures.append(f"LEAKED {self.sg}: waiting for verified termination")
        try:
            self.aws("s3", "sync", f"s3://{BUCKET}/{self.prefix}logs/", str(self.evidence / "logs"), "--only-show-errors")
        except Exception as exc:
            failures.append(f"evidence download failed for {self.prefix}: {exc}")
        try:
            self.aws("s3", "rm", f"s3://{BUCKET}/{self.prefix}", "--recursive", "--only-show-errors")
            if self.aws("s3api", "list-objects-v2", "--bucket", BUCKET, "--prefix", self.prefix).get("Contents"):
                raise RuntimeError("staging prefix is not empty")
        except Exception as exc:
            failures.append(f"LEAKED staging prefix {self.prefix}: {exc}")
        self.manifest["cleanup"] = {"verified": not failures, "failures": failures}
        self.save()
        if failures:
            raise RuntimeError("; ".join(failures))
        print(("DRY RUN would verify: " if self.args.dry_run else "CLEANUP verified: ") +
              "instances terminated, disks/interfaces/group absent, staging prefix empty")

    def execute(self, scratch):
        binaries = {name: scratch / name for name in ("carlos", "g2.test", "minio", *self.mutation_names)}
        if self.args.dry_run:
            print(f"LOCAL download {MINIO_URL}; verify sha256={MINIO_SHA} BEFORE build or AWS")
            print("LOCAL validate clean worktree and expected tip; build linux/arm64 carlos and rootrunner host test")
            print("LOCAL build isolated Go mutation overlays: " + ", ".join(self.mutation_names))
            hashes = {name: "DRYRUN-sha256" for name in binaries}
        else:
            with urllib.request.urlopen(MINIO_URL, timeout=60) as source, binaries["minio"].open("wb") as dest:
                shutil.copyfileobj(source, dest)
            if digest(binaries["minio"]) != MINIO_SHA:
                raise ValueError("MinIO SHA-256 mismatch")
            worktree = Path(self.args.worktree).resolve()
            validate_tip(worktree, self.args.expected_tip)
            env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="arm64")
            for key in ("GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOFLAGS"):
                env.pop(key, None)
            command(["go", "build", "-o", str(binaries["carlos"]), "."], cwd=worktree, env=env)
            command(["go", "test", "-c", "-tags", "rootrunner", "-o", str(binaries["g2.test"]), "./internal/host"], cwd=worktree, env=env)
            for name, overlay in self.build_mutants(worktree, scratch).items():
                command(["go", "build", "-overlay", str(overlay), "-o", str(binaries[name]), "."], cwd=worktree, env=env)
            hashes = {name: digest(path) for name, path in binaries.items()}
            validate_tip(worktree, self.args.expected_tip)
        self.manifest["sha256"] = hashes
        self.save()
        self.launch()
        urls = {}
        for name, path in binaries.items():
            key = self.prefix + name
            self.aws("s3", "cp", str(path), f"s3://{BUCKET}/{key}", "--only-show-errors")
            urls[name] = self.aws("s3", "presign", f"s3://{BUCKET}/{key}", "--expires-in", "5400")
        for iid in self.instances:
            script = "set -eu\ninstall -d -m 700 /var/lib/g2fix\ncd /var/lib/g2fix\n"
            for name, url in urls.items():
                script += f"curl -fSsL --max-time 180 -o {name} {shlex.quote(url)}\n"
                script += "printf '%s  %s\\n' " + shlex.quote(hashes[name]) + " " + name + " | sha256sum -c -\nchmod 755 " + name + "\n"
            self.require_ssm(iid, script, "download-" + iid)
        addresses = self.manifest["addresses"]
        token = "DRYRUN-token" if self.args.dry_run else uuid.uuid4().hex + uuid.uuid4().hex
        runner, peer = self.instances
        # Each pass has fresh services, MinIO data and registries. Mutation
        # placement follows the suite; assertions always use the same test binary.
        for phase, binary, case in self.phases:
            env = {"G2_RUN": self.run, "G2_A_IID": runner, "G2_B_IID": peer,
                   "G2_A_IP": addresses[runner], "G2_B_IP": addresses[peer],
                   "G2_TOKEN": token, "G2_PHASE": phase, "G2_BINARY": binary, "G2_CASE": case}
            peer_binary = binary if phase == "mutant-stop" else "carlos"
            if phase == "mutant-stop":
                env["G2_BINARY"] = "carlos"
            exports = "\n".join(f"export {k}={shlex.quote(v)}" for k, v in env.items())
            peer_script = f"set -eu\ncd /var/lib/g2fix\n{exports}\nexport G2_BINARY={peer_binary}\nsystemd-run --unit=g2fix-peer --collect --setenv=G2_RUN=$G2_RUN --setenv=G2_A_IID=$G2_A_IID --setenv=G2_B_IID=$G2_B_IID --setenv=G2_A_IP=$G2_A_IP --setenv=G2_B_IP=$G2_B_IP --setenv=G2_TOKEN=$G2_TOKEN --setenv=G2_PHASE=$G2_PHASE --setenv=G2_BINARY={peer_binary} /var/lib/g2fix/g2.test -test.run=^TestRootG2Peer$ -test.v -test.timeout={self.peer_minutes}m\n"
            self.require_ssm(peer, peer_script, phase + "-peer-start")
            script = f"set -eu\ncd /var/lib/g2fix\n{exports}\n./g2.test -test.run=^{self.test_name}$ -test.v -test.count=1 -test.timeout={self.test_minutes}m\n"
            try:
                result = self.ssm(runner, script, phase + "-witness", self.witness_timeout)
            finally:
                # Preserve service journals even when Go's test timeout prevents
                # test cleanup. These commands only target the owned pair.
                for iid in (runner, peer):
                    self.require_ssm(iid, "journalctl -u carlos-edge -u carlos-instance-control --no-pager\n",
                                     phase + "-services-" + iid, 60)
            self.require_ssm(peer, "set -eu\nsystemctl stop g2fix-peer || "
                             "test \"$(systemctl show -p LoadState --value g2fix-peer)\" = not-found\n"
                             "journalctl -u g2fix-peer --no-pager\n"
                             "test ! -e /data\ntest ! -e /opt/carlos\n", phase + "-peer-journal")
            log = self.full_log(phase + "-witness")
            peer_log = self.full_log(phase + "-peer-journal")
            if self.args.dry_run:
                print(f"ASSERT {phase}: " + ("nonzero exit AND " + self.mutation_failures[phase] if phase in self.mutation_failures else "Success, exact test PASS, all case evidence, no SKIP"))
            else:
                # SSM truncates inline output. Read the complete, automatically uploaded log.
                verify_environment(log + "\n" + peer_log)
                if "--- PASS: TestRootG2Peer " not in peer_log or "--- FAIL:" in peer_log or "--- SKIP:" in peer_log:
                    raise RuntimeError(f"{phase}: peer fixture or its cleanup failed")
                self.verify(result, log, phase)
            self.manifest["checks"].append(phase)
            self.save()


def main(run_type=Run):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--worktree", required=True)
    parser.add_argument("--evidence-dir", required=True)
    parser.add_argument("--expected-tip", required=True)
    parser.add_argument("--dry-run", action="store_true")
    # No preservation mode: the controller ruling requires cleanup after failure.
    parser.add_argument("--keep-on-fail", choices=("false",), default="false")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9a-f]{40}", args.expected_tip):
        parser.error("--expected-tip requires 40 lowercase hex characters")
    run = run_type(args)
    if not args.dry_run:
        run.evidence.mkdir(mode=0o700, parents=True, exist_ok=False)
    def interrupted(signum, frame):
        raise SystemExit(f"interrupted by {signum}")
    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, interrupted)
    scratch_root = Path(os.environ.get("TMPDIR", str(Path.home() / ".cache")))
    if scratch_root == Path("/tmp") or Path("/tmp") in scratch_root.parents:
        parser.error("scratch must be on disk, not /tmp")
    scratch_root.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="g2fix-", dir=scratch_root) as directory:
        try:
            run.execute(Path(directory))
        finally:
            # A bad MinIO pin must make zero AWS calls, including cleanup.
            if run.cloud_started:
                run.cleanup()
    print("DRY RUN ONLY: zero AWS calls, no acceptance claimed" if args.dry_run else run.pass_line)
    return 0


if __name__ == "__main__":
    sys.exit(main())
