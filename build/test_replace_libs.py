# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

"""Run replace_libs.py against fixtures: a replacement that succeeds, and each way it must fail.

Usage: python3 -I test_replace_libs.py

The deps stage runs this on the build venv's Python, which has the
packaging replace_libs.py reads versions with, before replace_libs.py
touches Bazarr's libs/, so a case that fails fails the build. Each case
runs the script as the build does, by its path, on a libs folder, a
staging folder and a lock it writes in a temporary folder.
"""

import subprocess
import sys
import tempfile
import unittest
from dataclasses import dataclass, field
from pathlib import Path

SCRIPT = Path(__file__).with_name("replace_libs.py")
LOCK = (
    "# Generated\n\n# pins.txt: replaces upstream's vendored copy\n{name}=={version} \\\n    --hash=sha256:"
    + "0" * 64
    + "\n"
)


@dataclass
class Pkg:
    """One installed package: its METADATA fields, and its files by their paths in the folder."""

    name: str
    version: str
    files: dict[str, str]
    requires: list[str] = field(default_factory=list)


def install(folder: Path, pkg: Pkg) -> None:
    """Write pkg into folder as pip install --target leaves a package, with a RECORD listing every file."""
    info = f"{pkg.name}-{pkg.version}.dist-info"
    meta = f"Metadata-Version: 2.4\nName: {pkg.name}\nVersion: {pkg.version}\n"
    meta += "".join(f"Requires-Dist: {r}\n" for r in pkg.requires)
    files = {**pkg.files, f"{info}/METADATA": meta}
    record = "".join(f"{p},,\n" for p in sorted(files)) + f"{info}/RECORD,,\n"
    files[f"{info}/RECORD"] = record
    for path, text in files.items():
        full = folder / path
        full.parent.mkdir(parents=True, exist_ok=True)
        full.write_text(text, encoding="utf-8")


def add_record(info: Path, path: str) -> None:
    """Add path to the RECORD in the .dist-info folder info."""
    record = info / "RECORD"
    record.write_text(record.read_text(encoding="utf-8") + f"{path},,\n", encoding="utf-8")


class Fixture:
    """A libs folder, a staging folder and a lock, in a temporary folder.

    Upstream's libs holds urllib3 2.7.0, requests, which asks for
    urllib3<3, and charset-normalizer; the staging folder holds urllib3
    2.8.0, which the lock pins. Each case then changes them.
    """

    def __init__(self, case: unittest.TestCase) -> None:
        """Write the fixture, which case's clean-up removes."""
        tmp = tempfile.TemporaryDirectory()
        case.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.libs, self.staging, self.lock = root / "libs", root / "staging", root / "vendored.lock"
        install(self.libs, Pkg("urllib3", "2.7.0", {"urllib3/__init__.py": "2.7.0\n", "urllib3/old_only.py": "\n"}))
        install(
            self.libs,
            Pkg(
                "requests",
                "2.34.2",
                {"requests/__init__.py": "\n"},
                ["urllib3<3,>=1.26", 'urllib3<2; extra == "old"', "charset_normalizer<4,>=2"],
            ),
        )
        install(self.libs, Pkg("charset-normalizer", "3.4.7", {"charset_normalizer/__init__.py": "\n"}))
        install(self.staging, Pkg("urllib3", "2.8.0", {"urllib3/__init__.py": "2.8.0\n"}))
        self.pin("urllib3", "2.8.0")

    def pin(self, name: str, version: str) -> None:
        """Make the lock pin name at version alone."""
        self.lock.write_text(LOCK.format(name=name, version=version), encoding="utf-8")

    def restage(self, pkg: Pkg) -> None:
        """Make the staging folder hold pkg alone."""
        for path in sorted(self.staging.rglob("*"), reverse=True):
            if path.is_dir():
                path.rmdir()
            else:
                path.unlink()
        install(self.staging, pkg)

    def run(self) -> subprocess.CompletedProcess[str]:
        """Run the script as the build runs it."""
        argv = [sys.executable, "-I", str(SCRIPT), str(self.libs), str(self.staging), str(self.lock)]
        return subprocess.run(argv, capture_output=True, text=True, check=False)  # noqa: S603 # this Python, the script beside this file, and the fixture's own paths


class TestReplaces(unittest.TestCase):
    """Replacements that succeed."""

    def test_replaces(self) -> None:
        """The old copy's folder and .dist-info go, a stray file with them, and the new release is all that is left."""
        f = Fixture(self)
        (f.libs / "urllib3" / "stray.py").write_text("", encoding="utf-8")
        # A script pip put outside the folder, as Bazarr's alembic lists
        # one: another package's, so none of the script's business
        add_record(f.libs / "charset-normalizer-3.4.7.dist-info", "../../bin/normalizer")
        res = f.run()
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("replace-libs: requests 2.34.2 asks for urllib3<3,>=1.26: libs has 2.8.0\n", res.stdout)
        self.assertIn("replace-libs: urllib3 2.7.0 replaced with 2.8.0\n", res.stdout)
        self.assertNotIn("extra", res.stdout, "a requirement of an extra is not checked")
        self.assertNotIn("charset", res.stdout, "a requirement on a package no pin names is not checked")
        for gone in ("urllib3-2.7.0.dist-info", "urllib3/old_only.py", "urllib3/stray.py"):
            self.assertFalse((f.libs / gone).exists(), gone)
        self.assertEqual((f.libs / "urllib3" / "__init__.py").read_text(encoding="utf-8"), "2.8.0\n")
        self.assertTrue((f.libs / "urllib3-2.8.0.dist-info" / "RECORD").is_file())
        self.assertTrue((f.libs / "requests" / "__init__.py").is_file(), "requests, which no pin names, was touched")
        self.assertTrue((f.libs / "requests-2.34.2.dist-info").is_dir())

    def test_import_name_differs(self) -> None:
        """A package whose folder is not its name, as dnspython's dns/, is found by its .dist-info, and replaced."""
        f = Fixture(self)
        install(f.libs, Pkg("dnspython", "2.8.0", {"dns/__init__.py": "2.8.0\n", "dns/old.py": "\n"}))
        f.restage(Pkg("dnspython", "2.9.2", {"dns/__init__.py": "2.9.2\n"}))
        f.pin("dnspython", "2.9.2")
        res = f.run()
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("replace-libs: dnspython 2.8.0 replaced with 2.9.2\n", res.stdout)
        self.assertEqual((f.libs / "dns" / "__init__.py").read_text(encoding="utf-8"), "2.9.2\n")
        for gone in ("dns/old.py", "dnspython-2.8.0.dist-info"):
            self.assertFalse((f.libs / gone).exists(), gone)
        self.assertTrue(
            (f.libs / "urllib3-2.7.0.dist-info").is_dir(), "urllib3, which the lock no longer pins, was touched"
        )

    def test_nothing_pinned(self) -> None:
        """A lock with no pin leaves libs as it is."""
        f = Fixture(self)
        f.lock.write_text("# Generated\n", encoding="utf-8")
        res = f.run()
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("pins nothing", res.stdout)
        self.assertTrue((f.libs / "urllib3-2.7.0.dist-info").is_dir())


class TestRefuses(unittest.TestCase):
    """Each way the replacement must fail: exit 1, naming what is wrong."""

    def refuses(self, f: Fixture, want: str, *, untouched: bool) -> None:
        """Run the script on f, and check it fails naming want, and, where untouched, before it changed libs."""
        res = f.run()
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn(want, res.stderr)
        if untouched:
            self.assertTrue((f.libs / "urllib3" / "old_only.py").is_file(), "the script changed libs before it failed")
            self.assertTrue((f.libs / "urllib3-2.7.0.dist-info").is_dir(), "the script changed libs before it failed")

    def test_caught_up(self) -> None:
        """Upstream's copy as new as the pin: the pin helps nothing, and goes."""
        f = Fixture(self)
        f.pin("urllib3", "2.7.0")
        f.restage(Pkg("urllib3", "2.7.0", {"urllib3/__init__.py": "\n"}))
        self.refuses(
            f,
            "upstream's libs has urllib3 2.7.0, as new as vendored.lock's 2.7.0 or newer: remove its pin",
            untouched=True,
        )

    def test_not_vendored(self) -> None:
        """A pin for a package upstream does not vendor."""
        f = Fixture(self)
        f.pin("idna", "3.20")
        f.restage(Pkg("idna", "3.20", {"idna/__init__.py": "\n"}))
        self.refuses(f, "upstream's libs holds 0 copies of idna, not one", untouched=True)

    def test_twice_in_libs(self) -> None:
        """Two copies of the package in libs."""
        f = Fixture(self)
        install(f.libs, Pkg("urllib3", "1.26.0", {"urllib3/x.py": "\n"}))
        self.refuses(f, "upstream's libs holds 2 copies of urllib3, not one", untouched=True)

    def test_none_staged(self) -> None:
        """No staged release of the package."""
        f = Fixture(self)
        f.restage(Pkg("idna", "3.20", {"idna/__init__.py": "\n"}))
        self.refuses(f, "the staging folder holds 0 copies of urllib3, not one", untouched=True)

    def test_wrong_staged(self) -> None:
        """A staged release that is not the pin."""
        f = Fixture(self)
        f.restage(Pkg("urllib3", "2.7.1", {"urllib3/__init__.py": "\n"}))
        self.refuses(f, "the staging folder has urllib3 2.7.1, not vendored.lock's 2.8.0", untouched=True)

    def test_stray_staged(self) -> None:
        """A staged file no release lists, as a script pip puts in bin/."""
        f = Fixture(self)
        (f.staging / "bin").mkdir()
        (f.staging / "bin" / "tool").write_text("", encoding="utf-8")
        self.refuses(f, "the staging folder holds files no release lists: bin/tool", untouched=True)

    def test_shared_folder(self) -> None:
        """A folder another package's files are in too, as a namespace package's."""
        f = Fixture(self)
        install(f.libs, Pkg("urllib3-extras", "1.0", {"urllib3/contrib/extra.py": "\n"}))
        self.refuses(f, "urllib3's urllib3 in upstream's libs is another package's too", untouched=True)

    def test_unowned_path(self) -> None:
        """A path the new release brings that libs holds already, and no package lists."""
        f = Fixture(self)
        f.restage(Pkg("urllib3", "2.8.0", {"urllib3/__init__.py": "\n", "urllib3_compat.py": "\n"}))
        (f.libs / "urllib3_compat.py").write_text("", encoding="utf-8")
        self.refuses(f, "urllib3 2.8.0 brings urllib3_compat.py, which upstream's libs holds already", untouched=True)

    def test_record_escapes(self) -> None:
        """A RECORD of the package naming a path outside its folder."""
        f = Fixture(self)
        add_record(f.libs / "urllib3-2.7.0.dist-info", "../../bin/x")
        self.refuses(f, "urllib3's RECORD lists ../../bin/x, outside its folder", untouched=True)

    def test_range_refuses(self) -> None:
        """A vendored package asking for a version the pin is not."""
        f = Fixture(self)
        install(f.libs, Pkg("botocore", "1.0", {"botocore/__init__.py": "\n"}, ["urllib3<2.8"]))
        self.refuses(f, "botocore 1.0 asks for urllib3<2.8, and libs has 2.8.0", untouched=False)

    def test_needs_missing(self) -> None:
        """The new release asking for a package libs lacks."""
        f = Fixture(self)
        f.restage(Pkg("urllib3", "2.8.0", {"urllib3/__init__.py": "\n"}, ["h3>=1"]))
        self.refuses(f, "urllib3 2.8.0 asks for h3>=1, and libs has none", untouched=False)


if __name__ == "__main__":
    unittest.main(verbosity=2)
