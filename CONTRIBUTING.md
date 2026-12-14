# Contributing

Thank you for your interest in CapacityOps.

## Current policy

During the technical preview, **code contributions (pull requests) from outside the project are not accepted**. CapacityOps has no open-source licence (see [NOTICE.md](NOTICE.md)), so there is not yet a basis on which outside code could be incorporated. This may change in a later release.

Issues are welcome:
- **Bug reports**: what you ran, what you expected, what happened, versions (Kubernetes, Flagger, CapacityOps commit), and the output of `kubectl describe releaserequest`.
- **Feature requests**: the problem you need solved, not only the proposed solution.
- **Compatibility reports**: results on Kubernetes or Flagger versions and platforms other than those in [docs/compatibility.md](docs/compatibility.md).

Use the issue templates. Report security problems privately ([SECURITY.md](SECURITY.md)).

## How the project is developed

For readers who want to understand the engineering process:
- Work proceeds in reviewed phases; each ends with tests, documentation and a status update in [PROJECT_STATUS.md](PROJECT_STATUS.md).
- Every change to pod charging or quota fit must keep the envtest admission-parity suite green; decision code fails closed (`Unknown` or `Unsupported`, never `Fits`).
- Kind scenarios run only on GitHub-hosted runners, one job at a time, with a 30-minute limit per job.
- Test results are recorded with the commands that produced them; untested claims are not made.

### Local checks

```bash
make test        # lab-guard tests, unit tests and envtest; never touches an existing cluster
make test-race   # the same with the race detector
make lint
make build
```

Commit messages are imperative and scoped, for example `capacity: add sidecar-aware pod demand`. Pull requests use the template in `.github/pull_request_template.md`.
