---
title: Sampling
description: "Run a fraction of the mutants."
---

`run -sample 0.2` trades accuracy for time: it runs a random ~20% of the mutants, selected
by a hash of their ID and `-seed`, and reports the rest `SKIPPED`, so they count towards no
score and the score is computed over the sample (Gopinath et al., ICSE 2015/2016, TSE
2017: operator selection and stratified sampling are at best marginally better than uniform
random sampling, and a ~10% sample loses under a point of score). `totals.sampled`
records the fraction actually kept.

Mutant IDs are content hashes, and the hash covers the seed, so the selection needs no
bookkeeping: with the same `-seed`, every shard of a run and every `-previous` run keeps
the same mutants. `minimize` takes the kills as they are — a kill of a kept mutant is
still a kill — but the requirements the sample left out may have changed the verdicts, so
a `redundant` test is weaker under sampling.

`run -per-line` (the `per_line` attribute, `mutrim test -per-line`) keeps one mutant of each
source line instead, the one with the lowest hash of its ID and `-seed` among the mutants that
would run, so the pick too is the same in every shard and `-previous` run; it combines with
`-sample`. Google runs one mutant per line for code review (Petrović et al., ICSE-SEIP 2018:
820 → 77 mutants per change), since the mutants of one line mostly die together.

`run -time-budget 20m` (the `time_budget` attribute, `mutrim test -time-budget`) stops
starting mutants once the run has taken that long: the started ones finish, the rest are
`SKIPPED` and counted in `over_budget`. What a budgeted run covers depends on the machine, so
pair it with `-previous`: the next run copies the finished results forward and starts on
the rest. A critical mutant is never sampled or picked out, but a budget can still skip it.
