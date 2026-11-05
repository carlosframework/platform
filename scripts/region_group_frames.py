"""Build witness commands using the attended operator's existing shell frame."""

import importlib.util
from pathlib import Path
import re
import shlex


_SPEC = importlib.util.spec_from_file_location(
    "region_group_frames_roll", Path(__file__).with_name("region-group-roll.py"))
roll = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(roll)

MAX_BUNDLE_B64 = 60000
TEXT = {
    "nonce": "Use a 32-character lowercase hexadecimal nonce",
    "frame": "The maintenance command frame has changed",
    "bundle": "Use 1 to 60000 base64 characters for the witness bundle",
    "sha256": "Use a 64-character lowercase hexadecimal bundle SHA256 digest",
    "verb": "Use status, disarm, remove, uninstall, arm-fault, arm-pause or fault-now",
    "arguments": "Only arm-fault, arm-pause and fault-now accept identity and duration arguments",
    "iid": "Use an instance ID with 8 or 17 lowercase hexadecimal digits",
    "boot": "Use a lowercase UUID for the boot ID",
    "transaction": "Use 1 to 80 letters, digits, underscores or hyphens for the transaction",
    "minutes": "Use a duration from 1 to 60 minutes without leading zeros",
}


def _check(pattern, value, key):
    if not isinstance(value, str) or re.fullmatch(pattern, value) is None:
        raise ValueError(TEXT[key])


def frame_command(inner, nonce):
    """Reuse the status frame, replacing only its inner command before quoting."""
    _check(r"[0-9a-f]{32}", nonce, "nonce")
    template = roll.AWS.remote_command({"verb": "status"}, nonce)
    script = shlex.split(template)[-1]
    quoted = shlex.quote(script)
    anchor = "/opt/carlos/carlos system group-maintenance status"
    if not template.endswith(quoted) or script.count(anchor) != 1:
        raise ValueError(TEXT["frame"])
    return template[:-len(quoted)] + shlex.quote(script.replace(anchor, inner, 1))


def install_command(bundle_b64, sha256, nonce):
    """Frame the hash-pinned harness installation without executing it."""
    if not isinstance(bundle_b64, str) or not 1 <= len(bundle_b64) <= MAX_BUNDLE_B64:
        raise ValueError(TEXT["bundle"])
    _check(r"[A-Za-z0-9+/=]+", bundle_b64, "bundle")
    _check(r"[0-9a-f]{64}", sha256, "sha256")
    inner = (
        "umask 077 && mkdir -p -m 0700 /run/carlos-p3b2-fault && printf %s " + bundle_b64 +
        " > /run/carlos-p3b2-fault/bundle.b64 && base64 -d /run/carlos-p3b2-fault/bundle.b64"
        " > /run/carlos-p3b2-fault/bundle.tar && [ \"$(sha256sum /run/carlos-p3b2-fault/bundle.tar"
        " | cut -c1-64)\" = " + sha256 +
        " ] && mkdir -p -m 0700 /usr/local/lib/carlos-p3b2-fault"
        " && tar --no-same-owner --no-same-permissions -x -f /run/carlos-p3b2-fault/bundle.tar"
        " -C /usr/local/lib/carlos-p3b2-fault"
        " && /bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh install")
    return frame_command(inner, nonce)


def harness_command(verb, nonce, *, iid=None, boot=None, transaction=None, minutes=None):
    """Frame a harness control command; arm commands require all four fields."""
    inner = "/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh "
    if verb in {"status", "disarm", "remove", "uninstall"}:
        if any(value is not None for value in (iid, boot, transaction, minutes)):
            raise ValueError(TEXT["arguments"])
        return frame_command(inner + verb, nonce)
    if verb not in {"arm-fault", "arm-pause", "fault-now"}:
        raise ValueError(TEXT["verb"])
    _check(r"i-([0-9a-f]{8}|[0-9a-f]{17})", iid, "iid")
    _check(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", boot, "boot")
    _check(r"[A-Za-z0-9_-]{1,80}", transaction, "transaction")
    _check(r"([1-9]|[1-5][0-9]|60)", str(minutes), "minutes")
    return frame_command(inner + verb + " --iid " + iid + " --boot " + boot +
                         " --transaction " + transaction + " --minutes " + str(minutes), nonce)
