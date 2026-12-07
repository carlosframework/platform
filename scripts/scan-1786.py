#!/usr/bin/env python3
"""Read-only scan for discussion #1786: replicas where an L1+ compaction
spans an unproven replication start.

A start that cannot prove continuity logs, from the lease package:

    lease: <db path>: continuity with the last clean close not proven; snapshot 1-<N> written before serving

From then on the replica's L0 at N may be a partial delta, and the start's
snapshot L9 1-N is the only whole copy at N. An L1, L2 or L3 file whose range
has min < N < max merged L0 from before and after N. A restore that takes the
snapshot at N and then that file puts back pages from before the gap.

For each box this script (1) reads host.env's bucket and prefix and the
carlos-edge journal over SSM (journalctl, grep, nothing else), (2) LISTs the
host's replica prefix (s3api list-objects-v2, nothing else), and (3) for each
spanning file greps the box's journal for that host's wakes after the file
was written. It writes nothing, anywhere: no S3 writes, no files on the
boxes, no restarts.

Bucket-only mode (no journals: it covers whatever the bucket still holds,
which retention keeps for about 7 days of L1-L3 and snapshots):

    go build -o "$TMPDIR/ltxpages" ./scripts/ltxpages
    scripts/scan-1786.py --profile <p> --region <r> --bucket-only --bucket <b> --prefix instances
        --ltxpages "$TMPDIR/ltxpages" [--out <file.tsv>]

For each replica directory (a host's root layout, or one g-<n> generation)
it pairs every L1-L3 file F = [a..M] with every snapshot L9 1-N where
a < N < M: the upper bound of exposed files (most are a daily snapshot
inside an hourly L1, which is harmless). For each F it GETs F and the
file ending at a-1 (any level), and checks that F holds every page its
database grew by: pages prev_commit+1 .. F's commit. A gap that grew the
database (a migration that created tables or indexes) fails this check
(verdict BROKEN). A gap that only rewrote existing pages does not, so
"growth-ok" is not an all-clear. Its downloads go to a temporary directory
that is removed afterwards. Still read-only: list-objects-v2 and
get-object, nothing else.

Usage:
    scripts/scan-1786.py --profile <aws profile> --region <r> [--region <r> ...]
        [--instances i-a,i-b]  (default: every SSM-online instance in each region)
        [--out <file.tsv>]     (default: stdout)

Output is tab-separated, one line per finding:
    box  host  N(hex)  snapshot_key  spanning_key  spanning_written  next_snapshot_written  wakes_after
plus a summary on stderr: boxes scanned, "not proven" lines, hosts with a
spanning file. A journal only reaches back to the box's launch (or its
journald retention), so a replaced box's history is not covered.
"""
import argparse
import json
import os
import shlex
import re
import subprocess
import sys
import time

LINE = re.compile(r"lease: (?P<db>\S+): continuity with the last clean close not proven; snapshot 1-(?P<n>[0-9a-f]{16}) written before serving")
HOST = re.compile(r"^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$")
LTX = re.compile(r"/(?P<level>000[0-9])/(?P<min>[0-9a-f]{16})-(?P<max>[0-9a-f]{16})\.ltx$")


def aws(args, profile, region):
    out = subprocess.run(["aws", "--profile", profile, "--region", region, "--output", "json"] + args,
                         capture_output=True, text=True)
    if out.returncode != 0:
        raise RuntimeError(out.stderr.strip())
    return json.loads(out.stdout) if out.stdout.strip() else None


def ssm(profile, region, iid, commands, wait=120):
    cid = aws(["ssm", "send-command", "--instance-ids", iid, "--document-name", "AWS-RunShellScript",
               "--parameters", json.dumps({"commands": commands}), "--comment", "scan-1786 read-only"],
              profile, region)["Command"]["CommandId"]
    deadline = time.time() + wait
    while time.time() < deadline:
        time.sleep(3)
        try:
            inv = aws(["ssm", "get-command-invocation", "--command-id", cid, "--instance-id", iid], profile, region)
        except RuntimeError:
            continue
        if inv["Status"] in ("Success", "Failed", "Cancelled", "TimedOut"):
            return inv["Status"], inv.get("StandardOutputContent", "")
    return "Timeout", ""


def list_keys(profile, region, bucket, prefix):
    keys, token = [], None
    while True:
        args = ["s3api", "list-objects-v2", "--bucket", bucket, "--prefix", prefix]
        if token:
            args += ["--continuation-token", token]
        page = aws(args, profile, region)
        for o in (page or {}).get("Contents", []):
            keys.append((o["Key"], o["LastModified"]))
        token = (page or {}).get("NextContinuationToken")
        if not token:
            return keys


def scan_box(profile, region, iid, out, summary):
    # SSM output is capped (about 24 KB): print the env, then only the
    # matching lines, deduplicated.
    status, text = ssm(profile, region, iid, [
        "hostname",
        "grep -hE '^(CARLOS_HIBERNATE_BUCKET|CARLOS_HIBERNATE_PREFIX)=' /etc/carlos/host.env 2>/dev/null",
        "journalctl -u carlos-edge --no-pager -o short-iso 2>/dev/null | head -1 | cut -c1-25",
        "M=$(journalctl -u carlos-edge --no-pager 2>/dev/null | grep -o 'lease: [^ ]*: continuity with the last clean close not proven; snapshot 1-[0-9a-f]* written before serving' | sort -u)",
        "echo \"COUNT $(printf '%s' \"$M\" | grep -c .)\"",
        "printf '%s\\n' \"$M\"",
        "echo END-OF-SCAN",
    ])
    if status != "Success":
        print(f"{iid}: SSM {status}", file=sys.stderr)
        summary["failed"].append(iid)
        return
    lines = text.splitlines()
    box = lines[0] if lines else iid
    env = dict(l.split("=", 1) for l in lines if l.startswith("CARLOS_HIBERNATE_"))
    bucket, prefix = env.get("CARLOS_HIBERNATE_BUCKET"), env.get("CARLOS_HIBERNATE_PREFIX", "")
    since = next((l for l in lines if re.match(r"^\d{4}-\d\d-\d\d", l)), "?")
    hits = [m for m in (LINE.search(l) for l in lines) if m]
    count = next((int(l.split()[1]) for l in lines if l.startswith("COUNT ")), -1)
    if "END-OF-SCAN" not in lines or count != len(hits):
        # SSM caps a command's output: a cut list is not a complete scan.
        print(f"{iid} ({box}): INCOMPLETE: {len(hits)} of {count} unproven starts read", file=sys.stderr)
        summary["failed"].append(iid + " (incomplete)")
        summary["incomplete"] += 1
    else:
        summary["boxes"] += 1
    summary["lines"] += len(hits)
    print(f"{iid} ({box}): journal from {since}; {len(hits)} unproven starts; bucket {bucket} prefix {prefix!r}", file=sys.stderr)
    if not bucket or not hits:
        return
    seen = set()
    for h in hits:
        db, n = h.group("db"), int(h.group("n"), 16)
        # Both layouts end in <host>.db: /data/instances/<host>/<host>.db
        # and the flat /data/<host>.db.
        host = os.path.basename(db)[: -len(".db")] if db.endswith(".db") else ""
        if not HOST.match(host):
            print(f"{iid}: skipped a line whose database is not a host's: {db!r}", file=sys.stderr)
            continue
        if (host, n) in seen:
            continue
        seen.add((host, n))
        base = f"{prefix.rstrip('/')}/{host}/" if prefix else f"{host}/"
        keys = list_keys(profile, region, bucket, base)
        snap_suffix = f"/0009/{1:016x}-{n:016x}.ltx"
        snaps = [(k, t) for k, t in keys if k.endswith(snap_suffix)]
        for skey, _ in snaps:
            gen_dir = skey[: -len(snap_suffix)]  # the root layout or one g-* generation
            # Only this replica directory's own levels: the root layout and
            # each g-<n> generation are separate replicas.
            def own(k):
                m = LTX.search(k)
                return m if m and k[: m.start()] == gen_dir else None
            later_snaps = sorted(t for k, t in keys if own(k) and own(k).group("level") == "0009"
                                 and int(own(k).group("max"), 16) > n)
            for k, t in keys:
                m = own(k)
                if not m or m.group("level") not in ("0001", "0002", "0003"):
                    continue
                lo, hi = int(m.group("min"), 16), int(m.group("max"), 16)
                if lo < n < hi:
                    nxt = next((s for s in later_snaps if s > t), "none")
                    wakes = wakes_after(profile, region, iid, host, t)
                    print("\t".join([box, host, f"{n:016x}", skey, k, t, nxt, wakes]), file=out, flush=True)
                    summary["spanning"].add(host)


def wakes_after(profile, region, iid, host, since_iso):
    since = since_iso.replace("T", " ").split(".")[0].replace("+00:00", "").rstrip("Z")
    if not HOST.match(host) or not re.match(r"^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$", since):
        return "skipped: unexpected host or time"
    status, text = ssm(profile, region, iid, [
        f"journalctl -u carlos-edge --no-pager -o short-iso --since {shlex.quote(since + ' UTC')} 2>/dev/null"
        f" | grep -F -- {shlex.quote(host)} | grep -E 'woke in|kept local|restored' | cut -c1-200 | head -20",
    ])
    if status != "Success":
        return f"ssm-{status}"
    return " | ".join(l.strip() for l in text.splitlines()) or "none"


def listing_prefix(prefix):
    """The S3 prefix that lists every replica under --prefix: "<prefix>/",
    or "" for the bucket-root layout (<host>/ at the top). Before, an empty
    prefix became "/", which lists nothing, so an unprefixed bucket was
    reported clean without being read (found by Tito)."""
    prefix = prefix.strip("/")
    return prefix + "/" if prefix else ""


def bucket_only(a, out, summary):
    import collections
    import os
    import shutil
    import tempfile
    region = a.region[0]
    keys = list_keys(a.profile, region, a.bucket, listing_prefix(a.prefix))
    dirs = collections.defaultdict(list)
    for k, t in keys:
        m = LTX.search(k)
        if m:
            d = k[: m.start()]
            dirs[d].append((int(m.group("level")), int(m.group("min"), 16), int(m.group("max"), 16), k, t))
    tmp = tempfile.mkdtemp(prefix="scan-1786-", dir=os.environ.get("TMPDIR") or os.path.expanduser("~/.cache"))
    try:
        for d, files in sorted(dirs.items()):
            # Downloads are kept per replica directory only.
            for name in os.listdir(tmp):
                os.remove(os.path.join(tmp, name))
            snaps = [f for f in files if f[0] == 9 and f[1] == 1]
            for lvl, lo, hi, k, t in files:
                if lvl not in (1, 2, 3):
                    continue
                spanned = sorted(n for _, _, n, _, _ in snaps if lo < n < hi)
                if not spanned:
                    continue
                summary["pairs"] += 1
                pred = [f for f in files if f[2] == lo - 1]
                verdict, missing = check_growth(a, region, tmp, k, lo, pred)
                if verdict == "BROKEN":
                    summary["spanning"].add(d)
                print("\t".join([a.bucket, d, ",".join(f"{n:016x}" for n in spanned), k, t, verdict, str(missing)]), file=out, flush=True)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def get(a, region, tmp, key):
    local = os.path.join(tmp, key.replace("/", "_"))
    if not os.path.exists(local):
        aws(["s3api", "get-object", "--bucket", a.bucket, "--key", key, local], a.profile, region)
    return local


def ltxpages(a, path):
    out = subprocess.run([a.ltxpages, path], capture_output=True, text=True)
    if out.returncode != 0:
        raise RuntimeError(out.stderr.strip())
    f = out.stdout.split()
    commit, page_size = int(f[3]), int(f[4])
    pages = set(int(p) for p in f[6].split(",")) if len(f) > 6 and f[6] else set()
    return commit, page_size, pages


def check_growth(a, region, tmp, key, lo, pred):
    import os
    try:
        commit, page_size, pages = ltxpages(a, get(a, region, tmp, key))
        if lo == 1:
            prev = 0
        elif pred:
            # Any file ending at lo-1 gives the database's size there.
            prev, _, _ = ltxpages(a, get(a, region, tmp, sorted(pred)[0][3]))
        else:
            return "no-predecessor", 0
        lock = 1073741824 // page_size + 1
        missing = [p for p in range(prev + 1, commit + 1) if p != lock and p not in pages]
        return ("BROKEN" if missing else "growth-ok"), len(missing)
    except RuntimeError as e:
        return f"error: {e}", 0


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--profile", required=True)
    ap.add_argument("--region", action="append", required=True)
    ap.add_argument("--instances", default="")
    ap.add_argument("--out", default="-")
    ap.add_argument("--bucket-only", action="store_true")
    ap.add_argument("--bucket")
    ap.add_argument("--prefix", default="instances")
    ap.add_argument("--ltxpages")
    a = ap.parse_args()
    out = sys.stdout if a.out == "-" else open(a.out, "w")
    if a.bucket_only:
        if not a.bucket or not a.ltxpages:
            ap.error("--bucket-only needs --bucket and --ltxpages")
        summary = {"pairs": 0, "spanning": set()}
        print("\t".join(["bucket", "replica_dir", "snapshot_N", "spanning_key", "spanning_written", "verdict", "missing_pages"]), file=out)
        bucket_only(a, out, summary)
        print(f"SUMMARY bucket={a.bucket} spanning_pairs={summary['pairs']} broken_dirs={len(summary['spanning'])} {sorted(summary['spanning'])}", file=sys.stderr)
        return
    print("\t".join(["box", "host", "N", "snapshot_key", "spanning_key", "spanning_written", "next_snapshot_written", "wakes_after"]), file=out)
    summary = {"boxes": 0, "incomplete": 0, "lines": 0, "spanning": set(), "failed": []}
    for region in a.region:
        if a.instances:
            iids = a.instances.split(",")
        else:
            info = aws(["ssm", "describe-instance-information"], a.profile, region)
            iids = [i["InstanceId"] for i in info["InstanceInformationList"] if i["PingStatus"] == "Online"]
        for iid in iids:
            try:
                scan_box(a.profile, region, iid, out, summary)
            except RuntimeError as e:
                print(f"{iid}: {e}", file=sys.stderr)
                summary["failed"].append(iid)
    print(f"SUMMARY boxes_complete={summary['boxes']} boxes_incomplete={summary['incomplete']} unproven_lines={summary['lines']} "
          f"hosts_with_spanning_file={len(summary['spanning'])} {sorted(summary['spanning'])} "
          f"failed={summary['failed']}", file=sys.stderr)


if __name__ == "__main__":
    main()
