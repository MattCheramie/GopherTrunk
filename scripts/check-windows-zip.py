#!/usr/bin/env python3
"""Fail when a Windows portable ZIP carries script files (issue #1460).

Microsoft Defender removed the v1.4.8 portable ZIP on download with
`Program:Script/Wacapew.A!ml`, a machine-learning verdict on script
content, while it accepted the installer holding the same
gophertrunk.exe. The only scripts in that ZIP were the standalone web
consoles' JavaScript under gophertrunk-web/, which the binary already
serves from its own embedded copy. The portable ZIP now ships without
them; this check keeps it that way.

Usage: check-windows-zip.py <zip>
"""

import sys
import zipfile

# Extensions Windows (or a browser opening the file) would run as script.
SCRIPT_EXTENSIONS = (
    ".js", ".mjs", ".cjs", ".jse",
    ".html", ".htm", ".hta",
    ".ps1", ".psm1", ".psd1",
    ".bat", ".cmd",
    ".vbs", ".vbe", ".wsf", ".wsh",
    ".py", ".sh",
)

REQUIRED = ("gophertrunk.exe",)


def check(path):
    """Return a list of problems with the ZIP at path (empty when it is fine)."""
    problems = []
    with zipfile.ZipFile(path) as z:
        names = [n for n in z.namelist() if not n.endswith("/")]
    base = [n.rsplit("/", 1)[-1].lower() for n in names]
    for name in names:
        if name.lower().endswith(SCRIPT_EXTENSIONS):
            problems.append("script file in the portable ZIP: " + name)
    for want in REQUIRED:
        if want not in base:
            problems.append("missing from the portable ZIP: " + want)
    return problems


def main(argv):
    if len(argv) != 2:
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    problems = check(argv[1])
    for p in problems:
        print("check-windows-zip: " + p, file=sys.stderr)
    if problems:
        print("check-windows-zip: %s: %d problem(s); the web consoles belong in the "
              "separate web-consoles ZIP, not the portable one (issue #1460)"
              % (argv[1], len(problems)), file=sys.stderr)
        return 1
    print("check-windows-zip: %s: no script files" % argv[1])
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
