# Publication procedure for v1.0.0-alpha.1

**Status: prepared, not executed.** Every step that changes GitHub (push, pull request, merge, settings, labels, issues, tag, release) needs the owner's explicit approval first. Commands assume the `gh` CLI is authenticated as `arikle-mishmipa` and are run from the repository root.

## 1. Release candidate

| | |
|---|---|
| Version | `v1.0.0-alpha.1` |
| Title | CapacityOps v1.0.0-alpha.1 \| First Public Technical Preview |
| GitHub release type | pre-release |
| Baseline | `main` at `6633f85` (Phase D merged) |
| Release-candidate branch | `release/v1.0.0-alpha.1`: baseline + security dependency update + release documentation |
| Release commit | the merge commit of the release pull request into `main` (known only after the merge) |

## 2. Checklist

| # | Step | Gate |
|---|---|---|
| 1 | Owner reviews the release-readiness report and the branch | owner |
| 2 | Push the branch; Tests and Lint pass on it | owner approves push |
| 3 | Run Kind e2e (`suite: all`) on the branch; gate scenarios 44/44 and HPA experiment 9/9. The release validation workflow (documentation, vulnerability scans, quick start) runs on push | must pass |
| 4 | Record the commit and run IDs in the pull request description (not in a file: a commit cannot contain its own CI result) | |
| 5 | Open the release pull request; CI passes | owner approves PR |
| 6 | Owner approves the merge; merge with a merge commit | owner |
| 6a | **Validate the release commit**: Tests, Lint and release validation run on the push to `main`; run Kind e2e on `main` by hand. All must pass before tagging | must pass |
| 7 | Apply repository settings (§4) | owner approves |
| 8 | Create labels, milestones and issues (§5) | owner approves |
| 9 | Tag the merge commit, create the draft pre-release with notes and assets (§6) | owner approves |
| 10 | Owner reviews the draft and publishes it | owner |

## 3. Commands: branch, CI and pull request

```bash
# 2. push the release-candidate branch (Tests and Lint run on push)
git push -u origin release/v1.0.0-alpha.1
gh run list --branch release/v1.0.0-alpha.1 --limit 4

# 3. Kind e2e on GitHub-hosted runners (one Kind job at a time, 30 minutes per job)
gh workflow run kind-e2e.yml --ref release/v1.0.0-alpha.1 -f suite=all
gh run list --workflow kind-e2e.yml --branch release/v1.0.0-alpha.1 --limit 1
gh run watch <run-id>
gh run download <run-id> -n kind-e2e-evidence -D /tmp/rc-gate
gh run download <run-id> -n kind-hpa-evidence -D /tmp/rc-hpa

# 5. pull request
gh pr create --base main --head release/v1.0.0-alpha.1 \
  --title "Release preparation: v1.0.0-alpha.1 (First Public Technical Preview)" \
  --body-file docs/release/v1.0.0-alpha.1/pull-request.md

# 6. after approval: merge with a merge commit, keep history
gh pr merge <pr-number> --merge
git fetch origin && git switch main && git pull --ff-only
git log --oneline -1          # this is the release commit

# 6a. validate that exact commit before tagging it
gh workflow run kind-e2e.yml --ref main -f suite=all
gh run list --branch main --commit "$(git rev-parse HEAD)"   # all four workflows must succeed
```

## 4. Repository settings (recommendations)

| Setting | Current | Proposed | Command |
|---|---|---|---|
| Description | "Kubernetes operator that gates progressive-delivery rollouts on namespace ResourceQuota capacity (Flagger confirm-rollout integration)" | "Predictive Kubernetes deployment safety operator protecting production capacity during managed application releases." | `gh repo edit --description "…"` |
| Topics | none | kubernetes, kubernetes-operator, devops, sre, platform-engineering, gitops, flagger, blue-green-deployment, capacity-management, resource-quota, golang, helm, reliability-engineering | `gh repo edit --add-topic kubernetes --add-topic kubernetes-operator …` |
| Private vulnerability reporting | off | on (SECURITY.md relies on it) | `gh api -X PUT repos/arikle-mishmipa/capacityops/private-vulnerability-reporting` |
| Wiki | on, unused | off | `gh repo edit --enable-wiki=false` |
| Projects | on, unused | off unless used | `gh repo edit --enable-projects=false` |
| Delete head branches on merge | off | on | `gh repo edit --delete-branch-on-merge` |
| Branch protection on `main` | none | require a pull request, require the `Tests` and `Lint` checks, block force pushes and deletion; no required reviewers while there is one maintainer | see below |
| Social preview | none | optional 1280×640 image with the name and tagline; uploaded in Settings → General (no API) | manual |

The topic `helm` is proposed by the brief, but this release has no Helm chart; add it only when a chart ships.

Branch protection (applies to the owner too; review before applying):

```bash
gh api -X PUT repos/arikle-mishmipa/capacityops/branches/main/protection --input - <<'EOF'
{
  "required_status_checks": {"strict": true, "contexts": ["Run on Ubuntu"]},
  "enforce_admins": false,
  "required_pull_request_reviews": null,
  "restrictions": null,
  "allow_force_pushes": false,
  "allow_deletions": false
}
EOF
```

Both the `Tests` and `Lint` workflows name their job "Run on Ubuntu", so GitHub reports two check runs with the same name and a required check of that name cannot tell them apart. Before applying, rename the jobs (for example `tests` and `lint`) in a reviewed pull request, then list both names here. Check names with `gh pr checks <pr-number>`.

## 5. Labels, milestones and issues

From [backlog.md](backlog.md):

```bash
R=arikle-mishmipa/capacityops
while IFS='|' read -r name color desc; do
  gh label create "$name" --repo "$R" --color "$color" --description "$desc"
done <<'EOF'
security|b60205|Security-relevant defect or hardening
performance|fbca04|Latency, API load, object size
known-limitation|c5def5|Documented limitation of the current design
compatibility|bfdadc|Results or support for other versions and platforms
priority/P0|b60205|Blocks the next release or is an active security risk
priority/P1|d93f0b|Required for the next planned release
priority/P2|fbca04|Planned; should be in a near release
priority/P3|0e8a16|Later or opportunistic
area/capacity|1d76db|Capacity engine and quota semantics
area/reservation|1d76db|Ledger, queue, lifecycle, recovery
area/admission|1d76db|Admission policies and enforcement
area/flagger|1d76db|Flagger gate and Canary lifecycle
area/storage|1d76db|Storage preflight
area/observability|1d76db|Metrics, events, logs
area/openshift|1d76db|OpenShift and shared quota
area/helm|1d76db|Helm chart and installation
area/ci|1d76db|CI, release engineering, supply chain
EOF

for m in "v1.0.0-alpha.2|Safety and reliability stabilization" \
         "v1.0.0-beta.1|Observability and comprehensive regression" \
         "v1.0.0-rc.1|Realistic platform and cloud validation" \
         "v1.0.0|Stable release after explicit production-readiness criteria"; do
  gh api -X POST "repos/$R/milestones" -f title="${m%%|*}" -f description="${m#*|}"
done

# one issue per row of backlog.md, for example:
gh issue create --repo "$R" \
  --title "Refuse a new pod template while an approved release holds its reservation (KI-3, R5, R30)" \
  --label bug --label priority/P1 --label area/admission --label area/flagger \
  --milestone v1.0.0-alpha.2 --body-file <(sed -n '/^\*\*1\. /,/^$/p' docs/release/v1.0.0-alpha.1/backlog.md)
```

## 6. Tag, draft release and assets

```bash
V=v1.0.0-alpha.1
SHA=$(git rev-parse origin/main)            # the release commit after the merge
git tag -a "$V" "$SHA" -m "CapacityOps $V | First Public Technical Preview"
git push origin "$V"

# Assets: a source archive built from the tag, its checksum, and the notices.
mkdir -p /tmp/capacityops-$V
git archive --format=tar.gz --prefix="capacityops-${V#v}/" "$V" > /tmp/capacityops-$V/capacityops-${V#v}-source.tar.gz
cp NOTICE.md THIRD_PARTY_NOTICES.md /tmp/capacityops-$V/
(cd /tmp/capacityops-$V && shasum -a 256 capacityops-${V#v}-source.tar.gz NOTICE.md THIRD_PARTY_NOTICES.md > SHA256SUMS)

# Release body with absolute links to the tag
B="https://github.com/arikle-mishmipa/capacityops/blob/$V"
sed -e "s#](\.\./\.\./\.\./#]($B/#g" -e "s#](\.\./\.\./#]($B/docs/#g" \
  docs/release/v1.0.0-alpha.1/release-notes.md | sed '1d' > /tmp/capacityops-$V/body.md

gh release create "$V" --verify-tag --draft --prerelease \
  --title "CapacityOps v1.0.0-alpha.1 | First Public Technical Preview" \
  --notes-file /tmp/capacityops-$V/body.md \
  /tmp/capacityops-$V/capacityops-${V#v}-source.tar.gz /tmp/capacityops-$V/SHA256SUMS \
  /tmp/capacityops-$V/NOTICE.md /tmp/capacityops-$V/THIRD_PARTY_NOTICES.md

# 10. after the owner reviews the draft
gh release edit "$V" --draft=false
```

## 7. Release assets

| Asset | Included | Notes |
|---|---|---|
| Source archive built from the tag, with SHA-256 | yes | `git archive` of the exact release commit; GitHub's automatic archives are also available |
| `NOTICE.md`, `THIRD_PARTY_NOTICES.md` | yes | also inside the source |
| Container images (amd64, arm64) | **no** | not published in this release; users build from source |
| Helm chart package | **no** | no chart in this release |
| Binaries | **no** | the operator runs only as a container in a cluster |
| SBOM | **no** | the Go dependency inventory is in `THIRD_PARTY_NOTICES.md`; SBOMs come with published images (backlog #5, #14) |
| Vulnerability scan results | yes, as documentation | `docs/test-results.md` §3 |
| Build provenance, signatures | **no** | nothing is published to sign; planned with published images (backlog #14) |

## 8. Rollback of a publication

- A draft release can be deleted: `gh release delete v1.0.0-alpha.1`.
- After publication, prefer marking the release as superseded in its notes over deleting it. If the tag must go, `gh release delete v1.0.0-alpha.1 --cleanup-tag` removes the release and the tag; clones that fetched the tag keep it.
- The merge into `main` is reverted with `git revert -m 1 <merge-commit>` in a new pull request; history is not rewritten.
