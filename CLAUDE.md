# AGENTS Guideline

This repository is pre-alpha and under active development. The API is not stable and may change without a major version bump, so backwards compatibility is not guaranteed at this stage.
So developers of this repository DO NOT need to worry about breaking changes or maintaining backwards compatibility. We prefer to iterate quickly and make breaking changes as needed, rather than trying to maintain backwards compatibility.

## Policy

Follow the YANGI, SOLID, DRY, and KISS principles in all code and documentation. Prioritize simplicity, readability, and maintainability over cleverness or optimization. Avoid premature optimization and over-engineering. Strive for clear and concise code that is easy to understand and modify.

## Development Process

Run `mise install` first to install the toolchain and project tools. Task files are selected
by `MISE_ENV` (`base`, `golang`, `bazel`, `docs`; `.claude/settings.json` enables all of them), so the
tasks below cover Go and Bazel alike.

At the end of a session, run `mise run ci` and make sure it passes. Use the narrower tasks while iterating:

```bash
mise run fmt      # Format
mise run lint     # Lint and policy checks
mise run test     # Tests
mise run ci       # Full required verification
mise run bench origin/main   # Benchmarks: working tree vs a ref (benchstat)
```

Judge a performance change by `mise run bench <ref>`, not a single run, and keep a
benchmark next to the code it measures (`bench_test.go`).

## Commands

Run `mise install` first to install all tools.

```bash
mise run ci    # Run all ci:* tasks
mise run fmt   # Run all fmt:* tasks
mise run lint  # Run all lint:* tasks
mise run test  # Run all test:* tasks
```

## Tools

All tools are managed by mise. Run `mise install` to install them.

| Tool          | Purpose                                       |
| ------------- | --------------------------------------------- |
| uv            | Python package manager                        |
| dprint        | Code formatter                                |
| prek          | Pre-commit hook runner                        |
| shfmt         | Shell script formatter                        |
| actionlint    | GitHub Actions linter                         |
| zizmor        | GitHub Actions security linter                |
| shellcheck    | Shell script linter                           |
| ghalint       | GitHub Actions linter                         |
| pinact        | Pin GitHub Actions versions to SHAs           |
| agent-lens    | Analyzers and hook handlers for coding agents |
| go            | Go toolchain                                  |
| golangci-lint | Go linter suite and formatter                 |
| govulncheck   | Go vulnerability scanner                      |
| bazel         | Bazel (gazelle and buildifier run through it) |

## Purpose

mutrim (mutation + trim) is a Bazel-native mutation testing tool for Go that also uses the
results to minimize test suites. It builds a "test × requirement" bit matrix, where
requirements are the union of coverage blocks and mutants, and runs a weighted greedy set
cover over that matrix to report redundant tests and functions that no test can kill.

Two gaps in existing Go tools (gremlins, go-mutesting) motivate it: none runs natively under
Bazel, and none produces a per-test kill matrix. Coverage alone is a weak criterion for
pruning (Rothermel 2002); mutation is the real objective function, coverage is the cheap
first-pass filter.

The tool lives in this repo; it is consumed from a separate Bazel monorepo via
`bazel_dep(name = "mutrim")` + `local_path_override`. First release is mutation only
("`bazel test //...:mutant_*` works"); minimization comes after.

## Architecture

### Packages

| Package    | Responsibility                                                                                                                                                                                                                                                                                                                                                      | Depends on                          |
| ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------- |
| `mutator`  | AST rewriting (`go/ast` + `go/format`), `go/types` pre-check, inline `//mutrim:disable` directives, external mutants (`GenerateExtra`), `mutants.json` / `blocks.json` output, schemata lowering. Bazel-independent                                                                                                                                                 | `go/ast`, `go/types`, `go/packages` |
| `mut`      | Runtime imported by schemata sources; reads `GOMUTANT_ID` once, identity when unset; `GOMUTANT_TRACE` records reached sites (and whether a weak helper's mutant was infected), and blocks through `Reach`; `Source` embeds `mut.go` for injection                                                                                                                   | stdlib only                         |
| `runner`   | Per-test trace run, re-exec a test binary per mutant against the tests reaching it, other packages' test binaries (`-extra-test`), subtest rows (`-subtests`), confirmation reruns (`-confirm-kills` / `-confirm-baseline`), failing tests skipped (`-skip-failing`), sharding, random sampling (`-sample`), `-jobs` parallel processes, `report.json`, incremental | `mutator` (for `Mutant`)            |
| `criteria` | `Criterion` interface with `SiteCoverage` / `BlockCoverage` / `Mutation` implementations, `Mutation.Dominators`; `Compose` → weighted test × requirement `Matrix`                                                                                                                                                                                                   | `bits-and-blooms/bitset`            |
| `minimize` | Weighted greedy set cover, subsumption per redundant test, essential/unique reporting (`Exclusives`), protection rules (name regexp, `//mutrim:keep` tag)                                                                                                                                                                                                           | `criteria`, `bitset`, `go/parser`   |
| `propose`  | Prompts asking a language model for mutants of a function, and the check of its answers into `Extra` entries (`mutrim propose`). Knows no model: the CLI runs the user's command                                                                                                                                                                                    | `mutator`                           |
| `report`   | Export a run: Stryker `mutation-testing-report-schema` v2 JSON, its single-file HTML viewer, GitHub Actions annotations, survivors with their sources (`ExportSurvivors`). Bazel-independent                                                                                                                                                                        | `mutator`, `runner`                 |
| `ingest`   | Other languages' tool output into observations (rows of `sites` / `blocks` / `kills` by test name) for `minimize`: Stryker JSON, cargo-mutants `mutants.out` (libtest / nextest logs), Istanbul `coverage-final.json`, llvm-cov JSON export (lines, Rust demangling for `-exclude-fn`), JUnit durations; cargo-mutants places mutants for weak spots                | stdlib only                         |

Bazel-specific logic is confined to Starlark (`defs.bzl`, `bazel/mutation_test.bzl`) and a
thin CLI. `mutator` must keep working without Bazel via `go test -overlay` so the fast dev
loop and non-Bazel users are both served. Under Bazel there is no `go list`: `mutrim gen
-importpath` type-checks the package's files against the export data rules_go compiled for
its dependencies (`mutator.LoadFiles`, the nogo approach), and the same `Generate`/`Lower`
run on the result.

### Data flow

`gen` writes `mutants.json`, the inventory every other step consumes: `run` lowers
schemata from it and needs it to select mutants; `minimize` needs it for the weak spots
(`WeakSpots`); `report` reads it for the source text and positions of the HTML view.
`gen -blocks` writes `blocks.json`, the blocks the schemata sources trace, which `minimize
-blocks` needs for the functions no test reaches (`Uncovered`). `run`
writes `report.json`, one per run (a shard, a package): `Results` carries each mutant's
status and the tests that killed it, `Tests` the rows with the sites and blocks they reached.
`minimize` joins several reports into one `test × requirement` matrix (`criteria.Compose`
over `SiteCoverage`, `BlockCoverage` and `Mutation`), and `report` renders the same reports for humans
(Stryker JSON, HTML, GitHub annotations). `export-survivors` hands the survivors, with
the sources of their function and reaching tests, to an external loop (an LLM writing a
killing test or judging equivalence), and `gen -extra` takes externally proposed mutants
back in (see External mutants below). Every artifact in this chain is per-run output
and never committed (see Conventions).

Other languages enter at `minimize` only: `import` reads Stryker or cargo-mutants reports
(kills, and Stryker's per-test `coveredBy` as sites), per-test Istanbul or llvm-cov coverage
(blocks) and JUnit (durations) into observations files (`ingest.Observations`, told apart
from a `report.json` by their `source`), whose rows merge with the reports' by test name
(`<test file>#<name>` for TypeScript, `<crate>::<path>` for Rust).

`mutrim test ./...` is the one-shot driver for go test users and only composes those steps:
per package (`go list`), gen, `go test -c -overlay` and run, in parallel across packages
(`-p`), into `.mutrim/<pkg>/`, whose `report.json` is the next run's `-previous`; it prints
the combined totals (`runner.Merge`), and `-minimize` / `-report` chain the other commands.
The schemata import the runtime from `<module>/internal/mutrimrt`, which exists only in the
overlay (`mut.Source`, `Lower`'s runtime path), so the target's `go.mod` never changes.

### Mutation engine

- Operators (`mutator.AllOperators`, one `ops_*.go` per family):

  | Operator      | Mutation                                                                                                                                                       |
  | ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
  | `relational`  | boundary swap `<` ↔ `<=`, `>` ↔ `>=`, and `==` ↔ `!=`                                                                                                          |
  | `invert`      | negated comparison `<` → `>=` (schemata spell it `!(a < b)`)                                                                                                   |
  | `arithmetic`  | `+` `-` `*` `/` `%`                                                                                                                                            |
  | `logical`     | `&&` ↔ `\|\|`                                                                                                                                                  |
  | `bitwise`     | `&` ↔ `\|`, `^`/`&^` → `&`, `<<` ↔ `>>`                                                                                                                        |
  | `negatives`   | unary removal `-x` → `x`, `!x` → `x`                                                                                                                           |
  | `negation`    | the condition of an `if` or `for` negated                                                                                                                      |
  | `condition`   | `if cond` → `if true` / `if false`                                                                                                                             |
  | `incdec`      | `i++` ↔ `i--`                                                                                                                                                  |
  | `assignop`    | `+=` ↔ `-=` (arithmetic, bitwise, shift tables), and `op=` → `=`                                                                                               |
  | `voidcall`    | a call statement removed                                                                                                                                       |
  | `assign`      | the store of `x = y` dropped, y still evaluated                                                                                                                |
  | `branch`      | the body of an `if`, an `else`, a `case` or a select clause emptied                                                                                            |
  | `loopctrl`    | `break` ↔ `continue` (not `continue` → `break` in an unconditional `for` no `break` leaves)                                                                    |
  | `loopcond`    | `for cond` → `for false`, `for range` → no iteration                                                                                                           |
  | `constant`    | numeric literal `c` → `c+1`, never where a constant is required                                                                                                |
  | `boolean`     | `true` ↔ `false`                                                                                                                                               |
  | `string`      | `"s"` → `""`, `""` → `"mutrim"`; a printf format is ignored as `printf-format`                                                                                 |
  | `composite`   | a slice or map literal loses its elements                                                                                                                      |
  | `method`      | same-signature library swaps (`strings.HasPrefix` → `HasSuffix`, `math.Floor` → `Ceil`)                                                                        |
  | `errpath`     | `fmt.Errorf` `%w` → `%v` / → `err`, `errors.Is`/`As` → `true`/`false`, `panic(x)` removed (not a terminating one), `recover()` → `nil`                         |
  | `call`        | a non-void call → the zero value of its result (**opt-in**)                                                                                                    |
  | `return`      | each result → its zero value and one other value of its type; all results at once                                                                              |
  | `concurrency` | defer removed / run at once, `go f()` → `f()`, send removed, chan buffer, select case never ready, atomic add/store → plain, `once.Do(f)` → `f()` (**opt-in**) |

  These are the PIT operators with a Go counterpart, plus the loop and library-call families
  of gremlins, go-mutesting and Stryker. `concurrency` inverts the fix patterns of real Go
  concurrency bugs (Tu et al., ASPLOS 2019); dropping a `close`, `Lock`/`Unlock`, WaitGroup
  call or `cancel()` is already `voidcall`. Every operator but `call` and `concurrency` is in
  `DefaultOperators` (a non-void call often returns the zero value anyway, so most of its
  mutants are equivalent; concurrency mutants want a `-race` binary, the `race` attribute of
  `mutation_test`, and `run -confirm-kills`); `gen -operators` (the `operators` attribute of
  `mutation_test`) selects a subset or adds an opt-in one, e.g. `default,-constant` or
  `default,call`.
- External mutants (issue #63, opt-in): `gen -extra` / `test -extra` read
  `[{file, func, line, col, original, replacement, description}]`, find the site by its
  canonical source text, and make each an `extra` mutant (`mutator.GenerateExtra`, run
  after `Generate` on the same trees and before `Lower`). A module-relative `file` names one
  file (`SplitExtras`); the ID hashes the rewrite, not the description. The check re-checks the whole
  package with the rewrite applied, then in its schemata form (`extraOp.recheck`), since one entry
  that breaks the build breaks every mutant's; a failure is
  `viable: false` with the error in `reason`. A rewrite another mutant makes (the function
  prints the same) is ignored as `duplicate`. `gen -extra-strict` (the `extra_strict` attribute)
  fails on an entry that makes no mutant to run (`Mutant.WhyNotRun`), and `-operators extra`
  makes no other mutant: together, a committed file is a regression check. Expressions lower to a closure spelling the
  result type, statements to `if mut.Active(id) { repl } else { orig }`.
- `mutrim propose` fills that file from a language model: per function, a prompt (`propose`)
  goes to `-cmd`, any shell command, and what `CheckExtras` accepts of the answer is added to
  `mutrim.extra.json`; rejections go back in a second round, entries that stopped applying are
  taken out, and a function with `-n` entries is not asked again. mutrim itself holds no SDK, model
  name or key, and only this command reaches a model: the file is committed, so `gen`, `test`
  and the Bazel action (`extra` attribute) stay reproducible and offline.
- Every mutant has a class (`mutator.Class*`, `class` in `mutants.json` and `report.json`):
  its operator's (`errpath`, `concurrency`, else `default`) unless the site sets
  `Site.Class`, as a `return` result → `nil` and a forced nil check (`condition`) do for
  `errpath` (Lima et al. 2021: error-handling code is the least tested). `Totals.Classes`
  scores each class on its own. `Totals` also reports `coverage`, the fraction of viable
  mutants a test reaches, next to `score` and `covered_score` (issue #34).
- Site selection is separate from operator selection: `gen -match` (function names),
  `-files` / `-exclude-files` (globs and regexps over the file path), `-exclude-re`
  (over `func operator: description`) and `-arid` (globs over the callee, which cover the
  call and its arguments), each with a `mutation_test` attribute. A filtered
  site still yields a mutant, marked `Ignored` in `mutants.json` and reported `IGNORED`,
  so the counts of a filtered run stay comparable with an unfiltered one.
- Arid nodes (Petrović et al., ICSE-SEIP 2018 / TSE 2021): `arid(n) = rule(n) ||
  (compound(n) && all(arid(child)))`, computed per function before site collection
  (`mutator/arid.go`); a site on or under an arid node is ignored as `arid`. The built-in
  rules (`DefaultAridCalls`: logging, `fmt.Print*`, `testing`, metrics counters,
  `time.Sleep`; plus stdout/stderr `Fprint*`, timeout durations, `_ =` sinks, the map-cache
  lookup, `panic("unreachable")`, `init` and `String`/`Error`/`GoString` bodies) are on
  unless `-no-arid`; `-arid` adds callee globs. Callees resolve through `types.Info.Uses`
  and match with and without the package path. `report -max-per-line` caps annotations.
- Every kept, viable mutant records `diff` in `mutants.json` (`gen -diff-context stmt|func|none`,
  `Options.Diff`): a unified diff of the enclosing statement or function, which `report`
  appends to the Stryker description and the GitHub annotation. Printing the whole file per
  mutant would dominate `Generate`, so only the enclosing function is printed and spliced
  into the file printed once; a function that prints differently alone (gofmt aligns
  consecutive one-line functions) falls back to the whole file.
- Inline directives are those flags' in-source counterpart, for a single site or function:
  `//mutrim:disable [op,...] [reason]` (until `//mutrim:enable`), `//mutrim:disable-next-line`
  and `//mutrim:disable-func` in a doc comment. They are read from the raw comment lines,
  like `//mutrim:keep`, and an unknown verb is left alone since the namespace is shared. A
  site they cover is ignored exactly as a filtered one, with `ignored` naming the directive
  and `reason` keeping its text (Stryker semantics); a directive is read before the filters.
- **Type-check pre-filter is the key differentiator.** Load once with `go/packages`
  (`NeedTypes|NeedTypesInfo|NeedSyntax`). Expression mutants (binary operators, a compound
  assignment through the binary expression it stands for, a library-call swap) are checked
  locally with `types.CheckExpr` in their original scope, so the cost is microseconds per
  mutant and the package is never re-checked. Statement mutants (condition negation,
  `++`/`--`, return replacement, branch and loop rewrites) are well-typed by construction
  and skip the check.
- The local check misses context-dependent failures: constant overflow in the enclosing
  assignment, and an import or variable left unused by a return replacement. Those fail at
  build time; count build failures as NOT VIABLE.
- Equivalent mutants: static rules next to the type check (`mutator/equivalent.go`:
  `identity-operand`, `non-negative-operand`) set `Mutant.Equivalent`, which the runner
  reports `EQUIVALENT` without executing it. Every mutant run is traced too, and a LIVED
  mutant no row failed against whose processes reached exactly the sites their rows reach
  without it is `SUSPECT_EQUIVALENT` (Schuler & Zeller, STVR 2013). Neither is scored unless
  `run -count-suspect` (`Report.CountSuspect`, read through `Report.Survived`). Duplicate
  merging by compiled output (TCE) is not implemented. Other survivors are simply dropped
  from requirements.
- Per-test coverage is site coverage, not `go tool cover` blocks: with `GOMUTANT_TRACE` set the
  `mut` runtime appends every site ID the process reaches, and the runner runs each test once
  on its own that way. `-cover` cannot be used instead: `go test -c -cover -overlay` ignores
  the overlay when instrumenting, and under Bazel coverage instrumentation only exists in
  `bazel coverage`. Site coverage is exact for narrowing (a test that reaches no site of a
  mutant cannot kill it, reported `NO_COVERAGE`) and build-agnostic; its blind spot is code
  with no mutant site at all, which block coverage closes (issue #39): `Lower` puts
  `mut.Reach(id)` at the head of every block (`mutator.Blocks`: function and literal bodies,
  `if`/`else`/`for`/`range` bodies, `case` and `select` clauses), a trace-only site that is
  never a mutant. The runner files a traced ID that is no mutant's under `tests[].blocks`; the
  suspect-equivalent check compares sites and blocks. Blocks ignore every gen filter.
- Weak mutation (the Infect step of RIPR): the helpers whose mutant is a side-effect-free
  function of their operands (`Arith`, `ArithInt`, `Cmp`, `Bit`, `Shift`, `Neg`, `Cond`)
  evaluate the mutant too in a traced process and write `?id` when reached, `!id` once it
  computed another value. A row reaching a `?` site it never infected lists it in
  `tests[].uninfected` and does not run against that mutant; a mutant no reaching row infects
  is LIVED with `not_infected`, unexecuted. A floating-point zero and an integer division by
  zero count as infected. `run -weak=false` runs every reaching row. The untraced path keeps
  the identity build's cost: each helper branches to a `*Traced` twin when tracing.
- The rows of the matrix are the top-level tests, or with `run -subtests` (the `subtests`
  attribute of `mutation_test`) every subtest, so `minimize` can judge a table row. The
  baseline's `-test.v` output names the rows; a row is traced with an element-wise
  `-test.run` pattern (`^TestX$/^case$`), and per mutant the reaching rows of one parent
  run in one process (`^TestX$/^(a|b)$`), whose `--- FAIL:` lines are the kills. A parent
  failing on its own is attributed to every row under it; a hung parent to every row of it,
  since the testing package prints subtest results only when the parent finishes. Each row
  carries `parent`. Subtest names must be stable and the subtests order-independent.
- Cross-package kills: `run -extra-test pkg=bin` (the `extra_tests` attribute of
  `mutation_test`) adds the test binary of a package importing the mutated one, built
  against the same schemata sources; its rows are traced and run like the package's own and
  named `pkg.TestX` (with `tests[].pkg`), the package's own rows stay bare. Under Bazel
  `mutrim_relink` rebuilds that `go_test` from its `GoArchive`: the library is swapped for
  the schemata archive and every archive importing it recompiled, as rules_go's go_test does
  for external tests (the linker rejects mismatched export data). `minimize` takes reports
  of several packages as one matrix by qualifying bare names with the report's package.
- `run -in-diff` scopes a run to a diff: the mutants on its added lines (`changed`) and,
  unless `-diff-expand=false`, every mutant a row reaching one of them reaches (commit-relevant,
  Ojdanić et al., TOSEM 2023); the rest are `SKIPPED`. `Totals.Diff` scores both sets.
- `run -sample <fraction> [-seed N]` (the `sample` / `seed` attributes of `mutation_test`)
  keeps a fraction of the mutants, selected by `hash(id, seed)` below it: the same mutants in
  every shard and every incremental run with the same seed (issue #24; Gopinath et al., ICSE
  2015/2016, TSE 2017: uniform random sampling, ~10% sample under a point of score). The
  unselected are `SKIPPED`, the score is computed over the sample, and `totals.sampled`
  records the fraction kept.
- `run -threshold` / `-threshold-covered` (the `threshold` / `threshold_covered` attributes of
  `mutation_test`) fail the run when `score` / `covered_score` (NO_COVERAGE left out) is below
  them, after every output is written; unset, the target passes whatever the score. Each shard
  checks its own mutants, and nothing to score passes.
- A kill read from one run is not trusted blindly: `run -confirm-kills N` reruns only the
  killing tests until each has failed N runs, and a failure that does not reproduce goes to
  `suspicious_by`, not `killed_by` (a mutant whose every killer turned suspicious is LIVED).
  `run -confirm-baseline N` repeats each trace run; a test that fails in some and passes in
  others is `flaky` in `tests[]` instead of an error, its failures are never kills, and
  `minimize` drops it from the matrix and lists it in `flaky_tests`. One flaky kill would
  otherwise make a test "essential" or another "redundant" (Shi, Bell, Marinov, ISSTA 2019).
- A test failing without a mutant stops the run unless `run -skip-failing` (the
  `skip_failing` attribute of `mutation_test`): then it is `status: "failing"` in `tests[]`,
  reaches nothing and runs against no mutant, the baseline is rerun with its failing
  top-level tests `-test.skip`ped until it passes (a panic hides the tests after it), and
  `minimize` drops it from the matrix and lists it in `excluded`. No passing test is an error.
- Exclude: `_test.go`, `.pb.go`, `mock_*.go`, `//go:generate` outputs, cgo.

### Bazel integration: mutant schemata

All mutants of a package are embedded into one source (`if mut.Lt(7, a, b) {`) and selected
at runtime via `GOMUTANT_ID`. One build per package; target count = packages × shards.
Do **not** expand one `go_test` per mutant — tens of thousands of targets break Bazel
loading/analysis.

- `mutation_test(name, srcs, embed, deps, embedsrcs, shard_count)` mirrors the package's `go_test`:
  `mutrim_schemata` lowers the embedded library (one `MutrimGen` action) and provides it as a
  `GoInfo` with the same import path; a `go_test` embeds it (the identity check); a test rule
  whose executable is `mutrim` itself (`mutrim bazel-test`, no shell) re-execs that binary per
  mutant with `GOMUTANT_ID=k` and writes `report.json` (KILLED / LIVED / TIMEOUT), then
  `minimize.json` and the Stryker reports, to the undeclared outputs; its arguments are
  runfiles paths, resolved with rules_go's `go/runfiles`. TIMEOUT counts as KILLED. The runner
  drops Bazel's test-protocol variables from the child environment, since the rules_go test
  main would otherwise shard, filter and report a second time.
- Sharding via `shard_count` + `TEST_SHARD_INDEX` / `TEST_TOTAL_SHARDS` (`id % TOTAL == INDEX`).
  Within a shard the trace runs and the mutants run `-jobs` processes at once (the `jobs`
  attribute, default GOMAXPROCS). The derived timeout's floor (`-min-timeout`, 10s) is what
  every looping mutant costs, and dominates a run of fast tests.
- Mutant IDs are content hashes (function name + AST path + operator), not positions, so the
  runner can do incremental re-runs from the previous `report.json`: a kill is copied forward
  while its killers keep their `tests[].hash` (SHA-256 of the test function with the
  test-file declarations it uses, transitively, and the testdata files its literals name;
  `run -test-srcs`), any other result while the reaching tests and their hashes are
  unchanged, and either only while the mutant's `func_hash` (its function printed without
  comments, `mutator.FuncHash`) and `deps_hash` (the same over the package-level
  declarations it uses, transitively, `mutator/deps.go`) are the ones the result carries. Weekly full run corrects
  drift (a change in another package, or production code a test reaches through a
  function without mutants, is not hashed).
- `run -matrix=first` (`Options.FirstKill`) stops a mutant at its first kill: the processes
  holding a previous killer first, then the fastest, each with `-test.failfast` (not the
  `-confirm-kills` reruns). A kill before every row ran is `partial`; a full run re-executes
  it (`reusable`), a first-kill run copies it. `minimize` covers partial kills (a subset of
  the killers keeps every redundant verdict sound) and counts them in `totals.partial`.
- `export-survivors` gives each survivor a `gap` (`not_reached`, `not_infected`,
  `not_detected`, `suspect_equivalent`) and a `hint`; `run -only <ids>` re-checks a few
  mutants, copying every other result and the traces of the rows not reaching them from
  `-previous`. `skills/mutrim-kill-survivors` is the Claude Code skill for that loop.
- Accept file (`mutrim accept`, `run -accept`, `mutrim.accepted.json` for `mutrim test`):
  `[{id, reason}]`; an accepted survivor is `ACCEPTED` with its `verdict`, out of every
  score; accepted mutants still run, and an entry that stops applying is in `stale_accepts`.
  `Previous` results are un-accepted before reuse, so removing an entry scores it again.
- Critical code (`gen -critical` globs, `//mutrim:critical` doc comment, `Mutant.Critical`):
  a critical survivor (suspects included) is in `critical_survivors` and fails
  `Threshold.Check` whatever the bounds, unless accepted; a sample never drops one.
- `run -per-line` keeps one mutant per source line (lowest `sampleHash` with the seed, among
  the selectable ones), on top of `-sample`; `-time-budget` skips the mutants not started
  once the run has taken that long (`over_budget`).
- `mutrim select-tests` (`runner.SelectTests`): from reports, mutants, blocks and a diff,
  the rows reaching a mutant on an added line or the innermost block holding one, plus the
  tests whose hash changed or are new, as a `-test.run` pattern; uncovered added lines are
  `unmapped`.
- `report.json` `warnings`: a test starting a process with `os/exec` (schemata are not
  active there; from `analyzeTests`), and with `-in-diff` a changed `_test.go` of the package
  that is no test source of the run (`Diff.TestFiles`).
- With `-previous`, `report.json` carries `regressions` (`runner.CompareKills`): the mutants
  the previous run killed that now survive on an unchanged `func_hash`, with the killers that
  are gone, so deleting a redundant test can be checked; `-fail-on-regression` makes it a gate.
  No previous report leaves it absent, never "nothing lost".
- With `GOMUTANT_ID` unset, schemata source must behave identically to the original; keep a
  test that asserts this.
- Several mutants can sit on one node (the two `assignop` mutants of `x += y`, every mutant
  of one `return`). Exactly one of them rebuilds the node from its parts; the others set
  `Site.Wraps` and build their replacement around `Lowering.Current`, so the lowerings nest
  instead of discarding each other. `Lower` orders the rebuilding one first and skips a
  second one.

### Minimizer

Gain = (w_site × new sites reached + w_block × new blocks reached + w_kill × new kills) / test
time, default weights 1 : 1 : 5.
Gains only shrink as the cover grows, so the greedy is lazy (a heap of stale gains, only the
top recomputed); it selects exactly what a full scan would, ties to the first test by name.
Coverage is the cheap first pass (it narrows which tests run per mutant); kills are the
objective, and only the dominator mutants are kill requirements (`Mutation.Dominators`,
Ammann et al. ICST 2014, Kurtz et al. FSE 2016): a mutant whose killers are a strict superset
of another's is subsumed and dropped, mutants with the same killers merge into one, and
`totals` reports `killed`, `dominators`, `survived` and `dominator_score`; `-raw-matrix`
exports the uncollapsed kills. The tool never deletes tests; `mutrim minimize` reports each
redundant test with the selected tests that subsume it and how many other tests share its requirements (`shared_with`;
one is a single deletion away from essential), each essential test (it satisfies a requirement no
other test in the whole suite does, reported with the label of each such requirement) ahead of the
rest by gain, the functions whose mutants survive (weak spots), and with `-blocks` the
functions with a block no test reaches (`uncovered`, which a function without mutants can be), and
leaves the decision to a human or LLM. That reporting is a separate `minimize.Exclusives` call,
not part of `Greedy`: it builds the transpose of the matrix (requirements × tests bits, as large
as the matrix itself), so `Greedy` stays the cover only; `BenchmarkExclusives` measures it next to
`BenchmarkGreedy`, whose B/op rise is the rows carrying the report fields: its time and allocs stay put. Tests matching `-keep` (default `^TestRegression_`) or
carrying `//mutrim:keep` in their doc comment are always kept; a subtest row is protected
through its full name or its parent's tag. Exact solutions go through the
exported JSON matrix (`-matrix`) + an external MIP solver. `run -sample` leaves the
minimizer's inputs alone (a kept mutant's kills are still kills), but the requirements
it left out may have changed the verdicts, so a redundant test is weaker under it.

### Build: go.mod is primary, Bazel is secondary

- `go.mod` is the source of truth. Day-to-day development uses the mise tasks
  (`go test ./...`, golangci-lint, govulncheck). `mutator` / `criteria` / `minimize` must build
  and test without Bazel.
- Bazel (`MODULE.bazel` with rules_go + gazelle) serves two purposes: distribution as a Bazel
  module, and dogfooding. `examples/` holds fixture packages that call `mutation_test(...)` on
  themselves, so `bazel test //...` is the integration test for `defs.bzl` and the shard
  runner. `go.mod` must pin a full Go version (`go 1.27.0`): rules_go downloads that SDK.
- BUILD files are generated by gazelle; do not hand-edit them, except to add
  `mutation_test(...)` calls, which gazelle leaves alone. Tests that shell out to `go` or read
  `mutator/testdata` are excluded from Bazel in the root `BUILD.bazel`; `go test ./...` covers
  them. `lint:bazel` runs `gazelle -mode=diff` and buildifier, `test:bazel` runs
  `bazel test //...`.
- Bazel CI runs in its own workflow on `ubuntu-latest` (compute-bound); the Go lint/test
  workflow stays on the template defaults.

### Conventions

- User documentation is the Astro Starlight site in `docs/` (pnpm, `MISE_ENV=docs`), in English
  (`docs/src/content/docs/`) and Japanese (its `ja/` mirror; update both together), published to GitHub Pages by `.github/workflows/docs.yml`; keep
  `README.md` to a short overview that links there.
- `mutrim.extra.json` and `mutrim.accepted.json` are source files, committed with the code.
- Generated artifacts (`mutants.json`, `report.json`, `mutation-report.json`, coverage
  matrices) are never committed.
- Output on stdout is JSON only; logs go to stderr.
- Reference implementations: gremlins `internal/engine` / `internal/mutator`, cargo-mutants
  `--shard`, PIT (schemata + incremental analysis).
