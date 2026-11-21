# Mutation testing — tools/quickprovision

Tool: [gremlins](https://github.com/go-gremlins/gremlins) v0.6.0
(coverage-guided: only mutants in covered code are generated, and each
mutant runs just the tests that cover it).

`go-mutesting` was evaluated first and rejected: its 2019 `x/tools`
dependency panics type-checking packages under go1.27.

## Command

```sh
cd tools/quickprovision
go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.6.0
gremlins unleash . --workers "$(nproc)" --threshold-efficacy 80 -o mutation.json
```

CI runs this weekly (`.github/workflows/quickprovision-quality.yml`,
Sunday ~04:23 UTC) and on manual dispatch with `run_mutation=true`.

## Latest result (docs/quality/mutation-quickprovision.json)

| Metric | Value |
|---|---|
| mutants_total | 4130 |
| mutants_killed | 4130 |
| mutants_lived | 0 |
| mutants_not_covered | 985 |
| test_efficacy | 100% |
| mutations_coverage | 80.74% |
| elapsed | ~2m30s (8 workers) |

Efficacy = killed / (killed + lived) — the A+ bar is >80%; the suite
kills every mutant it reaches.

## What "not covered" means

985 mutants sit in code no unit test executes. `go tool cover -func`
shows the same boundary: the residual is live-infrastructure paths —

- `provider_serial_macos.go` HMP/screendump/sendkey machinery (needs a
  real QEMU monitor + framebuffer),
- `main.go` `cmd*` entry points (thin CLI dispatch; exercised by the
  binary, not the package tests),
- guest-side SSH/verify flows that require a booted VM.

These are covered by the real-ISO E2E lane (`provision.yml` nightly
smoke + `qespec` matrix), not by unit tests. Raising
`mutations_coverage` past ~81% requires new seams or E2E coverage,
not more unit tests — tracked as future work, not a silent gap.
