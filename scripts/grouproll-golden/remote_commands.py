"""Write internal/grouproll/testdata/remote-commands.golden.json.

The Go port of the roll tool's box protocol (internal/grouproll/box.go) must
build the same session command, byte for byte, and parse the same framed
output, case for case. This generator asks scripts/region-group-roll.py for
both, so the golden file is the script's own answer, never the Go code's.

Run from the repository root:

    python3 -I scripts/grouproll-golden/remote_commands.py

It makes no AWS call: the session transport is replaced by a function that
returns fixed text.
"""

import importlib.util
import json
from pathlib import Path
import shlex
import sys

ROOT = Path(__file__).resolve().parents[2]
_SPEC = importlib.util.spec_from_file_location("grouproll_golden_roll", ROOT / "scripts" / "region-group-roll.py")
roll = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(roll)

OUT = ROOT / "internal" / "grouproll" / "testdata" / "remote-commands.golden.json"
NONCE = "0123456789abcdef0123456789abcdef"
NONCE2 = "fedcba9876543210fedcba9876543210"
SHA = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
PERMIT = dict(v=1, account="123456789012", region="eu-west-1", group="carlos-dev-g-428",
              iid="i-0123456789abcdef0", boot_id="01234567-89ab-cdef-0123-456789abcdef",
              config_digest="a" * 64, transaction="t6_held-1", phase="mutation", action="apply",
              old_sha256="b" * 64, new_sha256=SHA, expires=1762700000, allow_rollback=True)


def refusal_key(exc):
    keys = [k for k, v in roll.TEXT.items() if v == str(exc)]
    assert len(keys) == 1, (str(exc), keys)
    return keys[0]


def remote_commands():
    cases = [
        ("status", {"verb": "status"}, NONCE),
        ("status_other_nonce", {"verb": "status"}, NONCE2),
        ("prepare", {"verb": "prepare", "sha256": SHA}, NONCE),
        ("permit", {"verb": "permit", "permit": PERMIT}, NONCE),
        ("permit_rollback", {"verb": "permit", "permit": dict(PERMIT, action="rollback", allow_rollback=False,
                                                              expires=0)}, NONCE2),
        ("permit_non_ascii", {"verb": "permit", "permit": dict(PERMIT, boot_id="b\u00e9\u2028\U0001f600\x7f\"\\")},
         NONCE),
        ("revoke", {"verb": "revoke"}, NONCE),
        ("apply", {"verb": "apply"}, NONCE),
        ("rollback", {"verb": "rollback"}, NONCE),
        ("edge_stop", {"verb": "edge-stop"}, NONCE),
    ]
    for tx in ("t6", "witness_1-a", "_lead-", "A_9-" * 20):
        for verb in ("drain", "drain-cancel", "fence-clear"):
            cases.append((verb + "_" + tx[:12], {"verb": verb, "transaction": tx}, NONCE))
    out = []
    for name, a, nonce in cases:
        args = {k: v for k, v in a.items() if k != "verb"}
        out.append(dict(name=name, verb=a["verb"], args=args, nonce=nonce,
                        command=roll.AWS.remote_command(a, nonce)))
    return out


def refusals():
    cases = [
        ("unknown_verb", {"verb": "bogus"}),
        ("empty_verb", {"verb": ""}),
        ("prepare_upper", {"verb": "prepare", "sha256": SHA.upper()}),
        ("prepare_short", {"verb": "prepare", "sha256": SHA[:63]}),
        ("prepare_newline", {"verb": "prepare", "sha256": SHA + "\n"}),
        ("prepare_empty", {"verb": "prepare", "sha256": ""}),
    ]
    for verb in ("drain", "drain-cancel", "fence-clear"):
        for label, tx in (("dash", "-t6"), ("long", "a" * 81), ("empty", ""), ("space", "a b"),
                          ("newline", "t6\n"), ("quote", "t'6"), ("unicode", "t\u00e96")):
            cases.append((verb + "_" + label, {"verb": verb, "transaction": tx}))
    out = []
    for name, a in cases:
        try:
            roll.AWS.remote_command(a, NONCE)
        except roll.Refusal as exc:
            args = {k: v for k, v in a.items() if k != "verb"}
            out.append(dict(name=name, verb=a["verb"], args=args, refusal=refusal_key(exc)))
            continue
        raise AssertionError("not refused: " + name)
    return out


def quotes():
    cases = ["", "a", "abc123", "@%+=:,./-_", "A-Z_a-z.0-9", "a b", "it's", "'", "''", "\"", "$x", "`id`",
             "a\nb", "\t", "-", "x'y'z", "caf\u00e9", "\U0001f600", "a;b", "a|b", "*", "~", "!", "#",
             "back\\slash", "[x]", "{x}", "(x)", "a&b", "<>", "?", "^"]
    return [dict(input=s, output=shlex.quote(s)) for s in cases]


def encodings():
    cases = [PERMIT, {}, [], None, True, False, 0, -1, 9007199254740993, "", "\u00e9", "\U0001f600",
             "\x00\x01\x1f\x7f\b\f\n\r\t\"\\/", "\u2028\u2029", {"b": [1, {"z": None, "a": "x"}], "a": {}},
             {"\u00e9": 1, "e": 2, "Z": 3, "_": 4}, "<>&'"]
    return [dict(value=v, output=roll.encoded(v).decode()) for v in cases]


class Transport(roll.AWS):
    def __init__(self, text):
        super().__init__(dict(group="carlos-dev-g-428", document="CarlosGroupOperator", profile="p", region="r"))
        self.text = text

    def invoke(self, service, verb, args, timeout=15, raw=False, object_body=False):
        assert service == "ssm" and verb == "start-session" and raw
        return self.text


def frame(body, code, nonce=NONCE, nl="\n"):
    return "Starting session with SessionId: op-0123abcd" + nl + nl + nonce + ":BEGIN" + nl + body + nl + \
           nonce + ":END:" + code + nl + nl + "Exiting session with sessionId: op-0123abcd." + nl


def parse_cases():
    status = json.dumps(dict(v=1, iid="i-0123456789abcdef0", boot_id="b", permit=dict(state="absent"),
                             edge=dict(state="known", pid=42, identity="x"), extra=[1, None]))
    pad = '{"pad":"' + "x" * (8192 - 10) + '"}'
    assert len(pad.encode()) == 8192
    big = '{"pad":"' + "\u00e9" * 4091 + '"}'
    assert len(big.encode()) == 8192
    over = '{"pad":"' + "\u00e9" * 4092 + '"}'
    report = '{"v":1,"transaction":"t6","step":"move","result":"ok","fence":"t6","incarnation":"' + "c" * 32 + '"}'
    cases = []

    def add(name, verb, text, nonce=NONCE, **args):
        cases.append((name, dict(verb=verb, **args), text, nonce))

    add("status_ok", "status", frame(status, "0"))
    add("prepare_ok", "prepare", frame(status, "0"), sha256=SHA)
    add("permit_ok", "permit", frame(status, "0"), permit=PERMIT)
    add("fence_clear_ok", "fence-clear", frame(status, "0"), transaction="t6")
    add("status_crlf", "status", frame(status, "0", nl="\r\n"))
    add("status_end_at_eof", "status", "\n" + NONCE + ":BEGIN\n" + status + "\n" + NONCE + ":END:0")
    add("status_end_at_eof_cr", "status", "\n" + NONCE + ":BEGIN\n" + status + "\n" + NONCE + ":END:0\r")
    add("status_end_trailing_text", "status", "\n" + NONCE + ":BEGIN\n" + status + "\n" + NONCE + ":END:0x\n")
    add("status_two_frames", "status", frame(status, "0") + frame(status, "0"))
    add("status_nested_begin", "status", "\n" + NONCE + ":BEGIN\nnoise\n" + NONCE + ":BEGIN\n" + status +
        "\n" + NONCE + ":END:0\n")
    add("status_no_end", "status", "\n" + NONCE + ":BEGIN\n" + status + "\n")
    add("status_no_frame", "status", "Starting session with SessionId: op-1\nexit 77\n")
    add("status_wrong_nonce", "status", frame(status, "0", nonce=NONCE2))
    add("status_exit_1", "status", frame(status, "1"))
    add("status_exit_00", "status", frame(status, "00"))
    add("status_exit_124", "status", frame(status, "124"))
    add("status_exit_77", "status", frame("", "77"))
    add("status_cap", "status", frame(pad, "0"))
    add("status_cap_multibyte", "status", frame(big, "0"))
    add("status_over_cap", "status", frame(pad[:-2] + 'x"}', "0"))
    add("status_over_cap_multibyte", "status", frame(over, "0"))
    add("status_over_cap_bad_json", "status", frame("[" * 9000, "0"))
    add("status_bad_json", "status", frame("{not json", "0"))
    add("status_empty", "status", frame("", "0"))
    add("status_duplicate_key", "status", frame('{"v":1,"v":1}', "0"))
    add("status_nan", "status", frame('{"v":NaN}', "0"))
    add("status_infinity", "status", frame('{"v":-Infinity}', "0"))
    add("status_trailing", "status", frame('{"v":1} {}', "0"))
    add("status_list", "status", frame("[1,2]", "0"))
    add("status_whitespace", "status", frame(" \t" + status + " \r", "0"))
    add("status_multiline_body", "status", frame('{\n"v": 1,\n"a": "b"\n}', "0"))
    add("status_blank_line_before_end", "status", "\n" + NONCE + ":BEGIN\n" + status + "\n\n" + NONCE +
        ":END:0\n")
    for verb in ("revoke", "apply", "rollback"):
        add(verb + "_ok", verb, frame("anything at all", "0"))
        add(verb + "_exit_1", verb, frame("refused", "1"))
        add(verb + "_exit_124", verb, frame("", "124"))
    tx = dict(transaction="t6")
    add("drain_ok", "drain", frame("log line\n" + report, "0"), **tx)
    add("drain_timeout", "drain", frame("partial", "124"), **tx)
    add("drain_timeout_two_frames", "drain", frame("", "124") + frame("", "124"), **tx)
    add("drain_exit_1_no_report", "drain", frame("refused: fence held", "1"), **tx)
    add("drain_exit_2", "drain", frame(report, "2"), **tx)
    add("drain_exit_01", "drain", frame(report, "01"), **tx)
    add("drain_last_report", "drain", frame('{"v":1,"n":1}\n{"v":2,"n":2}\n  {"v":1,"n":3}  \n{"v":1,bad}\n'
                                            '[{"v":1}]\n{"v":1,"n":4,"n":5}\n"{"', "0"), **tx)
    add("drain_crlf", "drain", frame('{"v":1,"n":1}\r\n{"v":1,"n":2}', "1", nl="\r\n"), **tx)
    add("drain_v_true", "drain", frame('{"v":true,"n":1}', "0"), **tx)
    add("drain_v_float", "drain", frame('{"v":1.0,"n":1}', "0"), **tx)
    add("drain_v_string", "drain", frame('{"v":"1","n":1}', "0"), **tx)
    add("drain_v_nan", "drain", frame('{"v":1,"n":NaN}\n{"v":1,"n":2}', "0"), **tx)
    add("drain_unicode_separators", "drain", frame('{"v":1,"n":1}\u2028{"v":1,"n":2}\x1c{"v":1,"n":3}', "0"), **tx)
    add("drain_vt_ff_separators", "drain", frame('{"v":1,"n":1}\x0b{"v":1,"n":2}\x0c{"v":1,"n":4}', "0"), **tx)
    for i, sep in enumerate(("\r", "\x0b", "\x0c", "\x1c", "\x1d", "\x1e", "\x85", "\u2028", "\u2029", "\x1f")):
        # Only a real line break puts the report at the start of a line
        # (\x1f is space to strip but no line break).
        add("drain_separator_%d" % i, "drain", frame('a' + sep + '{"v":1,"n":%d}' % i, "0"), **tx)
    add("drain_nbsp_strip", "drain", frame('\u00a0\u3000{"v":1,"n":7}\u2003', "0"), **tx)
    # The 1 MiB drain cap is pinned in box_test.go (TestParseFramedDrainCap):
    # two copies of a 1 MiB body would make this file too large to review.
    add("drain_two_frames", "drain", frame(report, "0") + frame(report, "0"), **tx)
    add("drain_cancel_ok", "drain-cancel", frame(status, "0"), **tx)
    add("drain_cancel_refused", "drain-cancel", frame("  carlos: the agent did not confirm the stop \n", "1"), **tx)
    add("drain_cancel_refused_long", "drain-cancel",
        frame("\u3000" + "\u00e9" * 300 + "y" * 300 + "\u00e9z\u2003", "1"), **tx)
    add("drain_cancel_refused_ascii_separators", "drain-cancel", frame("\x1f\x1c refused \x1d\x1e", "1"), **tx)
    add("drain_cancel_refused_empty", "drain-cancel", frame("", "1"), **tx)
    add("drain_cancel_exit_2", "drain-cancel", frame(status, "2"), **tx)
    add("drain_cancel_over_cap", "drain-cancel", frame(over, "0"), **tx)
    add("edge_stop_ok", "edge-stop", frame("MainPID=0\nActiveState=inactive", "0"))
    add("edge_stop_crlf_blank", "edge-stop", frame("\r\n  MainPID=0123  \r\n\r\nActiveState=failed\r\n", "0"))
    add("edge_stop_running", "edge-stop", frame("ActiveState=active\nMainPID=4242", "0"))
    add("edge_stop_value_equals", "edge-stop", frame("MainPID=0\nActiveState=a=b", "0"))
    add("edge_stop_empty_state", "edge-stop", frame("MainPID=0\nActiveState=", "0"))
    add("edge_stop_duplicate", "edge-stop", frame("MainPID=0\nMainPID=0\nActiveState=inactive", "0"))
    add("edge_stop_unknown", "edge-stop", frame("MainPID=0\nActiveState=inactive\nSubState=dead", "0"))
    add("edge_stop_missing", "edge-stop", frame("MainPID=0", "0"))
    add("edge_stop_no_equals", "edge-stop", frame("MainPID 0\nActiveState=inactive", "0"))
    add("edge_stop_pid_text", "edge-stop", frame("MainPID=abc\nActiveState=inactive", "0"))
    add("edge_stop_pid_long", "edge-stop", frame("MainPID=12345678901\nActiveState=inactive", "0"))
    add("edge_stop_pid_ten", "edge-stop", frame("MainPID=9999999999\nActiveState=inactive", "0"))
    add("edge_stop_pid_space", "edge-stop", frame("MainPID= 1\nActiveState=inactive", "0"))
    add("edge_stop_pid_unicode_digit", "edge-stop", frame("MainPID=\u0661\nActiveState=inactive", "0"))
    add("edge_stop_key_space", "edge-stop", frame("MainPID =0\nActiveState=inactive", "0"))
    add("edge_stop_exit_1", "edge-stop", frame("MainPID=0\nActiveState=inactive", "1"))
    add("edge_stop_exit_124", "edge-stop", frame("MainPID=0\nActiveState=inactive", "124"))

    out = []
    original = roll.uuid.uuid4
    try:
        for name, a, text, nonce in cases:
            roll.uuid.uuid4 = lambda nonce=nonce: type("U", (), {"hex": nonce})()
            case = dict(name=name, verb=a["verb"], nonce=nonce, text=text)
            try:
                case["result"] = Transport(text).request("session", dict(a, iid="i-0123456789abcdef0"))
            except roll.Uncertain as exc:
                case["uncertain"] = dict(key=refusal_key(exc), details=exc.details)
            except roll.Refusal as exc:
                case["refusal"] = refusal_key(exc)
            out.append(case)
    finally:
        roll.uuid.uuid4 = original
    return out


def main():
    golden = dict(
        comment="Generated by scripts/grouproll-golden/remote_commands.py from scripts/region-group-roll.py. "
                "Do not edit by hand.",
        remote_commands=remote_commands(),
        refusals=refusals(),
        shlex_quote=quotes(),
        encoded=encodings(),
        parse=parse_cases(),
    )
    OUT.write_text(json.dumps(golden, indent=1, sort_keys=True, ensure_ascii=True) + "\n")
    print("wrote", OUT.relative_to(ROOT), file=sys.stderr)


if __name__ == "__main__":
    main()
