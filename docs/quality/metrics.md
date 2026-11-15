# Quality metrics (QE-08)

## Per-CI-run metrics (collect)

| Metric | Source | Threshold |
|---|---|---|
| test pass rate | `go test ./tools/qespec` | 100% on required tests |
| tests executed | `go test -v` count | ≥ baseline |
| coverage (go) | `go test -cover` per module | ≥80% domain |
| catalog health | `catalog-health.yml` (`qedev check-catalog`) | ≥98% OK excluding upstream outages |
| CLI startup | `time quickget --version` | ≤500ms |
| QEMU boot (TCG) | qespec e2e test | ≤60s |
| QEMU shutdown | qespec e2e test | ≤10s |
| flaky tests | repeated CI failures | 0 in required |
| spec stats | `qedev metrics teststats` (ci.yml, via `QESPEC_JSON_OUT`) | duration, top-level pass/fail/skip, skip events, slowest-5, skipped names → `history.jsonl` (`spec_*` keys) |

## Release-level metrics

- SBOM component count (`qedev sbom`)
- Signed artifact coverage (release workflow)
- OpenSSF score (self-assessed)
- Issues closed / opened ratio
- Mean time to fix critical bug

## Baselines

| Release | coverage | tests | catalog-ok | boot-ms | shutdown-ms |
|---|---|---|---|---|---|
| 5.0.0 | 80% (go) | 65 qespec | ~98% | 853 (TCG) / 851 (KVM) | 147 (TCG) / 126 (KVM) |

Measured 2026-11-01, Linux x86_64, QEMU 10.2.1, stub-iso fixture:
boot = launch → `--status` "running"; shutdown = `--stop` → not
running. Well under the ≤60s / ≤10s budgets.
