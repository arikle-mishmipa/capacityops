## Summary

<!-- What changes and why. Link the issue. -->

## Risk assessment

- Could this approve a release that should be held, or hold one that should be approved?
- Does it change pod charging or quota fit? (The envtest admission-parity suite must stay green.)
- Does it touch the ledger write path, phase transitions or authorization?
- Could it put CapacityOps in production's data path or block scaling, status or recovery?
- RBAC or security impact:

## Test evidence

<!-- Commands run and their results; CI run IDs for Kind scenarios. Do not claim tests that were not run. -->

- [ ] `make test`
- [ ] `make test-race`
- [ ] `make lint`
- [ ] `make build`
- [ ] Kind e2e (GitHub Actions) when behaviour against real controllers or Flagger changes

## Documentation

- [ ] README / docs / KNOWN_ISSUES / CHANGELOG updated, or not needed because:
- [ ] `make manifests generate` run after API or RBAC marker changes

## Rollback considerations

<!-- How to revert safely; CRD or ledger compatibility; what happens to in-flight reservations. -->
