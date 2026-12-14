# Publication procedure for v1.0.0-alpha.1

**Completed on 2026-12-14** ([release](https://github.com/arikle-mishmipa/capacityops/releases/tag/v1.0.0-alpha.1)). Kept as a record; do not run it again.

The merge of the release pull request is the last step of preparation. **Every step below changes GitHub and needs the owner's approval first.** Run the commands from the repository root on an up-to-date `main`, with `gh` authenticated as `arikle-mishmipa`.

| | |
|---|---|
| Version | `v1.0.0-alpha.1` |
| Title | CapacityOps v1.0.0-alpha.1 \| First Public Technical Preview |
| GitHub release type | pre-release |
| Release commit | the merge commit of [pull request #2](https://github.com/arikle-mishmipa/capacityops/pull/2) into `main` |

Before step 1, Tests, Lint, release validation and Kind e2e must all have passed on the release commit. Their run IDs are recorded on the pull request.

## 1. Tag, draft pre-release, publish

```bash
V=v1.0.0-alpha.1
SHA=<release commit recorded on the pull request>
git fetch origin && git merge-base --is-ancestor "$SHA" origin/main

git tag -a "$V" "$SHA" -m "CapacityOps $V | First Public Technical Preview"
git push origin "$V"

# validation.md: the release commit's CI results, copied from the pull request.
python3 -I hack/build_release.py "$V" "$V" /tmp/capacityops-$V validation.md
( cd /tmp/capacityops-$V && shasum -a 256 -c SHA256SUMS )

gh release create "$V" --verify-tag --draft --prerelease \
  --title "CapacityOps v1.0.0-alpha.1 | First Public Technical Preview" \
  --notes-file /tmp/capacityops-$V/release-body.md \
  /tmp/capacityops-$V/capacityops-${V#v}-source.tar.gz /tmp/capacityops-$V/SHA256SUMS \
  /tmp/capacityops-$V/NOTICE.md /tmp/capacityops-$V/THIRD_PARTY_NOTICES.md

# after reviewing the draft on GitHub
gh release edit "$V" --draft=false
```

## 2. Repository settings

| Setting | At preparation time | Proposed |
|---|---|---|
| Description | "Kubernetes operator that gates progressive-delivery rollouts on namespace ResourceQuota capacity (Flagger confirm-rollout integration)" | "Predictive Kubernetes deployment safety operator protecting production capacity during managed application releases." |
| Topics | none | the list in the command below. `helm` is left out until a chart ships |
| Private vulnerability reporting | off | on (SECURITY.md relies on it) |
| Wiki, Projects | on, unused | off |
| Branch protection on `main` | none | see below |
| Social preview | none | optional 1280×640 image, uploaded by hand in Settings → General |

```bash
R=arikle-mishmipa/capacityops
gh repo edit $R \
  --description "Predictive Kubernetes deployment safety operator protecting production capacity during managed application releases." \
  --add-topic kubernetes,kubernetes-operator,devops,sre,platform-engineering,gitops,flagger,blue-green-deployment,capacity-management,resource-quota,golang,reliability-engineering \
  --enable-wiki=false --enable-projects=false
gh api -X PUT repos/$R/private-vulnerability-reporting
```

**Branch protection (recommendation).** Require a pull request and the `Tests` and `Lint` checks, and block force pushes and deletion. No required reviewers while there is one maintainer. It applies only to non-administrators unless `enforce_admins` is set.

```bash
gh api -X PUT repos/arikle-mishmipa/capacityops/branches/main/protection --input - <<'JSON'
{
  "required_status_checks": {"strict": true, "contexts": ["Tests", "Lint"]},
  "enforce_admins": false,
  "required_pull_request_reviews": {"required_approving_review_count": 0},
  "restrictions": null,
  "allow_force_pushes": false,
  "allow_deletions": false
}
JSON
```

## 3. Labels, milestones and issues

Run after the tag exists, because the issue texts link to it. The source is [backlog.md](backlog.md).

```bash
python3 -I hack/publish_backlog.py            # prints the plan, creates nothing
python3 -I hack/publish_backlog.py --apply    # 17 labels, 4 milestones, 22 issues
```

The default labels `good first issue` and `help wanted` suggest outside code contributions, which are not accepted during the preview. Removing them is optional: `gh label delete "good first issue" --repo arikle-mishmipa/capacityops --yes`.

## 4. Release assets

| Asset | Included | Notes |
|---|---|---|
| Source archive of the tag | yes | built by `hack/build_release.py`; GitHub's automatic archives are also available |
| `NOTICE.md`, `THIRD_PARTY_NOTICES.md` | yes | also inside the source |
| `SHA256SUMS` | yes | covers the three files above |
| Container images, Helm chart, binaries | **no** | users build from source |
| SBOM, provenance, signatures | **no** | nothing is published to sign. Images also need the notices inside them first ([NOTICE.md](../../../NOTICE.md)) |

## 5. Rollback

- A draft release can be deleted: `gh release delete v1.0.0-alpha.1`.
- After publication, prefer a note in the release over deleting it. If the tag must go, `gh release delete v1.0.0-alpha.1 --cleanup-tag`; clones that fetched the tag keep it.
- The merge into `main` is reverted with `git revert -m 1 <merge-commit>` in a new pull request; history is not rewritten.
