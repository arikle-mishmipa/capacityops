#!/usr/bin/env python3
"""Create the labels, milestones and issues listed in a release backlog file.

Usage (from the repository root):
  python3 -I hack/publish_backlog.py                 # print the plan only
  python3 -I hack/publish_backlog.py --apply         # create what is missing

With --apply it needs an authenticated gh CLI. Labels, milestones and issues
that already exist (matched by name or title) are left unchanged, so a run that
stopped part way can be repeated.
"""
import argparse
import json
import re
import subprocess
import sys

REPO = "arikle-mishmipa/capacityops"
VERSION = "v1.0.0-alpha.1"
BACKLOG = f"docs/release/{VERSION}/backlog.md"
RELEASED = {
    "Confirmed defect": f"**Released version:** present in {VERSION}.",
    "Known limitation": f"**Released version:** applies to {VERSION}.",
    "Unverified risk": f"**Released version:** not yet tested whether {VERSION} is affected.",
    "Future enhancement": f"**Released version:** not part of {VERSION}.",
}


def section(text, start, end):
    begin = text.index(start)
    return text[begin:text.index(end, begin)]


def table_rows(block):
    rows = [[c.strip().strip("`") for c in line.strip().strip("|").split("|")]
            for line in block.splitlines() if line.startswith("|")]
    return rows[2:]  # header and separator


def parse(path):
    with open(path, encoding="utf-8") as handle:
        text = handle.read()
    labels = table_rows(section(text, "## Labels", "## Milestones"))
    milestones = table_rows(section(text, "## Milestones", "## Issues"))
    issues = []
    texts = text[text.index("## Issue texts"):]
    for chunk in re.split(r"^### ", texts, flags=re.M)[1:]:
        heading, rest = chunk.split("\n", 1)
        number, title = heading.split(". ", 1)
        labels_line = re.search(r"^- Labels: (.+)$", rest, re.M).group(1)
        milestone = re.search(r"^- Milestone: (.+)$", rest, re.M).group(1)
        body = rest[rest.index("**Category:**"):].strip()
        category = re.match(r"\*\*Category:\*\* (.+)", body).group(1).strip()
        body = body.replace("\n", f"\n\n{RELEASED[category]}\n", 1)
        body += (f"\n\nDetails: [known issues](https://github.com/{REPO}/blob/{VERSION}/KNOWN_ISSUES.md)"
                 f" · [roadmap](https://github.com/{REPO}/blob/{VERSION}/ROADMAP.md)")
        issues.append({"number": int(number), "title": title.strip(), "body": body,
                       "labels": [x.strip() for x in labels_line.split(",")],
                       "milestone": None if milestone.strip() == "—" else milestone.strip()})
    return labels, milestones, issues


def gh(*args):
    return subprocess.run(["gh", *args], check=True, capture_output=True, text=True).stdout


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--apply", action="store_true", help="create what is missing on GitHub")
    apply = parser.parse_args().apply

    labels, milestones, issues = parse(BACKLOG)
    default = {"bug", "enhancement", "documentation"}
    known = default | {row[0] for row in labels}
    names = {row[0] for row in milestones}
    for issue in issues:
        unknown = set(issue["labels"]) - known
        if unknown or (issue["milestone"] and issue["milestone"] not in names):
            sys.exit(f"issue {issue['number']}: unknown label or milestone {unknown or issue['milestone']}")
    if [i["number"] for i in issues] != list(range(1, len(issues) + 1)):
        sys.exit("issue numbers are not consecutive")
    print(f"plan: {len(labels)} labels, {len(milestones)} milestones, {len(issues)} issues in {REPO}")

    if not apply:
        for row in labels:
            print(f"  label      {row[0]} ({row[1]})")
        for row in milestones:
            print(f"  milestone  {row[0]}")
        for issue in issues:
            print(f"  issue {issue['number']:>2}   [{issue['milestone'] or 'no milestone'}] {issue['title']}")
        print("nothing was created; run with --apply to create")
        return

    have_labels = {x["name"] for x in json.loads(gh("label", "list", "--repo", REPO, "--limit", "200", "--json", "name"))}
    for name, colour, description in labels:
        if name not in have_labels:
            gh("label", "create", name, "--repo", REPO, "--color", colour, "--description", description)
            print(f"created label {name}")
    have_milestones = {x["title"] for x in json.loads(gh("api", f"repos/{REPO}/milestones?state=all&per_page=100"))}
    for title, description in milestones:
        if title not in have_milestones:
            gh("api", "-X", "POST", f"repos/{REPO}/milestones", "-f", f"title={title}", "-f", f"description={description}")
            print(f"created milestone {title}")
    have_issues = {x["title"] for x in json.loads(
        gh("issue", "list", "--repo", REPO, "--state", "all", "--limit", "500", "--json", "title"))}
    for issue in issues:
        if issue["title"] in have_issues:
            print(f"exists: {issue['title']}")
            continue
        args = ["issue", "create", "--repo", REPO, "--title", issue["title"], "--body", issue["body"]]
        for label in issue["labels"]:
            args += ["--label", label]
        if issue["milestone"]:
            args += ["--milestone", issue["milestone"]]
        print(f"issue {issue['number']}: {gh(*args).strip()}")


if __name__ == "__main__":
    main()
