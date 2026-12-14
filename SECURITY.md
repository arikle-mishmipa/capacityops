# Security policy

## Supported versions

CapacityOps is an experimental technical preview. Only the latest pre-release receives fixes, on a best-effort basis; there is no support agreement or response-time commitment.

| Version | Supported |
|---|---|
| 1.0.0-alpha.1 | best effort |
| earlier development snapshots | no |

## Reporting a vulnerability

**Do not open a public issue for a security problem.** Report it privately through GitHub's private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability**. Include the affected version or commit, the configuration, the impact you observed and, if you can, a minimal reproduction on a disposable cluster.

You can expect an acknowledgement when the owner has reviewed the report. Confirmed issues are fixed in a following pre-release and recorded in [CHANGELOG.md](CHANGELOG.md) and [KNOWN_ISSUES.md](KNOWN_ISSUES.md) once a fix or mitigation is available.

## Security model and known limitations

The threat model, trust boundaries and the protections this release does and does not provide are in [docs/threat-model.md](docs/threat-model.md). Several are known limitations of v1.0.0-alpha.1, notably that the in-cluster gate has no caller authentication or NetworkPolicy ([KNOWN_ISSUES KI-4](KNOWN_ISSUES.md#ki-4-the-gate-has-no-caller-authentication-or-networkpolicy)). These are documented, not undisclosed vulnerabilities; reports that extend them in new ways are welcome.

## Supply chain

- Go dependencies and the toolchain are scanned with `govulncheck` before each release; results are in [docs/test-results.md](docs/test-results.md). A scan finding nothing does not prove the software is free of vulnerabilities.
- GitHub Actions are pinned to full commit SHAs, and workflows run with read-only `contents` permission.
- This release publishes no container images, signatures or provenance attestations.
