import importlib.util
from pathlib import Path
import unittest

SCAN = Path(__file__).with_name("scan-1786.py")
spec = importlib.util.spec_from_file_location("scan_1786", SCAN)
scan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(scan)


class ListingPrefixTests(unittest.TestCase):
    # #1786: an empty --prefix (the bucket-root layout) must list the whole
    # bucket, not "/", which lists nothing and reported an unread bucket
    # clean.
    def test_empty_prefix_lists_the_bucket_root(self):
        self.assertEqual(scan.listing_prefix(""), "")
        self.assertEqual(scan.listing_prefix("/"), "")

    def test_prefix_lists_below_it(self):
        self.assertEqual(scan.listing_prefix("instances"), "instances/")
        self.assertEqual(scan.listing_prefix("instances/"), "instances/")
        self.assertEqual(scan.listing_prefix("/a/b/"), "a/b/")


class HostTests(unittest.TestCase):
    def test_host_grammar(self):
        self.assertTrue(scan.HOST.match("held-1.bab.dev.oncarlos.com"))
        for bad in ["data", "a'b.example.com", "x;rm.example.com", "", ".example.com"]:
            self.assertFalse(scan.HOST.match(bad), bad)


if __name__ == "__main__":
    unittest.main()
