"""Offline acceptance and refusal witnesses for the approved session grammar."""

import base64
import json
import os
from pathlib import Path
import random
import re
import shlex
import string
import subprocess
import unittest
from unittest.mock import patch

from scripts import region_group_frames as frames


MODULE = Path(__file__).resolve().parents[1] / "infra/modules/region-group-operator-document"
SHA = "a" * 64
NONCE = "b" * 32
STATUS = "/opt/carlos/carlos system group-maintenance status"
ARM = dict(iid="i-0123456789abcdef0", boot="01234567-89ab-cdef-0123-456789abcdef",
           transaction="witness_1-a", minutes=35)


def pattern(sha256=None):
    tool = (MODULE / "tool-pattern.txt").read_text().strip()
    if sha256 is None:
        return re.compile("^" + tool + "$")
    harness = (MODULE / "harness-pattern.txt").read_text().strip().replace("HARNESS_SHA256", sha256)
    return re.compile("^(" + tool + "|" + harness + ")$")


# With GROUPROLL_GO_REMOTE_COMMAND naming the Go builder's shim
# (internal/grouproll/testdata/remotecommand), every command these witnesses
# frame comes from `carlos system group`'s builder instead of the script's
# (internal/provision TestRegionGroupDocumentGoBuilder).
GO_REMOTE_COMMAND = os.environ.get("GROUPROLL_GO_REMOTE_COMMAND")
_go_builder = None


def go_remote_command(args, nonce):
    request = json.dumps(dict(args, nonce=nonce)).encode()
    done = subprocess.run([GO_REMOTE_COMMAND], input=request, capture_output=True, timeout=30)
    if done.returncode == 3:
        raise frames.roll.Refusal(done.stderr.decode().strip())
    if done.returncode != 0:
        raise RuntimeError(done.stderr.decode())
    return done.stdout.decode()


def setUpModule():
    global _go_builder
    if GO_REMOTE_COMMAND:
        _go_builder = patch.object(frames.roll.AWS, "remote_command", staticmethod(go_remote_command))
        _go_builder.start()


def tearDownModule():
    if _go_builder is not None:
        _go_builder.stop()


PEERS = "--peers=adi,g-0123456789abcdef0,box.b_1"


def with_peers(command, peers=None):
    """The group verb's drain: the plain drain command with its acknowledgement list."""
    flag = PEERS if peers is None else "--peers=" + peers
    out = command.replace("group-maintenance drain ", "group-maintenance drain " + flag + " ", 1)
    assert out != command
    return out


def drain_command(transaction, peers=None):
    """A drain with its acknowledgement list, from whichever builder is under test.
    The Go builder takes the list itself; the script has none, so it is added."""
    if GO_REMOTE_COMMAND:
        listed = PEERS[len("--peers="):] if peers is None else peers
        return go_remote_command(dict(verb="drain", transaction=transaction,
                                      peers=listed.split(",") if listed else []), NONCE)
    return with_peers(frames.roll.AWS.remote_command(dict(verb="drain", transaction=transaction), NONCE), peers)


class DocumentPatternTests(unittest.TestCase):
    def setUp(self):
        self.tool = pattern()
        self.harness = pattern(SHA)

    def assertAccepted(self, command, harness=False):
        self.assertIsNotNone((self.harness if harness else self.tool).fullmatch(command), command[:200])

    def assertRefused(self, command, harness=True):
        self.assertIsNone((self.harness if harness else self.tool).fullmatch(command), command[:200])

    def test_every_real_tool_form(self):
        rng = random.Random(3512)
        for _ in range(40):
            nonce = "".join(rng.choices("0123456789abcdef", k=32))
            sha = "".join(rng.choices("0123456789abcdef", k=64))
            for verb in ("status", "prepare", "permit", "revoke", "apply", "rollback"):
                permit = dict(v=1, transaction="witness-1", iid=ARM["iid"], boot_id=ARM["boot"],
                              action="apply", old_sha256=SHA, new_sha256=sha, phase="mutation")
                command = frames.roll.AWS.remote_command(dict(verb=verb, sha256=sha, permit=permit), nonce)
                with self.subTest(verb=verb, nonce=nonce):
                    self.assertAccepted(command)
                    self.assertAccepted(command, harness=True)

    def test_planned_handover_forms(self):
        # Region HA section 25: drain, fence-clear and the edge stop the group
        # verb sends for replace, remove and the drained roll. The drain now
        # carries the verb's acknowledgement list (--peers=, held-floor-capability);
        # the superseded script's plain "drain <txn>" is refused by the document,
        # as a member on this release would refuse it without a list.
        for transaction in ("a", "t6_held-1", "A_9-" * 20):
            for verb in ("drain", "drain-cancel", "fence-clear"):
                with self.subTest(verb=verb, transaction=transaction):
                    if verb == "drain":
                        if GO_REMOTE_COMMAND:
                            # The Go builder refuses a drain without its list.
                            with self.assertRaises(frames.roll.Refusal):
                                frames.roll.AWS.remote_command(dict(verb=verb, transaction=transaction), NONCE)
                        else:
                            plain = frames.roll.AWS.remote_command(dict(verb=verb, transaction=transaction), NONCE)
                            self.assertRefused(plain)
                            self.assertRefused(plain, harness=True)
                        command = drain_command(transaction)
                    else:
                        command = frames.roll.AWS.remote_command(dict(verb=verb, transaction=transaction), NONCE)
                    self.assertAccepted(command)
                    self.assertAccepted(command, harness=True)
        self.assertAccepted(frames.roll.AWS.remote_command({"verb": "edge-stop"}, NONCE))
        drain = drain_command("t6")
        self.assertAccepted(drain_command("t6", ""))
        D = PEERS + " t6"
        clear = frames.roll.AWS.remote_command(dict(verb="fence-clear", transaction="t6"), NONCE)
        cancel = frames.roll.AWS.remote_command(dict(verb="drain-cancel", transaction="t6"), NONCE)
        stop = frames.roll.AWS.remote_command({"verb": "edge-stop"}, NONCE)
        bad = {
            "leading dash": drain.replace(D, PEERS + " -t6"),
            "cancel without bound": drain.replace(
                "/usr/bin/timeout --signal=TERM --kill-after=30s 3600s /opt/carlos/carlos system group-maintenance drain " + D,
                "/opt/carlos/carlos system group-maintenance drain --cancel t6 && " + STATUS),
            "cancel under the drain bound": drain.replace(D, "--cancel t6 && " + STATUS),
            "cancel without status": cancel.replace(" && " + STATUS, ""),
            "cancel dash": cancel.replace("--cancel t6", "--cancel -t6"),
            "cancel two transactions": cancel.replace("--cancel t6", "--cancel t6 t7"),
            "two transactions": drain.replace(D, D + " t7"),
            "long transaction": drain.replace(D, PEERS + " " + "a" * 81),
            "peers with a space": drain.replace(PEERS, "--peers=adi box-b"),
            "peers with a quote": drain.replace(PEERS, "--peers=adi'b"),
            "peers with a dollar": drain.replace(PEERS, "--peers=adi$(id)"),
            "peers with a semicolon": drain.replace(PEERS, "--peers=adi;id"),
            "peers flag after the transaction": drain.replace(D, "t6 " + PEERS),
            "no peers flag": drain.replace(PEERS + " ", ""),
            "drain without timeout": drain.replace("/usr/bin/timeout --signal=TERM --kill-after=30s 3600s ", ""),
            "drain longer bound": drain.replace("3600s", "3601s"),
            "fence-clear without status": clear.replace(" && " + STATUS, ""),
            "fence-clear dash": clear.replace("fence-clear t6", "fence-clear -t6"),
            "stop another unit": stop.replace("stop carlos-edge.service", "stop sshd.service"),
            "start the edge": stop.replace("stop carlos-edge.service", "start carlos-edge.service"),
            "stop without bound": stop.replace("/usr/bin/timeout --signal=TERM --kill-after=10s 120s ", ""),
            "unescaped dot": stop.replace("carlos-edge.service;", "carlos-edgexservice;"),
            "other property": stop.replace("--property=ActiveState", "--property=Environment"),
        }
        for addition in ("; id", " && id", " | sh"):
            bad["drain " + repr(addition)] = drain.replace(D, D + addition)
            bad["stop " + repr(addition)] = stop.replace("carlos-edge.service)", "carlos-edge.service" + addition + ")")
        for label, command in bad.items():
            with self.subTest(case=label):
                self.assertRefused(command)

    def test_permit_payload_edges(self):
        payloads = [{}, {"x": ""}, {"x": "a"}, {"x": "ab"}, {"x": "abc"},
                    {"x": "'\" ; & | $ ` ( ) < > \n\r\\\x00"}, {"x": "\u2603"},
                    {"x": "z" * 45000}]
        for payload in payloads:
            command = frames.roll.AWS.remote_command(dict(verb="permit", permit=payload), NONCE)
            self.assertAccepted(command)
            self.assertLess(len(command), 65535)

    def test_frame_is_the_real_tool_frame(self):
        for nonce in (NONCE, "0" * 32, "1234567890abcdef" * 2):
            expected = frames.roll.AWS.remote_command({"verb": "status"}, nonce)
            self.assertEqual(frames.frame_command(STATUS, nonce), expected)
            inner = "/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh status"
            actual = frames.harness_command("status", nonce)
            self.assertEqual(actual.replace(inner, STATUS), expected)
        # Re-quoting must preserve embedded quotes instead of opening another shell word.
        inner = "printf '%s' 'test'"
        framed = frames.frame_command(inner, NONCE)
        self.assertEqual(len(shlex.split(framed)), 7)
        self.assertIn("(" + inner + "); result=$?;", shlex.split(framed)[-1])

    def test_all_harness_verbs_and_bounds(self):
        for verb in ("status", "disarm", "remove", "uninstall"):
            self.assertAccepted(frames.harness_command(verb, NONCE), harness=True)
        for verb in ("arm-fault", "arm-pause", "fault-now"):
            for iid in ("i-01234567", ARM["iid"]):
                for minutes in (1, 9, 10, 35, 59, 60):
                    for transaction in ("a", "A_9-" * 20):
                        args = dict(ARM, iid=iid, minutes=minutes, transaction=transaction)
                        self.assertAccepted(frames.harness_command(verb, NONCE, **args), harness=True)
        rng = random.Random(60000)
        for size in (1, 4, 999, 1000, 1001, 1999, 2000, 2001, 59999, 60000):
            payload = "".join(rng.choices(string.ascii_letters + string.digits + "+/=", k=size))
            command = frames.install_command(payload, SHA, NONCE)
            self.assertAccepted(command, harness=True)
            self.assertLessEqual(len(command), 65535)

    def test_harness_is_disabled_by_default(self):
        commands = [frames.install_command("YQ==", SHA, NONCE)]
        commands += [frames.harness_command(v, NONCE) for v in ("status", "disarm", "remove", "uninstall")]
        commands += [frames.harness_command(v, NONCE, **ARM) for v in ("arm-fault", "arm-pause", "fault-now")]
        for command in commands:
            self.assertRefused(command, harness=False)

    def test_duration_bound_refused_by_helper_and_document(self):
        for verb in ("arm-fault", "arm-pause", "fault-now"):
            command = frames.harness_command(verb, NONCE, **ARM)
            for minutes in (0, 61, 99, 350, 999):
                with self.subTest(verb=verb, minutes=minutes):
                    with self.assertRaises(ValueError):
                        frames.harness_command(verb, NONCE, **dict(ARM, minutes=minutes))
                    self.assertRefused(command.replace("--minutes 35", "--minutes " + str(minutes)))

    def test_tool_refusals(self):
        status = frames.roll.AWS.remote_command({"verb": "status"}, NONCE)
        prepare = frames.roll.AWS.remote_command(dict(verb="prepare", sha256=SHA), NONCE)
        apply = frames.roll.AWS.remote_command({"verb": "apply"}, NONCE)
        permit = frames.roll.AWS.remote_command(dict(verb="permit", permit={"v": 1}), NONCE)
        payload = base64.b64encode(frames.roll.encoded({"v": 1})).decode()
        timeout = "/usr/bin/timeout --signal=TERM --kill-after=30s 900s "
        bad = {
            "unframed": STATUS,
            "binary": status.replace("/opt/carlos/carlos", "/bin/id"),
            "path": status.replace("/opt/carlos/carlos", "/tmp/carlos"),
            "bare apply": frames.frame_command("/opt/carlos/carlos system apply", NONCE),
            "no env isolation": status.replace("env -i ", "env "),
            "extra variable": status.replace("env -i ", "env -i X=1 "),
            "different path": status.replace("PATH=/usr/sbin:/usr/bin:/sbin:/bin", "PATH=/tmp:/usr/bin"),
            "different home": status.replace("HOME=/root", "HOME=/tmp"),
            "bash": status.replace("/bin/sh -c", "/bin/bash -c"),
            "short nonce": status.replace(NONCE, "a" * 31),
            "long nonce": status.replace(NONCE, "a" * 33),
            "uppercase nonce": status.replace(NONCE, "B" * 32),
            "bad end nonce": status.replace(NONCE + ":END", "a" * 31 + ":END"),
            "upper sha": prepare.replace(SHA, "A" * 64),
            "short sha": prepare.replace(SHA, "a" * 63),
            "long sha": prepare.replace(SHA, "a" * 65),
            "permit quote": permit.replace(payload, payload + "'"),
            "permit space": permit.replace(payload, payload + " "),
            "empty permit": permit.replace(payload, ""),
            "no timeout": apply.replace(timeout, ""),
            "different timeout": apply.replace("900s", "901s"),
            "different signal": apply.replace("signal=TERM", "signal=KILL"),
            "different kill delay": apply.replace("30s", "31s"),
            "root guard removed": status.replace('[ "$(id -u)" = 0 ] || exit 77; ', ""),
            "root guard inverted": status.replace('" = 0 ]', '" = 1 ]'),
            "end status changed": status.replace('"$result"', '"0"'),
            "permit without status": permit.replace(" && " + STATUS, ""),
        }
        for addition in ("; id", " && id", " | sh", " $(id)", " `id`", "\nid", "\rid", " > /tmp/out"):
            bad["inner " + repr(addition)] = frames.frame_command(STATUS + addition, NONCE)
        for label, command in bad.items():
            with self.subTest(case=label):
                self.assertRefused(command)
        self.assertGreaterEqual(len(bad), 25)

    def test_anchors_and_newlines(self):
        commands = [frames.roll.AWS.remote_command({"verb": "status"}, NONCE),
                    frames.harness_command("status", NONCE)]
        for command in commands:
            for junk in ("junk", "; id", " && id", " | sh", " trailing"):
                # search exercises the anchors; fullmatch alone would hide their removal.
                self.assertIsNone(self.harness.search(junk + command))
                self.assertIsNone(self.harness.search(command + junk))
            for junk in ("\n", "\r", "\r\n", "\nsh"):
                self.assertRefused(command + junk)
                self.assertRefused(junk + command)
        status = commands[0]
        for index in range(len(status) + 1):
            self.assertRefused(status[:index] + "\n" + status[index:])

    def test_harness_refusals(self):
        install = frames.install_command("YQ==", SHA, NONCE)
        arm = frames.harness_command("arm-fault", NONCE, **ARM)
        status = frames.harness_command("status", NONCE)
        bad = [install.replace(SHA, "b" * 64), install.replace(SHA, "A" * 64),
               install.replace("YQ==", "A" * 60001), install.replace("YQ==", ""),
               install.replace("YQ==", "Y Q=="), install.replace("YQ==", "Y'Q=="),
               install.replace("YQ==", "YQ==\n"), install.replace("umask 077", "umask 022"),
               install.replace("--no-same-owner ", ""),
               status.replace("fault.sh status", "fault.sh restart"),
               status.replace("/usr/local/lib/carlos-p3b2-fault", "/tmp/carlos-p3b2-fault"),
               status.replace("fault.sh status", "fault.sh install"),
               arm.replace("arm-fault", "arm-other"), arm + " --force"]
        for iid in ("i-1234567", "i-123456789", "i-" + "a" * 16, "i-" + "a" * 18, "i-" + "A" * 17):
            bad.append(arm.replace(ARM["iid"], iid))
        for boot in (ARM["boot"].upper(), ARM["boot"][:-1], "boot", "0" * 36):
            bad.append(arm.replace(ARM["boot"], boot))
        for transaction in ("", "x" * 81, "two words", "$(id)", "a.b", "a/b", "x\ny"):
            bad.append(arm.replace(ARM["transaction"], transaction))
        for minutes in ("0", "00", "01", "61", "99", "350", "999", "1000", "-1", "+1", "1.5", "1;id"):
            bad.append(arm.replace("--minutes 35", "--minutes " + minutes))
        for command in bad:
            self.assertRefused(command)

    def test_helper_refuses_invalid_fields(self):
        for bundle in ("", "A" * 60001, "YQ==\n", "a;id", "a'", None):
            with self.assertRaises(ValueError):
                frames.install_command(bundle, SHA, NONCE)
        for sha in ("a" * 63, "a" * 65, "A" * 64, SHA + "\n"):
            with self.assertRaises(ValueError):
                frames.install_command("YQ==", sha, NONCE)
        for nonce in ("a" * 31, "a" * 33, "A" * 32, NONCE + "\n"):
            with self.assertRaises(ValueError):
                frames.harness_command("status", nonce)
        for field, value in (("iid", "i-1"), ("boot", "boot"), ("transaction", "two words"),
                             ("minutes", "01"), ("minutes", True), ("minutes", 1000)):
            with self.assertRaises(ValueError):
                frames.harness_command("arm-pause", NONCE, **dict(ARM, **{field: value}))
        with self.assertRaises(ValueError):
            frames.harness_command("restart", NONCE)
        with self.assertRaises(ValueError):
            frames.harness_command("status", NONCE, minutes=1)

    def test_pattern_uses_portable_constructs(self):
        # Restrict the regex operators and classes to the brief's shared dialect.
        for name in ("tool-pattern.txt", "harness-pattern.txt"):
            source = (MODULE / name).read_text().strip()
            tokens = list(source)
            index = 0
            while index < len(tokens):
                char = tokens[index]
                if char == "\\":
                    index += 1
                    self.assertIn(tokens[index], r"\.^$|?*+()[]{}")
                elif char == "[":
                    end = source.index("]", index)
                    self.assertIn(source[index:end + 1], (
                        "[0-9a-f]", "[A-Za-z0-9+/=]", "[A-Za-z0-9_-]", "[A-Za-z0-9_]", "[1-9]", "[1-5]", "[0-9]",
                        # The drain's acknowledgement list (held-floor-capability):
                        # ASCII ranges and literal . _ , with - last; no space,
                        # quote, semicolon or dollar, so it stays one argument.
                        "[A-Za-z0-9._,-]"))
                    index = end
                elif char == "{":
                    end = source.index("}", index)
                    counts = source[index + 1:end].split(",")
                    self.assertTrue(all(c.isdecimal() and int(c) <= 1000 for c in counts))
                    index = end
                else:
                    self.assertNotIn(char, ".?^$\n\r")
                index += 1


if __name__ == "__main__":
    unittest.main()
