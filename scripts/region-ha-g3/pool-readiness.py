#!/usr/bin/env python3
# Copy pass pending after review: TEXT, REASONS and argparse help below.
"""Read-only, operator-run host facts for region HA spec section 13 precondition 3."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


TEXT = {
    "scope": "Only the named accounts were read.",
    "summary": "Reports observations for hosts in the named pool.",
    "proxy": "A clean release marker and a complete version 2 file list stand in for files_published_at.",
    "read_only": "Only list-objects-v2 and get-object are allowed.",
}
REASONS = {
    "socket_non_hibernating": "This socket instance cannot hibernate.",
    "lock_absent": "No lock was found. A lock is required to confirm a clean release.",
    "lock_old_format": "The lock is not a recognized release marker or owner record with an instance ID.",
    "marker_unclean": "The last release marker shows that publishing did not finish.",
    "awake": "The HA owner lease is still valid. Run this diagnostic again when the host is asleep.",
    "lock_expired_unreleased": "The HA owner lease expired without a release marker. The release may be unpaid or another process may still hold it.",
    "lock_invalid": "The lock is not a valid lease or release marker.",
    "no_replica": "No replica was found for this host.",
    "files_incomplete": "The files list is missing, unreadable, unsupported or incomplete.",
    "record_invalid": "The instance record has invalid field types.",
    "record_identity_mismatch": "The instance record identity does not match its key.",
    "read_error": "A required read failed or returned an invalid listing. Readiness is unknown.",
    "no_hosts": "No host in the named accounts matched the pool and placement.",
}
UNKNOWN = {"awake", "lock_invalid", "record_invalid", "record_identity_mismatch", "read_error"}
OWNER = re.compile(r"box/v1;ref=[^;=]+;(?:iid=(?P<iid>[^;=]+);)?pid=(?P<pid>[1-9][0-9]*);ha=1")
RFC3339 = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})")
REPLICA = re.compile(r"000[0-9]/([0-9a-f]{16})-([0-9a-f]{16})\.ltx")


class ReadError(Exception):
    pass


def decode(body):
    value = json.loads(body)
    if not isinstance(value, dict):
        raise ValueError()
    return value


class AWSRunner:
    """The only process boundary; tests inject a runner with the same signature."""

    def __init__(self, profile, aws_region):
        self.profile, self.aws_region = profile, aws_region

    def __call__(self, verb, *, bucket, key=None, prefix=None, delimiter=None,
                 max_keys=None, continuation_token=None):
        if verb not in {"list-objects-v2", "get-object"}:
            raise ValueError(TEXT["read_only"])
        command = ["aws", "--profile", self.profile, "--region", self.aws_region,
                   "--output", "json", "--no-cli-pager", "--no-paginate",
                   "--cli-connect-timeout", "2", "--cli-read-timeout", "10",
                   "s3api", verb, "--bucket", bucket]
        for name, value in (("key", key), ("prefix", prefix), ("delimiter", delimiter),
                            ("max-keys", max_keys), ("continuation-token", continuation_token)):
            if value is not None:
                command.extend(["--" + name, str(value)])
        env = dict(os.environ, AWS_MAX_ATTEMPTS="1", AWS_RETRY_MODE="standard", AWS_PAGER="")
        for name in list(env):
            if name.startswith("AWS_ENDPOINT_URL") or name in {
                    "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
                    "AWS_SECURITY_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"}:
                del env[name]
        base = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        try:
            Path(base).mkdir(parents=True, exist_ok=True)
            with tempfile.TemporaryDirectory(prefix="pool-readiness-", dir=base) as scratch:
                target = Path(scratch) / "object"
                if verb == "get-object":
                    command.append(str(target))
                result = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True,
                                        env=env, timeout=20, check=False)
                if result.returncode:
                    # NoSuchBucket, access denial and transport errors are not absence.
                    if verb == "get-object" and b"(NoSuchKey)" in result.stderr:
                        return None
                    raise ReadError()
                if verb == "get-object":
                    return target.read_bytes()
                return decode(result.stdout)
        except (OSError, subprocess.SubprocessError, ValueError) as exc:
            raise ReadError() from exc


class Reads:
    def __init__(self, runner):
        self.runner = runner
        self.counts = {"list": 0, "get": 0}

    def get(self, bucket, key):
        self.counts["get"] += 1
        return self.runner("get-object", bucket=bucket, key=key)

    def pages(self, bucket, prefix, delimiter=None, max_keys=1000):
        token = None
        seen = set()
        while True:
            self.counts["list"] += 1
            page = self.runner("list-objects-v2", bucket=bucket, prefix=prefix,
                               delimiter=delimiter, max_keys=max_keys, continuation_token=token)
            if not isinstance(page, dict) or type(page.get("IsTruncated", False)) is not bool:
                raise ReadError()
            for collection, field in (("Contents", "Key"), ("CommonPrefixes", "Prefix")):
                items = page.get(collection, [])
                if not isinstance(items, list):
                    raise ReadError()
                for item in items:
                    value = item.get(field) if isinstance(item, dict) else None
                    if not isinstance(value, str) or not value.startswith(prefix):
                        raise ReadError()
            next_token = page.get("NextContinuationToken")
            if page.get("IsTruncated"):
                if not isinstance(next_token, str) or not next_token or next_token in seen:
                    raise ReadError()
                seen.add(next_token)
            yield page
            if not page.get("IsTruncated"):
                return
            token = next_token


def timestamp(value):
    if not isinstance(value, str) or not RFC3339.fullmatch(value):
        raise ValueError()
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.year == 1:
        raise ValueError()
    return parsed


def lock_observation(state, generation=None, expires_at=None):
    return {"state": state, "generation": generation, "expires_at": expires_at}


def classify_lock(body, now):
    if body is None:
        return lock_observation("lock_absent")
    try:
        lock = decode(body)
        expires = timestamp(lock.get("expires_at"))
        owner = lock.get("owner", "")
        generation = lock.get("generation", 0)
        if (not isinstance(owner, str) or type(generation) is not int
                or not -(2 ** 63) <= generation < 2 ** 63):
            raise ValueError()
        # Storage generations: a held lock may carry carlos_generation, and
        # a release marker keeps its record in carlos_release_g instead of
        # carlos_release (owner ending ;gen=1). A generations field that
        # cannot be read is invalid, never absent, as hafresh.DecodeLock.
        if "carlos_generation" in lock and (not isinstance(lock["carlos_generation"], str)
                                            or not lock["carlos_generation"]):
            raise ValueError()
        gen = "carlos_release_g" in lock
        if gen and "carlos_release" in lock:
            raise ValueError()
        release = lock.get("carlos_release_g" if gen else "carlos_release")
        if gen or release is not None or owner.startswith("released/v1;"):
            if (not isinstance(release, dict) or type(release.get("v")) is not int
                    or release["v"] != 1 or type(release.get("clean")) is not bool):
                raise ValueError()
            for field in ("box", "iid", "lifetime", "files_gen"):
                if not isinstance(release.get(field, ""), str):
                    raise ValueError()
            txid = release.get("txid", 0)
            if type(txid) is not int or not 0 <= txid < 2 ** 64:
                raise ValueError()
            timestamp(release.get("at"))
            state = "marker_clean" if release["clean"] else "marker_unclean"
        else:
            parsed = OWNER.fullmatch(owner)
            if (parsed is None or not parsed.group("iid")
                    or len(parsed.group("pid")) > 19 or int(parsed.group("pid")) >= 2 ** 63):
                state = "lock_old_format"
            elif expires > now:
                state = "awake"
            else:
                state = "lock_expired_unreleased"
        # No box identities or raw objects are printed.
        return lock_observation(state, lock.get("generation"), lock["expires_at"])
    except (ValueError, TypeError, UnicodeError):
        return lock_observation("lock_invalid")


def complete_files(body):
    try:
        manifest = decode(body)
        if type(manifest.get("v")) is not int or manifest["v"] != 2:
            return False
        for field in ("entries", "platform"):
            items = manifest.get(field)
            if items is None:
                items = {}
            if not isinstance(items, dict):
                return False
            for entry in items.values():
                if not isinstance(entry, dict):
                    return False
                torn, skipped = entry.get("torn", False), entry.get("skipped", "")
                if type(torn) is not bool or not isinstance(skipped, str) or torn or skipped:
                    return False
        return True
    except (ValueError, TypeError, UnicodeError):
        return False


def record_valid(record):
    # DecodeRecord decodes Schema as a Go int; rootrecord.go:78 requires version 1.
    if type(record.get("schema")) is not int or record["schema"] != 1:
        return False
    for field in ("host", "account", "app", "pool", "region", "kind", "addr", "runtime"):
        if field in record and not isinstance(record[field], str):
            return False
    for field in ("ha", "hibernate"):
        if field in record and record[field] is not None and type(record[field]) is not bool:
            return False
    addrs = record.get("addrs")
    return addrs is None or (isinstance(addrs, list) and all(isinstance(a, str) for a in addrs))


def socket_non_hibernating(record):
    socket = ((record.get("kind") or "instance") == "instance"
              and not record.get("addrs") and not record.get("addr"))
    hibernate = record.get("hibernate")
    if hibernate is None:
        hibernate = socket
    return socket and not record.get("runtime") and not hibernate


def has_replica(reads, bucket, prefix):
    # litestream v0.5.14 s3/replica_client.go:702-703,1392 uses <path>/<level>/<txids>.ltx.
    # lease/endpoint.go:144-146 passes HibernatePrefix straight through, without ltx/.
    # %04x levels 0 through SnapshotLevel (9, compaction_level.go:9) share 000.
    # This is their narrowest common prefix and excludes files/, lock.json and ltx/.
    # Probe one key at a time, stopping at the first valid replica.
    for page in reads.pages(bucket, prefix + "000", max_keys=1):
        for item in page.get("Contents", []):
            match = REPLICA.fullmatch(item["Key"][len(prefix):])
            if match and 0 < int(match[1], 16) <= int(match[2], 16):
                return True
    return False


def verdict(codes):
    if any(code in UNKNOWN for code in codes):
        return "unknown"
    return "not_ready" if codes else "ready"


def reasons(codes):
    return [{"code": code, "description": REASONS[code]} for code in dict.fromkeys(codes)]


def inspect_record(args, reads, key, account, app, now):
    start = dict(reads.counts)
    host = key.rsplit("/", 1)[-1][:-5]
    row = {"type": "host", "host": host, "account": account, "app": app, "pool": args.pool,
           "lock": lock_observation("not_read")}
    codes = []
    try:
        record = decode(reads.get(args.deployment_bucket, key))
        if not record_valid(record):
            codes.append("record_invalid")
        elif (record.get("host"), record.get("account"), record.get("app")) != (host, account, app):
            codes.append("record_identity_mismatch")
        # server.go:598-610 and seedmove.go:33-40: home records store region "".
        # No console home-code mapping is available here; callers select home with "".
        # An omitted region also decodes to the empty Go string.
        elif (record.get("ha") is not True or record.get("pool") != args.pool
              or record.get("region", "") != args.placement):
            return None
    except ReadError:
        codes.append("read_error")
    except (ValueError, TypeError, UnicodeError):
        codes.append("record_invalid")
    if not codes:
        if socket_non_hibernating(record):
            codes.append("socket_non_hibernating")
        prefix = args.prefix + "/" + host + "/"
        try:
            row["lock"] = classify_lock(reads.get(args.data_bucket, prefix + "lock.json"), now)
            if row["lock"]["state"] != "marker_clean":
                codes.append(row["lock"]["state"])
        except ReadError:
            row["lock"] = lock_observation("read_error")
            codes.append("read_error")
        try:
            if not has_replica(reads, args.data_bucket, prefix):
                codes.append("no_replica")
        except ReadError:
            codes.append("read_error")
        try:
            if not complete_files(reads.get(args.data_bucket, prefix + "files/0/manifest.json")):
                codes.append("files_incomplete")
        except ReadError:
            codes.append("read_error")
    row.update(verdict=verdict(codes), reasons=reasons(codes),
               reads={kind: reads.counts[kind] - start[kind] for kind in start})
    return row


def segment(value):
    if not value or value in {".", ".."} or any(c in value for c in "/\\\x00") or value.startswith("-"):
        raise argparse.ArgumentTypeError("Use a nonempty path segment.")
    return value


def placement(value):
    if re.fullmatch(r"[a-z]{2}-[a-z]+-[0-9]", value):
        raise argparse.ArgumentTypeError(
            "Use a placement code such as ie, or an empty string for home. "
            "Pass the AWS region with --aws-region.")
    # provision.go:877 regionPoolRe, including the stored home-region value "".
    if not re.fullmatch(r"[a-z0-9-]{0,16}", value):
        raise argparse.ArgumentTypeError(
            "Use up to 16 lowercase letters, digits or hyphens, or an empty string for home.")
    return value


def parse_args(argv):
    parser = argparse.ArgumentParser(description=TEXT["summary"])
    for name in ("profile", "aws-region", "deployment-bucket", "data-bucket", "pool"):
        parser.add_argument("--" + name, required=True, type=segment)
    parser.add_argument("--placement", required=True, type=placement,
                        help="Match this placement code exactly; use an empty string for home.")
    parser.add_argument("--account", required=True, action="append", type=segment,
                        help="Read this account only; repeat for more accounts.")
    parser.add_argument("--prefix", default="instances", help="Use this data bucket prefix.")
    parser.add_argument("--strict", action="store_true", help="Return 1 unless readiness is established.")
    args = parser.parse_args(argv)
    try:
        for part in args.prefix.split("/"):
            segment(part)
    except argparse.ArgumentTypeError as exc:
        parser.error(str(exc))
    args.account = list(dict.fromkeys(args.account))
    return args


def main(argv=None, *, runner=None, now=None, out=None):
    args = parse_args(argv)
    out = sys.stdout if out is None else out
    now = datetime.now(timezone.utc) if now is None else now
    reads = Reads(AWSRunner(args.profile, args.aws_region) if runner is None else runner)
    totals = {"hosts": 0, "ready": 0, "not_ready": 0, "unknown": 0}
    errors = []
    seen_apps, seen_keys = set(), set()
    for account in args.account:
        account_prefix = f"apps/{account}/"
        try:
            for page in reads.pages(args.deployment_bucket, account_prefix, "/"):
                for item in page.get("CommonPrefixes", []):
                    app_prefix = item["Prefix"]
                    app = app_prefix[len(account_prefix):].removesuffix("/")
                    try:
                        segment(app)
                    except argparse.ArgumentTypeError:
                        raise ReadError() from None
                    if not app_prefix.endswith("/"):
                        raise ReadError()
                    if app_prefix in seen_apps:
                        continue
                    seen_apps.add(app_prefix)
                    instance_prefix = app_prefix + "instances/"
                    try:
                        for objects in reads.pages(args.deployment_bucket, instance_prefix):
                            for obj in objects.get("Contents", []):
                                key = obj["Key"]
                                suffix = key[len(instance_prefix):]
                                # provision.recordHosts (provision.go:3045-3059) skips
                                # nested keys, non-JSON keys and empty host names.
                                if "/" in suffix or not suffix.endswith(".json") or suffix == ".json":
                                    continue
                                try:
                                    segment(suffix[:-5])
                                except argparse.ArgumentTypeError:
                                    raise ReadError() from None
                                if key in seen_keys:
                                    continue
                                seen_keys.add(key)
                                row = inspect_record(args, reads, key, account, app, now)
                                if row is not None:
                                    totals["hosts"] += 1
                                    totals[row["verdict"]] += 1
                                    print(json.dumps(row, sort_keys=True), file=out)
                    except ReadError:
                        errors.append("read_error")
        except ReadError:
            errors.append("read_error")
    if totals["hosts"] == 0:
        errors.append("no_hosts")
    state = "unknown" if errors or totals["unknown"] else "not_ready" if totals["not_ready"] else "ready"
    summary = {"type": "summary", "pool": args.pool, "aws_region": args.aws_region,
               "placement": args.placement, "accounts": args.account,
               "description": TEXT["summary"] + " " + TEXT["scope"],
               "files_published_at_proxy": TEXT["proxy"], "totals": totals, "verdict": state,
               "reasons": reasons(errors), "reads": reads.counts,
               "request_count": sum(reads.counts.values())}
    print(json.dumps(summary, sort_keys=True), file=out)
    return 1 if args.strict and state != "ready" else 0


if __name__ == "__main__":
    sys.exit(main())
