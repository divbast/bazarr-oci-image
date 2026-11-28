# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

"""Install vendored.lock's releases over upstream's copies in Bazarr's libs/.

Usage: python3 -I replace_libs.py LIBS STAGING LOCK

LIBS is Bazarr's libs/ folder, which Bazarr puts in front of sys.path, so
the copies it holds are the ones that run. STAGING is a folder pip
installed LOCK's releases into, with --target and nothing else. For each
package LOCK pins, the copy in LIBS, its files as its RECORD lists them
and its .dist-info, goes, and the release in STAGING takes its place.

It fails, changing nothing, unless LIBS holds one copy of each package,
older than its pin, and STAGING that pin alone; or when a folder either
names is another package's too. Then it fails unless LIBS holds each
package at its pin alone, with no file of the old copy left that the new
one does not list, and every requirement of each package in LIBS on one
of them, and of each of them on any package, is met there. pip check
cannot be asked, as LIBS is no environment pip installed. A requirement
is read as pip check reads it: with no extra, on this Python and machine.
"""

import csv
import re
import shutil
import sys
from dataclasses import dataclass
from importlib.metadata import Distribution, distributions
from pathlib import Path

# The build venv has packaging, as meson-python needs it; the lint
# environment does not.
from packaging.requirements import InvalidRequirement, Requirement  # ty: ignore[import-not-found]
from packaging.utils import canonicalize_name  # ty: ignore[import-not-found]
from packaging.version import Version  # ty: ignore[import-not-found]

USAGE = "usage: replace_libs.py LIBS STAGING LOCK"
PIN = re.compile(r"^([A-Za-z0-9][A-Za-z0-9._-]*)==(\S+)")


class ReplaceError(Exception):
    """What stops the replacement, as the build's error says it."""


@dataclass(frozen=True)
class Copy:
    """One package's .dist-info, read before anything is removed."""

    name: str
    version: str
    files: frozenset[str]

    @property
    def tops(self) -> set[str]:
        """Return the names in the package's folder that its files sit under."""
        return {p.split("/")[0] for p in self.files}


def say(line: str) -> None:
    """Write one line to stdout, which the build log keeps."""
    sys.stdout.write(line + "\n")


def read_pins(lock: Path) -> dict[str, Version]:
    """Return each package the lock pins, by its normalised name."""
    pins = {}
    for line in lock.read_text(encoding="utf-8").splitlines():
        if m := PIN.match(line):
            pins[canonicalize_name(m.group(1))] = Version(m.group(2))
    return pins


def by_name(folder: Path) -> dict[str, list[Distribution]]:
    """Return every .dist-info in folder, by its package's normalised name."""
    out: dict[str, list[Distribution]] = {}
    for dist in distributions(path=[str(folder)]):
        out.setdefault(canonicalize_name(dist.metadata["Name"]), []).append(dist)
    return out


def recorded(dist: Distribution, *, strict: bool = True) -> set[str]:
    """Return the paths dist's RECORD lists, relative to its folder.

    A path outside the folder, as pip writes for a script it puts in
    bin/, fails when strict, for a package this replaces, and is left out
    otherwise: it is no file in the folder. RECORD is read here, not
    through Distribution.files, which some Pythons give without such paths.
    """
    text = dist.read_text("RECORD")
    if not text:
        msg = f"{dist.metadata['Name']} has no RECORD, so nothing says which files are its"
        raise ReplaceError(msg)
    paths = set()
    for row in csv.reader(text.splitlines()):
        if not row:
            continue
        p = row[0]
        if p.startswith("/") or ".." in p.split("/"):
            if not strict:
                continue
            msg = f"{dist.metadata['Name']}'s RECORD lists {p}, outside its folder"
            raise ReplaceError(msg)
        paths.add(p)
    return paths


def read_copy(dist: Distribution, *, strict: bool = True) -> Copy:
    """Return what dist's .dist-info says, before its files go."""
    return Copy(dist.metadata["Name"], dist.version, frozenset(recorded(dist, strict=strict)))


def files_under(folder: Path, names: set[str]) -> set[str]:
    """Return every file under each of names in folder, relative to it."""
    out = set()
    for name in names:
        path = folder / name
        if path.is_file():
            out.add(name)
        elif path.is_dir():
            out.update(p.relative_to(folder).as_posix() for p in path.rglob("*") if not p.is_dir())
    return out


def one(found: dict[str, list[Distribution]], name: str, where: str) -> Copy:
    """Return the one .dist-info of name in found, or fail naming where."""
    dists = found.get(name, [])
    if len(dists) != 1:
        msg = f"{where} holds {len(dists)} copies of {name}, not one"
        raise ReplaceError(msg)
    return read_copy(dists[0])


def check(libs: Path, staging: Path, pins: dict[str, Version]) -> tuple[dict[str, Copy], dict[str, Copy]]:
    """Return the old copy and the new release of each pin, or fail before anything changes."""
    found, staged = by_name(libs), by_name(staging)
    old = {name: one(found, name, "upstream's libs") for name in pins}
    new = {name: one(staged, name, "the staging folder") for name in pins}
    for name, pin in pins.items():
        if Version(old[name].version) >= pin:
            msg = (
                f"upstream's libs has {name} {old[name].version}, as new as vendored.lock's {pin} or newer: "
                "remove its pin"
            )
            raise ReplaceError(msg)
        if Version(new[name].version) != pin:
            msg = f"the staging folder has {name} {new[name].version}, not vendored.lock's {pin}"
            raise ReplaceError(msg)
    extra = {p.relative_to(staging).as_posix() for p in staging.rglob("*") if not p.is_dir()}
    extra -= set().union(*(c.files for c in new.values()))
    if extra:
        msg = "the staging folder holds files no release lists: " + ", ".join(sorted(extra))
        raise ReplaceError(msg)
    # A folder another package shares, as a namespace package, would lose
    # that package's files
    others = set().union(*(read_copy(d, strict=False).tops for n, ds in found.items() if n not in pins for d in ds))
    for name in pins:
        if shared := (old[name].tops | new[name].tops) & others:
            msg = f"{name}'s {', '.join(sorted(shared))} in upstream's libs is another package's too"
            raise ReplaceError(msg)
        # A path the new release brings that libs holds and no package
        # lists, which copying in would stop on halfway
        if unowned := sorted(t for t in new[name].tops - old[name].tops if (libs / t).exists()):
            msg = f"{name} {new[name].version} brings {', '.join(unowned)}, which upstream's libs holds already"
            raise ReplaceError(msg)
    return old, new


def replace(libs: Path, staging: Path, old: dict[str, Copy], new: dict[str, Copy]) -> None:
    """Remove each old copy's files and folders, then copy each new release in."""
    for copy in old.values():
        for name in copy.tops:
            path = libs / name
            if path.is_dir():
                shutil.rmtree(path)
            else:
                path.unlink(missing_ok=True)
    for copy in new.values():
        for name in sorted(copy.tops):
            src, dst = staging / name, libs / name
            if dst.exists():
                msg = f"{dst} is still there"
                raise ReplaceError(msg)
            if src.is_dir():
                shutil.copytree(src, dst, symlinks=True)
            else:
                shutil.copy2(src, dst)


def met(requirement: Requirement, found: dict[str, list[Distribution]]) -> bool | None:
    """Return whether requirement is met in found, or None when it does not apply."""
    if requirement.marker is not None and not requirement.marker.evaluate({"extra": ""}):
        return None
    dists = found.get(canonicalize_name(requirement.name), [])
    return any(requirement.specifier.contains(d.version, prereleases=True) for d in dists)


def unmet(found: dict[str, list[Distribution]], pins: dict[str, Version]) -> list[str]:
    """Return each requirement on a pinned package, or of one, that found does not meet."""
    errors = []
    for name, dists in sorted(found.items()):
        for dist in dists:
            for entry in dist.requires or []:
                try:
                    req = Requirement(entry)
                except InvalidRequirement as e:
                    # Only a requirement on a pinned package is this check's
                    if canonicalize_name(re.split(r"[^A-Za-z0-9._-]", entry, maxsplit=1)[0]) in pins:
                        errors.append(f"{name} {dist.version} asks {entry!r}, which cannot be read: {e}")
                    continue
                asked = canonicalize_name(req.name)
                if (name not in pins and asked not in pins) or (ok := met(req, found)) is None:
                    continue
                have = ", ".join(d.version for d in found.get(asked, [])) or "none"
                if ok:
                    say(f"replace-libs: {name} {dist.version} asks for {req.name}{req.specifier}: libs has {have}")
                else:
                    errors.append(f"{name} {dist.version} asks for {req.name}{req.specifier}, and libs has {have}")
    return errors


def verify(libs: Path, pins: dict[str, Version], old: dict[str, Copy]) -> list[str]:
    """Return what is wrong with libs once replaced, each a line, or nothing."""
    found = by_name(libs)
    errors = []
    for name, pin in pins.items():
        versions = [d.version for d in found.get(name, [])]
        if versions != [str(pin)]:
            errors.append(f"libs holds {name} at {', '.join(versions) or 'no version'}, not {pin} alone")
            continue
        stale = files_under(libs, old[name].tops) - recorded(found[name][0])
        errors.extend(f"{name} {old[name].version}'s {p} is still in libs" for p in sorted(stale))
    return errors + unmet(found, pins)


def main(argv: list[str]) -> int:
    """Run the replacement, and return the exit status."""
    if len(argv) != 3:  # noqa: PLR2004 # LIBS, STAGING and LOCK
        sys.stderr.write(USAGE + "\n")
        return 2
    libs, staging, lock = (Path(a) for a in argv)
    pins = read_pins(lock)
    if not pins:
        say("replace-libs: vendored.lock pins nothing, so libs stays as upstream ships it")
        return 0
    try:
        old, new = check(libs, staging, pins)
        replace(libs, staging, old, new)
        errors = verify(libs, pins, old)
    except ReplaceError as e:
        sys.stderr.write(f"ERROR: {e}\n")
        return 1
    if errors:
        sys.stderr.write("ERROR: libs is not as vendored.lock pins it:\n" + "".join(f"  {e}\n" for e in errors))
        return 1
    for name, pin in pins.items():
        say(f"replace-libs: {name} {old[name].version} replaced with {pin}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
