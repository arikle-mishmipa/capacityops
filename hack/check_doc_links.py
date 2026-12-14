#!/usr/bin/env python3
"""Fail on a relative Markdown link or anchor that does not resolve.

Usage (from the repository root): python3 -I hack/check_doc_links.py
External (http, https, mailto) links are not fetched.
"""
import os
import re
import subprocess
import sys


def markdown_files():
    out = subprocess.run(["git", "ls-files", "-co", "--exclude-standard", "*.md"],
                         check=True, capture_output=True, text=True).stdout
    return sorted(f for f in set(out.split()) if os.path.exists(f))


def anchors(path):
    found = set()
    with open(path, encoding="utf-8") as handle:
        for line in handle:
            heading = re.match(r"^#{1,6}\s+(.*)", line)
            if heading:
                text = re.sub(r"[^\w\- ]", "", heading.group(1).strip().lower())
                found.add(text.replace(" ", "-"))
            found.update(re.findall(r'<a (?:name|id)="([^"]+)"', line))
    return found


def main():
    files, bad = markdown_files(), 0
    for name in files:
        with open(name, encoding="utf-8") as handle:
            text = re.sub(r"```.*?```", "", handle.read(), flags=re.S)
        for url in re.findall(r"\]\(([^)\s]+)\)", text):
            if re.match(r"(https?|mailto):", url):
                continue
            path, _, fragment = url.partition("#")
            target = os.path.normpath(os.path.join(os.path.dirname(name), path)) if path else name
            if not os.path.exists(target):
                print(f"{name}: missing {url}")
                bad += 1
            elif fragment and target.endswith(".md") and fragment not in anchors(target):
                print(f"{name}: no such anchor {url}")
                bad += 1
    print(f"checked {len(files)} files, {bad} problems")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
