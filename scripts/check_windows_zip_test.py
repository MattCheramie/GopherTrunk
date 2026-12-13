#!/usr/bin/env python3
"""Tests for check-windows-zip.py (issue #1460). Run: make release-refs-test."""

import importlib.util
import os
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
_spec = importlib.util.spec_from_file_location(
    "check_windows_zip", os.path.join(HERE, "check-windows-zip.py"))
check_windows_zip = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(check_windows_zip)


def make_zip(directory, names):
    path = os.path.join(directory, "gophertrunk-v9.9.9-windows-amd64.zip")
    with zipfile.ZipFile(path, "w") as z:
        for n in names:
            z.writestr(n, b"x")
    return path


# The layout of the v1.4.8 portable ZIP that Defender removed.
V148 = [
    "gophertrunk-v1.4.8-windows-amd64/gophertrunk.exe",
    "gophertrunk-v1.4.8-windows-amd64/zadig.exe",
    "gophertrunk-v1.4.8-windows-amd64/README.md",
    "gophertrunk-v1.4.8-windows-amd64/LICENSE",
    "gophertrunk-v1.4.8-windows-amd64/config.example.yaml",
    "gophertrunk-v1.4.8-windows-amd64/INSTALL-WINDOWS.md",
    "gophertrunk-v1.4.8-windows-amd64/gophertrunk-web/index.html",
    "gophertrunk-v1.4.8-windows-amd64/gophertrunk-web/sw.js",
    "gophertrunk-v1.4.8-windows-amd64/gophertrunk-web/assets/index-abc123.js",
    "gophertrunk-v1.4.8-windows-amd64/gophertrunk-web/siglab/index.html",
]


class CheckWindowsZipTest(unittest.TestCase):
    def test_the_v148_layout_fails(self):
        with tempfile.TemporaryDirectory() as d:
            problems = check_windows_zip.check(make_zip(d, V148))
        self.assertTrue(any("sw.js" in p for p in problems), problems)
        self.assertTrue(any("index-abc123.js" in p for p in problems), problems)
        self.assertTrue(any("index.html" in p for p in problems), problems)

    def test_the_layout_without_the_web_folder_passes(self):
        names = [n for n in V148 if "/gophertrunk-web/" not in n]
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(check_windows_zip.check(make_zip(d, names)), [])

    def test_a_zip_without_the_binary_fails(self):
        with tempfile.TemporaryDirectory() as d:
            problems = check_windows_zip.check(make_zip(d, ["x/README.md"]))
        self.assertEqual(problems, ["missing from the portable ZIP: gophertrunk.exe"])

    def test_extensions_are_matched_case_blind(self):
        with tempfile.TemporaryDirectory() as d:
            problems = check_windows_zip.check(make_zip(d, ["x/gophertrunk.exe", "x/RUN.BAT"]))
        self.assertEqual(problems, ["script file in the portable ZIP: x/RUN.BAT"])

    def test_main_exit_codes(self):
        with tempfile.TemporaryDirectory() as d:
            bad = make_zip(d, V148)
            self.assertEqual(check_windows_zip.main(["check", bad]), 1)
        with tempfile.TemporaryDirectory() as d:
            good = make_zip(d, ["x/gophertrunk.exe", "x/zadig.exe"])
            self.assertEqual(check_windows_zip.main(["check", good]), 0)
        self.assertEqual(check_windows_zip.main(["check"]), 2)


if __name__ == "__main__":
    unittest.main()
