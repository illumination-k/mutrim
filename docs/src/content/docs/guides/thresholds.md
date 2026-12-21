---
title: Thresholds
description: "Fail a run whose mutation score is too low."
---

By default `run` passes whatever the score. `run -threshold 0.8` fails the run when `score` is
below 0.8, and `-threshold-covered 0.9` when `covered_score` is below 0.9 (PIT
`mutationThreshold` / `testStrengthThreshold`, Stryker `thresholds.break`); either fails only
after `report.json` is written, and a run with nothing to score passes. The `threshold` and
`threshold_covered` attributes of `mutation_test` pass them through, turning the target into a
gate, and the other outputs are still written. Under sharding each shard checks its own
mutants; the whole-package score needs the shards' reports merged.

## Lost kills

A score can stay above its threshold while the suite gets weaker: deleting a test that
`minimize` called redundant should change nothing, and a run against the previous report
checks that it did not. With `-previous`, `report.json` has `regressions`: `compared` counts
the mutants the previous run killed whose function is unchanged (the same `func_hash`) and
that this run scored, and `mutants` lists those of them that now survive (`LIVED`,
`NO_COVERAGE`, `SUSPECT_EQUIVALENT`), with `was`, `now`, the previous `killed_by` and the
killers that are no row any more (`missing`). A changed function is no comparison: its
mutants may well have changed meaning. `run -fail-on-regression` (and `mutrim test
-fail-on-regression`, over every package's previous report) fails after writing the outputs
when that list is not empty. Without a previous report `regressions` is absent, and the
flag only says on stderr that nothing was compared: a missing comparison never reads as
detection power kept.

## Critical code

Some code may not keep a single survivor, whatever the overall score: authentication,
billing, the checks a migration relies on. `gen -critical` (the `critical` attribute of
`mutation_test`, `mutrim test -critical`) takes globs matched like `-files`, and
`//mutrim:critical` in a function's doc comment marks that function: their mutants are
`"critical": true` in `mutants.json` and in `report.json`. A critical mutant that survives
(`LIVED`, `NO_COVERAGE`, or `SUSPECT_EQUIVALENT` even without `-count-suspect`) is listed
in `critical_survivors` and fails the run after the outputs are written, with or without a
threshold; `totals.critical` scores them on their own. Accepting one (`mutrim accept`, the
`accept` attribute of `mutation_test`) is the only way to let it stand, so its reason is on
record. `-sample` never leaves a critical mutant out.
