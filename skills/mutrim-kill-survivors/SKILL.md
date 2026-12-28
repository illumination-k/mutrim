---
name: mutrim-kill-survivors
description: Kill or accept the mutants mutrim leaves alive in a Go package. Use when asked to raise a package's mutation score, to act on mutrim's survivors or weak spots, or to write tests from a mutrim report.
---

# Kill mutrim's survivors

A survivor is a mutant no test fails against. Each one is either a missing test or an
equivalent mutant. Work on one survivor at a time, and re-check it before moving on.

## 1. Get the survivors

```sh
mutrim test ./path/to/pkg
mutrim export-survivors -mutants .mutrim/<import path>/mutants.json -srcs ./path/to/pkg \
  -o survivors.json .mutrim/<import path>/report.json
```

When the repository has a `mutrim.extra.json`, pass it to `mutrim test` with `-extra`, here and
in step 3.

Each entry has the mutant's `diff`, the source of its function (`func_source`), the tests
reaching it with their source, a `gap` and a `hint`.

## 2. Act on the gap

| `gap`                | What is missing                                                               | What to do                                                                                       |
| -------------------- | ----------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `not_reached`        | no test runs the mutated code                                                 | add a test that calls the function and reaches the line                                          |
| `not_infected`       | tests run it, but never with an input where the mutant computes another value | add the input the `hint` names (the boundary value of a comparison, operands other than 0 and 1) |
| `not_detected`       | the mutant changes a value, but no test checks it                             | assert on what the code produces: its result, its error, its side effect                         |
| `suspect_equivalent` | the mutant changed neither an outcome nor the path taken                      | look for an input that tells it apart; if none exists, accept it                                 |

Write the test next to the existing ones, in their style. Assert behavior a user of the
package relies on, not the mutated expression itself.

## 3. Re-check

```sh
mutrim test -only <mutant id> ./path/to/pkg
```

Only that mutant runs, against the tests that are new, rewritten or reach it; the other
results are copied from the previous run. The mutant should now be `KILLED`.

## 4. Accept an equivalent mutant

When no input can tell the mutant from the original, or its behavior is intended, record it
instead of writing a test:

```sh
mutrim accept -reason "equivalent: n is never negative here" <mutant id>
```

`mutrim.accepted.json` is committed with the code. An accepted survivor is `ACCEPTED` and out
of every score; an entry that stops applying (now killed, gone) shows in `stale_accepts`.

## Rules

- Never delete, skip or weaken an existing test, and never change production code to kill a
  mutant, unless the survivor revealed a real bug: say so and fix the bug.
- A reason in `mutrim accept` says why no test can or should kill the mutant.
- Stop and report when a survivor needs a design decision (an untestable dependency, a hidden
  global).
