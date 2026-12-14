## Summary

Prepares **v1.0.0-alpha.1, the First Public Technical Preview**, from `main` at `6633f85` (Phase D). No operator code changes.

- **Security:** Go toolchain 1.27.4 → 1.27.5 and patched `golang.org/x/net`, `google.golang.org/grpc`, `golang.org/x/text` and OpenTelemetry modules (patch and minor versions only; no Kubernetes or controller-runtime change). Removes the 14 vulnerabilities `govulncheck` found reachable in the baseline. Dockerfile base images pinned by digest.
- **Documentation:** product README; CHANGELOG, ROADMAP, KNOWN_ISSUES, SECURITY, SUPPORT, CONTRIBUTING; NOTICE and generated THIRD_PARTY_NOTICES (ownership statement, no licence granted, third-party licence inventory and texts); docs index, quick start, compatibility, troubleshooting, benchmarks, test results, threat model, diagrams, engineering overview, design-decision index; release notes, publication procedure and proposed backlog.
- **Repository:** issue templates (bug, feature, compatibility), pull-request template, `examples/quickstart` manifests, `hack/third_party_notices.py`.

## Risk assessment

- Operator behaviour: unchanged (no Go source change outside `go.mod`/`go.sum`). The dependency set is identical to the one the development branch's full Kind suites already exercised.
- Pod charging, quota fit, ledger, authorization, RBAC: unchanged.
- Documentation claims: every measured number cites its run and commit; unreleased work is labelled as such.

## Test evidence

- `make test` PASS (lab guard 57/57; controller suite 127 passed, 1 skipped; capacity, storage, reservation, flagger and test-utility packages PASS)
- `make test-race` PASS, 0 data races
- `make lint` PASS, 0 issues; `make build` PASS
- `govulncheck -mode=binary bin/manager`: 0 vulnerabilities affecting the code
- CI, vulnerability scan, quick start and Kind e2e on the head commit: see "Release-candidate validation" below

## Documentation

All changes are documentation except `go.mod`, `go.sum`, `Dockerfile`, the templates, the example manifests and the notices generator.

## Rollback considerations

Revert the merge commit (`git revert -m 1 <merge-commit>`). No CRD, ledger or API change, so in-flight reservations are unaffected.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
