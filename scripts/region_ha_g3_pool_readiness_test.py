"""Offline readiness tests. Every request is answered by fixture data."""
import copy
from datetime import datetime
import importlib.util
import io
import json
from pathlib import Path
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).parent / "region-ha-g3/pool-readiness.py"
SPEC = importlib.util.spec_from_file_location("pool_readiness", SCRIPT)
readiness = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(readiness)
FIXTURE = json.loads((Path(__file__).parent / "testdata/region-ha-locks.json").read_text())
NOW = datetime.fromisoformat(FIXTURE["now"].replace("Z", "+00:00"))
ARGS = ["--profile", "fixture", "--aws-region", "eu-west-1", "--placement", "ie",
        "--deployment-bucket", "records",
        "--data-bucket", "data", "--pool", "pool-one", "--account", "account-one"]


class FakeRunner:
    def __init__(self):
        self.objects = {}
        self.calls = []
        self.page_size = 1000
        self.errors = {}

    def __call__(self, verb, **params):
        self.calls.append((verb, params))
        assert verb in {"get-object", "list-objects-v2"}, verb
        bucket = params["bucket"]
        target = params.get("key", params.get("prefix"))
        if (verb, target) in self.errors:
            raise readiness.ReadError() from None
        if verb == "get-object":
            value = self.objects.get((bucket, target))
            return value if isinstance(value, bytes) or value is None else json.dumps(value).encode()
        keys = sorted(key for b, key in self.objects if b == bucket and key.startswith(target))
        entries = set()
        for key in keys:
            suffix = key[len(target):]
            if params.get("delimiter") and "/" in suffix:
                entries.add(("prefix", target + suffix.split("/")[0] + "/"))
            else:
                entries.add(("key", key))
        entries = sorted(entries)
        offset = int(params.get("continuation_token") or "0")
        count = min(params.get("max_keys", 1000), self.page_size)
        page = entries[offset:offset + count]
        result = {"Contents": [{"Key": key} for kind, key in page if kind == "key"],
                  "CommonPrefixes": [{"Prefix": key} for kind, key in page if kind == "prefix"],
                  "IsTruncated": offset + count < len(entries)}
        if result["IsTruncated"]:
            result["NextContinuationToken"] = str(offset + count)
        return result

    def host(self, lock="marker_clean", replica=True, manifest=None, **changes):
        record = {"schema": 1, "host": "host.example.invalid", "account": "account-one",
                  "app": "app-one", "pool": "pool-one", "region": "ie", "ha": True}
        record.update(changes)
        key = f'apps/{record["account"]}/{record["app"]}/instances/{record["host"]}.json'
        self.objects["records", key] = record
        base = "instances/" + record["host"] + "/"
        if lock != "absent":
            self.objects["data", base + "lock.json"] = copy.deepcopy(FIXTURE["locks"][lock])
        if replica:
            self.objects["data", base + "0000/0000000000000001-000000000000002a.ltx"] = b"fixture"
        self.objects["data", base + "files/0/manifest.json"] = (
            {"v": 2, "seq": 8, "entries": {}, "platform": {}} if manifest is None else manifest)
        return key, base


class PoolReadinessTests(unittest.TestCase):
    def setUp(self):
        self.fake = FakeRunner()
        # Even a regression in injection cannot contact a cloud service.
        self.no_process = patch.object(readiness.subprocess, "run", side_effect=AssertionError("Real runner used."))
        self.no_process.start()
        self.addCleanup(self.no_process.stop)

    def run_check(self, *extra, args=None):
        out = io.StringIO()
        status = readiness.main((ARGS if args is None else args) + list(extra),
                                runner=self.fake, now=NOW, out=out)
        lines = [json.loads(line) for line in out.getvalue().splitlines()]
        return status, lines[:-1], lines[-1]

    def codes(self, row):
        return [reason["code"] for reason in row["reasons"]]

    def test_awake_is_unknown_never_ready(self):
        self.fake.host(lock="held")
        status, rows, summary = self.run_check()
        self.assertEqual(rows[0]["verdict"], "unknown")
        self.assertIn("awake", self.codes(rows[0]))
        self.assertEqual(summary["verdict"], "unknown")
        self.assertEqual(status, 0)

    def test_shared_lock_classes(self):
        cases = {"absent": ("not_ready", "lock_absent"),
                 "legacy": ("not_ready", "lock_old_format"),
                 "marker_clean": ("ready", None),
                 "marker_unclean": ("not_ready", "marker_unclean"),
                 "held": ("unknown", "awake"),
                 "expired": ("not_ready", "lock_expired_unreleased"),
                 "no_iid": ("not_ready", "lock_old_format"),
                 # Storage generations: the same classes in the new formats.
                 "marker_clean_gen": ("ready", None),
                 "marker_unclean_gen": ("not_ready", "marker_unclean"),
                 "held_gen": ("unknown", "awake")}
        self.assertEqual(set(cases), set(FIXTURE["locks"]))
        for name, (verdict, code) in cases.items():
            with self.subTest(name=name):
                self.fake = FakeRunner()
                self.fake.host(lock=name, replica=name != "absent")
                _, rows, _ = self.run_check()
                self.assertEqual(rows[0]["verdict"], verdict)
                self.assertEqual(rows[0]["lock"]["state"], code or "marker_clean")
                self.assertEqual(rows[0]["type"], "host")
                self.assertEqual(set(rows[0]["lock"]), {"state", "generation", "expires_at"})
                if name == "absent":
                    self.assertIsNone(rows[0]["lock"]["generation"])
                    self.assertIsNone(rows[0]["lock"]["expires_at"])
                if code:
                    self.assertIn(code, self.codes(rows[0]))

    def test_malformed_generations_fields_are_invalid(self):
        clean, gen, held = (FIXTURE["locks"][n] for n in ("marker_clean", "marker_clean_gen", "held_gen"))
        for lock in (dict(gen, carlos_release=clean["carlos_release"]),  # both records
                     dict(gen, carlos_release_g=None),
                     dict(held, carlos_release_g=None),
                     dict(held, carlos_generation=""),
                     dict(held, carlos_generation=None),
                     dict(held, carlos_generation=9)):
            with self.subTest(lock=lock):
                self.assertEqual(readiness.classify_lock(json.dumps(lock).encode(), NOW)["state"], "lock_invalid")

    def test_never_woken_is_not_ready(self):
        self.fake.host(lock="absent", replica=False)
        _, rows, _ = self.run_check()
        self.assertEqual(rows[0]["verdict"], "not_ready")
        self.assertIn("no_replica", self.codes(rows[0]))

    def test_socket_defaults_and_exemptions(self):
        for changes, refused in [({"hibernate": False}, True), ({}, False),
                                 ({"hibernate": None}, False),
                                 ({"hibernate": False, "runtime": "rootfs"}, False),
                                 ({"hibernate": False, "addr": "127.0.0.1:9000"}, False),
                                 ({"hibernate": False, "addrs": ["127.0.0.1:9000"]}, False),
                                 ({"hibernate": False, "kind": "static"}, False)]:
            with self.subTest(changes=changes):
                self.fake = FakeRunner()
                self.fake.host(**changes)
                _, rows, _ = self.run_check()
                self.assertEqual("socket_non_hibernating" in self.codes(rows[0]), refused)

    def test_incomplete_files(self):
        manifests = [{"v": 1}, {"v": 2, "entries": {"file": {"torn": True}}},
                     {"v": 2, "entries": {"file": {"skipped": "x"}}},
                     {"v": 2, "platform": {"item": {"torn": True}}},
                     {"v": 2, "platform": {"item": {"skipped": "x"}}},
                     {"v": 2, "entries": []}, b"not json", b"null"]
        for manifest in manifests:
            with self.subTest(manifest=manifest):
                self.fake = FakeRunner()
                self.fake.host(manifest=manifest)
                _, rows, _ = self.run_check()
                self.assertIn("files_incomplete", self.codes(rows[0]))
                self.assertEqual(rows[0]["verdict"], "not_ready")

    def test_missing_files_and_proxy(self):
        _, base = self.fake.host()
        _, rows, summary = self.run_check()
        self.assertIn("clean release marker", summary["files_published_at_proxy"])
        del self.fake.objects["data", base + "files/0/manifest.json"]
        _, rows, _ = self.run_check()
        self.assertIn("files_incomplete", self.codes(rows[0]))

    def test_bad_record_and_identity_mismatch_are_unknown(self):
        for value in [b"{", b"null", b"[]", {"host": "other.example.invalid"},
                      {"account": "other-account"}, {"app": "other-app"}, {"ha": "true"},
                      {"hibernate": "false"}, {"addrs": "127.0.0.1:9000"}]:
            with self.subTest(value=value):
                self.fake = FakeRunner()
                key, _ = self.fake.host()
                if isinstance(value, dict):
                    self.fake.objects["records", key].update(value)
                else:
                    self.fake.objects["records", key] = value
                _, rows, summary = self.run_check()
                self.assertEqual(rows[0]["verdict"], "unknown")
                self.assertTrue(set(self.codes(rows[0])) & {"record_invalid", "record_identity_mismatch"})
                self.assertEqual(summary["verdict"], "unknown")
                self.assertFalse(any(p["bucket"] == "data" for _, p in self.fake.calls))

    def test_scope_and_read_counts(self):
        for a in range(2):
            for app in range(2):
                for h in range(5):
                    self.fake.host(host=f"h{a}{app}{h}.example.invalid", account=f"account-{a}",
                                   app=f"app-{app}", pool="pool-one" if h < 2 or (app == 0 and h == 2) else "elsewhere")
        # An account not requested must never be enumerated.
        self.fake.host(account="unlisted")
        args = ARGS[:-2] + ["--account", "account-0", "--account", "account-1"]
        _, rows, summary = self.run_check(args=args)
        self.assertEqual(len(rows), 10)
        self.assertEqual(summary["reads"], {"list": 16, "get": 40})
        self.assertEqual(summary["request_count"], 56)
        self.assertEqual(summary["totals"], {"hosts": 10, "ready": 10, "not_ready": 0, "unknown": 0})
        self.assertEqual(summary["accounts"], ["account-0", "account-1"])
        self.assertIn("Only the named accounts were read.", summary["description"])
        self.assertTrue(all(row["reads"] == {"list": 1, "get": 3} for row in rows))

    def test_filters_ha_pool_and_placement(self):
        for changes in ({"ha": False}, {"pool": "elsewhere"}, {"region": "se"}):
            self.fake = FakeRunner()
            self.fake.host(**changes)
            _, rows, summary = self.run_check()
            self.assertEqual(rows, [])
            self.assertEqual(summary["reads"], {"list": 2, "get": 1})

    def test_placement_selects_real_records_without_vacuous_ready(self):
        # Both records disappeared under the old --region eu-west-1 filter.
        self.fake.host(host="ie.example.invalid", region="ie", replica=False)
        self.fake.host(host="home.example.invalid", region="", replica=False)
        for code, host in [("ie", "ie.example.invalid"), ("", "home.example.invalid")]:
            with self.subTest(placement=code):
                status, rows, summary = self.run_check("--placement", code, "--strict")
                self.assertEqual([row["host"] for row in rows], [host])
                self.assertEqual(summary["totals"]["hosts"], 1)
                self.assertEqual(summary["placement"], code)
                self.assertEqual(summary["aws_region"], "eu-west-1")
                self.assertEqual(summary["verdict"], "not_ready")
                self.assertIn("no_replica", self.codes(rows[0]))
                self.assertEqual(status, 1)

    def test_omitted_record_region_is_home(self):
        key, _ = self.fake.host()
        del self.fake.objects["records", key]["region"]
        _, rows, _ = self.run_check()
        self.assertEqual(rows, [])
        status, rows, summary = self.run_check("--placement", "", "--strict")
        self.assertEqual(len(rows), 1)
        self.assertEqual(summary["verdict"], "ready")
        self.assertEqual(status, 0)

    def test_placement_is_required_and_refuses_aws_region(self):
        start = ARGS.index("--placement")
        without_placement = ARGS[:start] + ARGS[start + 2:]
        for args, message in [(without_placement, "--placement"),
                              (ARGS + ["--placement", "eu-west-1"], "--aws-region"),
                              (ARGS + ["--placement", "us-east-2"], "placement code"),
                              (ARGS + ["--placement", "IE"], "lowercase"),
                              (ARGS + ["--placement", "ie/other"], "lowercase")]:
            with self.subTest(args=args):
                err = io.StringIO()
                with patch("sys.stderr", new=err), self.assertRaises(SystemExit) as error:
                    self.run_check(args=args)
                self.assertEqual(error.exception.code, 2)
                self.assertIn(message, err.getvalue())
        self.assertEqual(self.fake.calls, [])

    def test_aws_runner_receives_aws_region_only(self):
        self.fake.host()
        with patch.object(readiness, "AWSRunner", return_value=self.fake) as factory:
            status = readiness.main(ARGS, now=NOW, out=io.StringIO())
        factory.assert_called_once_with("fixture", "eu-west-1")
        self.assertEqual(status, 0)

    def test_zero_hosts_is_unknown_and_strict_fails(self):
        for extra in [(), ("--pool", "missing"), ("--account", "missing"),
                      ("--placement", "se")]:
            with self.subTest(extra=extra):
                self.fake = FakeRunner()
                if extra:
                    self.fake.host()
                # Replace account rather than append it, since the flag is repeatable.
                args = ARGS[:-2] if extra and extra[0] == "--account" else ARGS
                status, rows, summary = self.run_check(*extra, args=args)
                self.assertEqual(status, 0)
                self.assertEqual(rows, [])
                self.assertEqual(summary["totals"]["hosts"], 0)
                self.assertEqual(summary["verdict"], "unknown")
                self.assertEqual(self.codes(summary), ["no_hosts"])
                self.assertEqual(self.run_check(*extra, "--strict", args=args)[0], 1)

    def test_nested_instance_keys_are_skipped(self):
        key, _ = self.fake.host()
        prefix = key.rsplit("/", 1)[0] + "/"
        skipped = [prefix + name for name in ["a/nested.json", ".json", "note.txt"]]
        for name in skipped:
            self.fake.objects["records", name] = b"not a record"
        self.fake.page_size = 1
        status, rows, summary = self.run_check("--strict")
        self.assertEqual(status, 0)
        self.assertEqual(len(rows), 1)
        self.assertEqual(summary["verdict"], "ready")
        self.assertEqual(summary["reasons"], [])
        gets = [params["key"] for verb, params in self.fake.calls if verb == "get-object"]
        self.assertTrue(set(skipped).isdisjoint(gets))

    def test_record_requires_integer_schema_one(self):
        for schema in [None, 0, 2, True, 1.0, "1", "missing"]:
            with self.subTest(schema=schema):
                self.fake = FakeRunner()
                key, _ = self.fake.host(schema=schema)
                if schema == "missing":
                    del self.fake.objects["records", key]["schema"]
                status, rows, summary = self.run_check("--strict")
                self.assertEqual(self.codes(rows[0]), ["record_invalid"])
                self.assertEqual(summary["verdict"], "unknown")
                self.assertEqual(status, 1)
                self.assertFalse(any(p["bucket"] == "data" for _, p in self.fake.calls))

    def test_unavailable_lock_fields_are_null(self):
        for state in ["not_read", "lock_invalid", "read_error"]:
            with self.subTest(state=state):
                self.fake = FakeRunner()
                key, base = self.fake.host()
                if state == "not_read":
                    self.fake.objects["records", key] = b"not json"
                elif state == "lock_invalid":
                    self.fake.objects["data", base + "lock.json"] = b"not json"
                else:
                    self.fake.errors["get-object", base + "lock.json"] = True
                _, rows, _ = self.run_check()
                self.assertEqual(rows[0]["type"], "host")
                self.assertEqual(rows[0]["lock"],
                                 {"state": state, "generation": None, "expires_at": None})
        self.fake = FakeRunner()
        _, base = self.fake.host()
        del self.fake.objects["data", base + "lock.json"]["generation"]
        _, rows, _ = self.run_check()
        self.assertEqual(rows[0]["lock"]["state"], "marker_clean")
        self.assertIsNone(rows[0]["lock"]["generation"])
        self.assertIsNotNone(rows[0]["lock"]["expires_at"])

    def test_read_errors_are_unknown_not_missing(self):
        key, base = self.fake.host()
        for verb, target in [("get-object", key), ("get-object", base + "lock.json"),
                             ("get-object", base + "files/0/manifest.json"),
                             ("list-objects-v2", "apps/account-one/")]:
            with self.subTest(target=target):
                self.fake.errors = {(verb, target): True}
                status, rows, summary = self.run_check("--strict")
                self.assertEqual(summary["verdict"], "unknown")
                self.assertEqual(status, 1)
                if rows:
                    self.assertEqual(rows[0]["verdict"], "unknown")

    def test_malformed_lock_is_unknown(self):
        for body in [b"{", b"null", {"owner": "legacy:1"},
                     {"expires_at": "bad", "owner": "legacy:1"},
                     {"expires_at": "1970-01-01T00:00:00Z", "owner": "released/v1;ref=fixture-box"}]:
            self.fake = FakeRunner()
            _, base = self.fake.host()
            self.fake.objects["data", base + "lock.json"] = body
            _, rows, _ = self.run_check()
            self.assertEqual(rows[0]["verdict"], "unknown")
            self.assertIn("lock_invalid", self.codes(rows[0]))

    def test_malformed_release_fields_are_unknown(self):
        for field, value in [("at", "bad"), ("txid", -1), ("box", []), ("clean", "true")]:
            with self.subTest(field=field):
                self.fake = FakeRunner()
                _, base = self.fake.host()
                self.fake.objects["data", base + "lock.json"]["carlos_release"][field] = value
                _, rows, _ = self.run_check()
                self.assertEqual(rows[0]["verdict"], "unknown")
                self.assertIn("lock_invalid", self.codes(rows[0]))

    def test_owner_parser_is_strict_and_expiry_boundary_is_expired(self):
        for owner in ["box/v1;ref=x;iid=i-x;pid=01;ha=1", "box/v1;ref=x;iid=i-x;pid=1;ha=0",
                      "box/v1;ref=x;iid=i-x;pid=1;boot=b;ha=1", "box/v1;ref=x;iid=i-x;pid=1;ha=1;extra=x",
                      "box/v1;ref=x;iid=i-x;pid=99999999999999999999999999;ha=1"]:
            self.fake = FakeRunner()
            _, base = self.fake.host(lock="held")
            self.fake.objects["data", base + "lock.json"]["owner"] = owner
            _, rows, _ = self.run_check()
            self.assertIn("lock_old_format", self.codes(rows[0]))
        _, base = self.fake.host(lock="held")
        self.fake.objects["data", base + "lock.json"]["expires_at"] = FIXTURE["now"]
        _, rows, _ = self.run_check()
        self.assertIn("lock_expired_unreleased", self.codes(rows[0]))

    def test_strict_and_diagnostic_exit_codes(self):
        self.fake.host(replica=False)
        self.assertEqual(self.run_check()[0], 0)
        self.assertEqual(self.run_check("--strict")[0], 1)
        self.fake.host()
        self.assertEqual(self.run_check("--strict")[0], 0)

    def test_real_replica_layout_and_snapshot_only(self):
        _, base = self.fake.host(replica=False)
        # The stale ltx/ comment, files objects and the lock are not replicas.
        self.fake.objects["data", base + "ltx/0000000000000001-000000000000002a.ltx"] = b"old"
        self.fake.objects["data", base + "0000/not-a-replica"] = b"other"
        _, rows, _ = self.run_check()
        self.assertIn("no_replica", self.codes(rows[0]))
        self.fake.objects["data", base + "0009/0000000000000001-000000000000002a.ltx"] = b"snapshot"
        _, rows, _ = self.run_check()
        self.assertEqual(rows[0]["verdict"], "ready")
        calls = [p for verb, p in self.fake.calls if verb == "list-objects-v2" and p["bucket"] == "data"]
        self.assertTrue(all(p["prefix"] == base + "000" and p["max_keys"] == 1 for p in calls))

    def test_pagination_and_custom_prefix(self):
        for n in range(3):
            self.fake.host(host=f"h{n}.example.invalid", app=f"app-{n}")
        for (bucket, key), body in list(self.fake.objects.items()):
            if bucket == "data":
                del self.fake.objects[bucket, key]
                self.fake.objects[bucket, key.replace("instances/", "custom/", 1)] = body
        self.fake.page_size = 1
        _, rows, summary = self.run_check("--prefix", "custom")
        self.assertEqual(len(rows), 3)
        self.assertEqual(summary["totals"]["ready"], 3)
        self.assertEqual(summary["reads"], {"list": 9, "get": 9})

    def test_replica_pagination_does_not_stop_at_unrelated_object(self):
        _, base = self.fake.host(replica=False)
        self.fake.objects["data", base + "0000/0000000000000001-0000000000000001.index"] = b"index"
        self.fake.objects["data", base + "0009/0000000000000001-000000000000002a.ltx"] = b"snapshot"
        self.fake.page_size = 1
        _, rows, summary = self.run_check()
        self.assertEqual(rows[0]["verdict"], "ready")
        self.assertEqual(summary["reads"], {"list": 4, "get": 3})

    def test_replica_probe_does_not_walk_file_objects(self):
        _, base = self.fake.host(replica=False)
        for n in range(2001):
            self.fake.objects["data", base + f"files/0/objects/{n}"] = b"file"
        _, rows, summary = self.run_check()
        self.assertIn("no_replica", self.codes(rows[0]))
        self.assertEqual(summary["reads"], {"list": 3, "get": 3})
        calls = [p for verb, p in self.fake.calls if verb == "list-objects-v2" and p["bucket"] == "data"]
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["prefix"], base + "000")
        self.assertEqual(calls[0]["max_keys"], 1)

    def test_bad_listing_is_unknown_and_cannot_escape_scope(self):
        self.fake.host()
        original = self.fake
        for listing in [{"CommonPrefixes": [{"Prefix": "apps/unlisted/app/"}]},
                        {"CommonPrefixes": [], "IsTruncated": True},
                        {"Contents": "broken"}, None]:
            def bad(verb, **params):
                if verb == "list-objects-v2":
                    return listing
                return original(verb, **params)
            self.fake = bad
            _, _, summary = self.run_check()
            self.assertEqual(summary["verdict"], "unknown")
        self.assertEqual(original.calls, [])

    def test_replica_list_error_is_unknown(self):
        _, base = self.fake.host()
        self.fake.errors["list-objects-v2", base + "000"] = True
        _, rows, _ = self.run_check()
        self.assertEqual(rows[0]["verdict"], "unknown")
        self.assertIn("read_error", self.codes(rows[0]))

    def test_replica_listing_must_stay_inside_host(self):
        _, base = self.fake.host()
        original = self.fake

        def outside(verb, **params):
            if verb == "list-objects-v2" and params["bucket"] == "data":
                key = base.replace("host.", "evil.") + "0000/0000000000000001-000000000000002a.ltx"
                return {"Contents": [{"Key": key}]}
            return original(verb, **params)

        self.fake = outside
        _, rows, _ = self.run_check()
        self.assertEqual(rows[0]["verdict"], "unknown")
        self.assertIn("read_error", self.codes(rows[0]))

    def test_repeated_pagination_token_is_unknown(self):
        def repeated(verb, **params):
            return {"IsTruncated": True, "NextContinuationToken": "same"}
        self.fake = repeated
        _, _, summary = self.run_check()
        self.assertEqual(summary["verdict"], "unknown")
        self.assertEqual(summary["reads"]["list"], 2)

    def test_no_account_refuses_before_any_request(self):
        with patch("sys.stderr", new=io.StringIO()), self.assertRaises(SystemExit) as error:
            self.run_check(args=ARGS[:-2])
        self.assertEqual(error.exception.code, 2)
        self.assertEqual(self.fake.calls, [])

    def test_bad_scope_arguments_refuse_before_any_request(self):
        for option, value in [("--account", "../unlisted"), ("--prefix", "../other"),
                              ("--prefix", "/instances"), ("--prefix", ""), ("--pool", "")]:
            with self.subTest(option=option, value=value):
                with patch("sys.stderr", new=io.StringIO()), self.assertRaises(SystemExit):
                    self.run_check(option, value)
        self.assertEqual(self.fake.calls, [])

    def test_runner_refuses_non_read_verbs(self):
        runner = readiness.AWSRunner("fixture", "eu-west-1")
        for verb in ["put-object", "delete-object", "delete-objects", "copy-object", "cp", "--recursive"]:
            with self.subTest(verb=verb), self.assertRaises(ValueError):
                runner(verb, bucket="fixture")


if __name__ == "__main__":
    unittest.main()
