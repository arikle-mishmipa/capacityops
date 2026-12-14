#!/usr/bin/env python3
"""Build the manual release assets and the release text from one commit.

Usage (from the repository root):
  python3 -I hack/build_release.py <git-ref> <tag> <output-dir> [validation.md]

Everything is read from <git-ref>, never from the working tree. Relative links
in the release notes become links to <tag> on GitHub, and every one must exist
in that commit. validation.md, if given, is appended to the release text (the CI
results of the release commit, which the commit itself cannot contain).
Creates nothing on GitHub.
"""
import hashlib
import os
import posixpath
import re
import subprocess
import sys

REPO = "https://github.com/arikle-mishmipa/capacityops"
NOTES = "docs/release/v1.0.0-alpha.1/release-notes.md"
NOTICES = ["NOTICE.md", "THIRD_PARTY_NOTICES.md"]


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True).stdout


def main():
    if len(sys.argv) not in (4, 5):
        sys.exit(__doc__)
    ref, tag, out = sys.argv[1:4]
    os.makedirs(out, exist_ok=True)
    commit = git("rev-parse", f"{ref}^{{commit}}").decode().strip()
    files = set(git("ls-tree", "-r", "--name-only", commit).decode().split("\n"))

    def absolute(match):
        url = match.group(1)
        if re.match(r"(https?|mailto):", url) or url.startswith("#"):
            return match.group(0)
        path, sep, fragment = url.partition("#")
        target = posixpath.normpath(posixpath.join(posixpath.dirname(NOTES), path))
        if target not in files:
            sys.exit(f"release notes link to {url}, which is not in {commit[:7]}")
        return f"]({REPO}/blob/{tag}/{target}{sep}{fragment})"

    notes = git("show", f"{commit}:{NOTES}").decode()
    body = re.sub(r"\]\(([^)\s]+)\)", absolute, notes.split("\n", 1)[1]).lstrip("\n")
    if len(sys.argv) == 5:
        with open(sys.argv[4], encoding="utf-8") as handle:
            body = body.rstrip("\n") + "\n\n" + handle.read()
    with open(os.path.join(out, "release-body.md"), "w", encoding="utf-8") as handle:
        handle.write(body)

    archive = f"capacityops-{tag[1:]}-source.tar.gz"
    git("archive", "--format=tar.gz", f"--prefix=capacityops-{tag[1:]}/", "-o", os.path.abspath(os.path.join(out, archive)), commit)
    for name in NOTICES:
        with open(os.path.join(out, name), "wb") as handle:
            handle.write(git("show", f"{commit}:{name}"))
    with open(os.path.join(out, "SHA256SUMS"), "w", encoding="utf-8") as sums:
        for name in [archive, *NOTICES]:
            with open(os.path.join(out, name), "rb") as handle:
                sums.write(f"{hashlib.sha256(handle.read()).hexdigest()}  {name}\n")
    print(f"built from {commit} into {out}")
    print(open(os.path.join(out, "SHA256SUMS"), encoding="utf-8").read(), end="")


if __name__ == "__main__":
    main()
