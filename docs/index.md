# CapacityOps documentation

Documentation for **v1.0.0-alpha.1**, the first public technical preview.

## For users and evaluators

| Document | Contents |
|---|---|
| [../README.md](../README.md) | what CapacityOps is, the problem, measured result, capabilities |
| [quickstart.md](quickstart.md) | build from source, install on Kind, demonstration, cleanup |
| [compatibility.md](compatibility.md) | tested Kubernetes and Flagger versions, supported workloads |
| [troubleshooting.md](troubleshooting.md) | why a release waits, recovery, emergency procedure |
| [../KNOWN_ISSUES.md](../KNOWN_ISSUES.md) | known defects, limitations and unsupported features |
| [diagrams.md](diagrams.md) | architecture, lifecycle, protection and storage diagrams |
| [benchmarks.md](benchmarks.md) | measured production-protection and ledger results |
| [test-results.md](test-results.md) | regression, vulnerability scans, real-cluster evidence, traceability |
| [threat-model.md](threat-model.md) · [../SECURITY.md](../SECURITY.md) | security model and vulnerability reporting |
| [../CHANGELOG.md](../CHANGELOG.md) · [../ROADMAP.md](../ROADMAP.md) | release history and plans |
| [../NOTICE.md](../NOTICE.md) · [../THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md) | ownership, licensing status, third-party licences |

## For engineers and reviewers

| Document | Contents |
|---|---|
| [engineering-overview.md](engineering-overview.md) | design walkthrough, alternatives, lessons learned |
| [architecture.md](architecture.md) | formulas, lifecycle, ledger protocol, Flagger contract, decisions D1–D36, risks R1–R30 |
| [design-decisions/](design-decisions/README.md) | index of the decision records |

## Development records

These are the project's internal records, kept public for traceability. They describe how the work was done and are not user documentation.

| Document | Contents |
|---|---|
| [../PROJECT_STATUS.md](../PROJECT_STATUS.md) | phase-by-phase status, test logs and traceability tables |
| [phase-d-closure.md](phase-d-closure.md) | Phase D closure report: Kind evidence, HPA experiment, ledger benchmark |
| [reviews/architecture-review-2026-12.md](reviews/architecture-review-2026-12.md) | architecture review that set the A–G roadmap |
| [experiments/phase1/README.md](experiments/phase1/README.md) | measured Flagger behaviour without CapacityOps |
| [../lab/kind/README.md](../lab/kind/README.md) | the Kind lab used for those experiments |
| [release/v1.0.0-alpha.1/](release/v1.0.0-alpha.1/release-notes.md) | release notes, publication procedure, proposed backlog |
| [../CLAUDE.md](../CLAUDE.md) | working rules for the AI coding agent used on this project |
