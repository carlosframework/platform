import copy
from functools import lru_cache
import json
from pathlib import Path


DIRECTORY = Path(__file__).with_name("testdata") / "region_group_live"
MEMBER = "i-0123456789abcdef0"
PEER = "i-0fedcba9876543210"
BOX = "g-00000000000000000000"
PEER_BOX = "g-11111111111111111111"
NONCE = "0" * 32


@lru_cache(maxsize=None)
def _load(name):
    return json.loads((DIRECTORY / name).read_text())


def load(name):
    return copy.deepcopy(_load(name))


def status():
    return json.loads(frame().splitlines()[1])


def frame():
    return (DIRECTORY / "status-framed-raw.txt").read_text()


def configured(name, config, member, peer):
    group = _load("describe-auto-scaling-groups.json")["AutoScalingGroups"][0]
    replacements = {
        MEMBER: member, PEER: peer,
        "123456789012": config["account"],
        "example-group": config["group"], "example-launch": config["hook"],
        "example": config["deployment"],
        group["AutoScalingGroupARN"]: config["group_arn"],
        **dict(zip(group["TargetGroupARNs"], config["target_groups"])),
    }

    def replace(value):
        if isinstance(value, dict):
            return {k: replace(v) for k, v in value.items()}
        if isinstance(value, list):
            return [replace(v) for v in value]
        return replacements.get(value, value) if isinstance(value, str) else value

    return replace(_load(name))
