#!/usr/bin/env python3
"""Check that a Windows gophertrunk.exe carries its resources (issue #1460).

    scripts/check-windows-resource.py <gophertrunk.exe> <version>

Reads the executable's resource section and fails unless it holds

  - a version resource whose strings name the product and this build
    (ProductName, FileDescription, OriginalFilename, ProductVersion and
    FileVersion equal to <version>), and whose numeric version is X.Y.Z.0
    for a vX.Y.Z release and 0.0.0.0 for any other build;
  - an application manifest that asks for no elevation (asInvoker).

scripts/windows-resource.sh generates the resource and the Windows build
links it in. Nothing fails at build time when that step is skipped or the
generated objects are not picked up: the binary is simply built without
them, which is how every release up to v1.4.9 shipped. This check is what
notices.

Standard library only; runs on any platform (it parses the file, it does
not call Windows).
"""

import re
import struct
import sys

RT_VERSION = 16
RT_MANIFEST = 24
FIXED_SIGNATURE = 0xFEEF04BD


class CheckError(Exception):
    pass


def u16(buf, off):
    return struct.unpack_from("<H", buf, off)[0]


def u32(buf, off):
    return struct.unpack_from("<I", buf, off)[0]


class PE:
    """Just enough of a PE file to reach its resource data."""

    def __init__(self, data):
        self.data = data
        if data[:2] != b"MZ":
            raise CheckError("not a PE file (no MZ header)")
        pe = u32(data, 0x3C)
        if data[pe:pe + 4] != b"PE\0\0":
            raise CheckError("not a PE file (no PE signature)")
        coff = pe + 4
        n_sections = u16(data, coff + 2)
        opt_size = u16(data, coff + 16)
        opt = coff + 20
        magic = u16(data, opt)
        if magic == 0x20B:      # PE32+
            dirs = opt + 112
        elif magic == 0x10B:    # PE32
            dirs = opt + 96
        else:
            raise CheckError("unknown optional header magic 0x%x" % magic)
        # Data directory 2 is the resource table.
        self.rsrc_rva = u32(data, dirs + 2 * 8)
        self.rsrc_size = u32(data, dirs + 2 * 8 + 4)
        self.sections = []
        table = opt + opt_size
        for i in range(n_sections):
            s = table + i * 40
            vsize, vaddr, rsize, raw = struct.unpack_from("<IIII", data, s + 8)
            self.sections.append((vaddr, max(vsize, rsize), raw))

    def offset(self, rva):
        for vaddr, size, raw in self.sections:
            if vaddr <= rva < vaddr + size:
                return raw + (rva - vaddr)
        raise CheckError("RVA 0x%x is in no section" % rva)

    def resources(self):
        """{type id: [data bytes, ...]} for every resource with a numeric type."""
        if self.rsrc_rva == 0 or self.rsrc_size == 0:
            return {}
        base = self.offset(self.rsrc_rva)
        out = {}

        def entries(dir_off):
            named, ids = struct.unpack_from("<HH", self.data, dir_off + 12)
            for i in range(named + ids):
                e = dir_off + 16 + i * 8
                yield u32(self.data, e), u32(self.data, e + 4)

        def leaves(dir_off):
            for _, target in entries(dir_off):
                if target & 0x80000000:
                    yield from leaves(base + (target & 0x7FFFFFFF))
                else:
                    rva, size = struct.unpack_from("<II", self.data, base + target)
                    off = self.offset(rva)
                    yield self.data[off:off + size]

        for name, target in entries(base):
            if name & 0x80000000 or not target & 0x80000000:
                continue    # a named type, or a leaf at the top level
            out[name] = list(leaves(base + (target & 0x7FFFFFFF)))
        return out


def align4(n):
    return (n + 3) & ~3


def version_node(buf, off):
    """Parse one node of a VS_VERSIONINFO tree: (key, value bytes, is text, children, end)."""
    length, value_len, kind = struct.unpack_from("<HHH", buf, off)
    if length < 6:
        raise CheckError("version resource: node of length %d" % length)
    end = off + length
    p = off + 6
    key_end = p
    while u16(buf, key_end) != 0:
        key_end += 2
    key = buf[p:key_end].decode("utf-16-le")
    p = align4(key_end + 2)
    # A text value's length is counted in UTF-16 code units.
    size = value_len * 2 if kind == 1 else value_len
    value = buf[p:p + size]
    p = align4(p + size)
    children = []
    while p + 6 <= end:
        child = version_node(buf, p)
        children.append(child)
        p = align4(child[4])
    return key, value, kind == 1, children, end


def version_info(blob):
    """(fixed file version, fixed product version, {string name: value})."""
    key, value, _, children, _ = version_node(blob, 0)
    if key != "VS_VERSION_INFO":
        raise CheckError("version resource: root key is %r" % key)
    if len(value) < 24 or u32(value, 0) != FIXED_SIGNATURE:
        raise CheckError("version resource: no VS_FIXEDFILEINFO")
    file_ms, file_ls, prod_ms, prod_ls = struct.unpack_from("<IIII", value, 8)

    def dotted(ms, ls):
        return "%d.%d.%d.%d" % (ms >> 16, ms & 0xFFFF, ls >> 16, ls & 0xFFFF)

    strings = {}
    for ckey, _, _, tables, _ in children:
        if ckey != "StringFileInfo":
            continue
        for _, _, _, entries, _ in tables:
            for name, val, is_text, _, _ in entries:
                if is_text:
                    strings[name] = val.decode("utf-16-le").rstrip("\0")
    return dotted(file_ms, file_ls), dotted(prod_ms, prod_ls), strings


def expected_fixed(version):
    m = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)", version)
    return "%s.%s.%s.0" % m.groups() if m else "0.0.0.0"


def check(path, version):
    with open(path, "rb") as f:
        pe = PE(f.read())
    res = pe.resources()
    problems = []

    if not res.get(RT_VERSION):
        problems.append("no version resource (RT_VERSION)")
    else:
        file_v, prod_v, strings = version_info(res[RT_VERSION][0])
        want_fixed = expected_fixed(version)
        if file_v != want_fixed or prod_v != want_fixed:
            problems.append("numeric version is file %s / product %s, want %s" % (file_v, prod_v, want_fixed))
        want = {
            "ProductName": "GopherTrunk",
            "OriginalFilename": "gophertrunk.exe",
            "InternalName": "gophertrunk",
            "ProductVersion": version,
            "FileVersion": version,
        }
        for name, value in want.items():
            if strings.get(name) != value:
                problems.append("%s is %r, want %r" % (name, strings.get(name), value))
        for name in ("FileDescription", "CompanyName", "LegalCopyright"):
            if not strings.get(name):
                problems.append("%s is empty" % name)

    if not res.get(RT_MANIFEST):
        problems.append("no application manifest (RT_MANIFEST)")
    else:
        manifest = res[RT_MANIFEST][0].decode("utf-8", "replace")
        if not re.search(r'requestedExecutionLevel[^>]*level="asInvoker"', manifest):
            problems.append("the manifest does not request level=\"asInvoker\"")

    return problems


def main(argv):
    if len(argv) != 3:
        print(__doc__, file=sys.stderr)
        return 2
    path, version = argv[1], argv[2]
    try:
        problems = check(path, version)
    except (CheckError, struct.error, OSError) as e:
        problems = [str(e)]
    if problems:
        print("check-windows-resource: %s: FAILED" % path, file=sys.stderr)
        for p in problems:
            print("  - " + p, file=sys.stderr)
        print("  (the resource is generated by scripts/windows-resource.sh before `go build`)", file=sys.stderr)
        return 1
    print("check-windows-resource: %s carries its version resource (%s) and manifest" % (path, version))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
