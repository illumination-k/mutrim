---
title: Scoping a run to a diff
description: "Run only the mutants a pull request is relevant to."
---

`run -in-diff` runs only the mutants a unified diff is relevant to, which is what a
pull request needs:

```bash
git diff --unified=0 --merge-base origin/main > pr.diff
go run ./cmd/mutrim run -test-bin pkg.test -mutants mutants.json -in-diff pr.diff -out report.json
```

The scope is the commit-relevant mutants, found through the per-test trace: the mutants
on the lines the diff adds (`changed: true` in `report.json`), the tests reaching any of
them (they exercise the change), and every mutant those tests reach, in whichever file of
the package. Most commit-relevant mutants lie outside the changed lines (Ojdanić et al.,
TOSEM 2023), so the lines alone miss them; `-diff-expand=false` keeps the lines alone.

Every other mutant is reported `SKIPPED`: it is not executed and counts towards no score.

Only the new side of the diff is read. A removed line holds no mutant, and a context line
is code the diff did not change, so a mutant is kept when its span overlaps an added line;
`_test.go` files are skipped, since mutants never live there. The diff's paths are matched
against a mutant's file by path suffix, so a repository-relative diff matches both the
absolute paths of a `go list` run and the execroot-relative ones of a Bazel run.

`gen` is unchanged: mutant IDs are content hashes, so `mutants.json` is the same either
way and a scoped run stays comparable with a full one. The diff must be taken against the
sources the test binary was built from; mutrim does not verify that, and a diff of another
tree simply selects the wrong lines.

Under Bazel the diff is passed by path, which keeps the runner hermetic:

```bash
git diff --unified=0 --merge-base origin/main > "$PWD/pr.diff"
bazel test --test_env=MUTRIM_IN_DIFF="$PWD/pr.diff" //...:all
# the changed lines alone
bazel test --test_env=MUTRIM_IN_DIFF="$PWD/pr.diff" --test_arg=-diff-expand=false //...:all
```

A test file the diff changes in the package's directory that is not among the run's test
sources (`-test-srcs`, the `srcs` and `extra_tests` of `mutation_test`) is a test that ran
against no mutant, usually a file a BUILD target forgot: `report.json` lists it under
`warnings`, and the run logs it. Without `-test-srcs` nothing is checked.

## Selecting the tests a diff can break

The traces of an earlier run also say which tests a change can break, without mutating
anything: `mutrim select-tests` reads the reports, `mutants.json`, `blocks.json` and a diff,
and lists the rows that reach a mutant on an added line or the innermost block holding one,
plus, with `-test-srcs`, the tests whose source changed or that the reports lack (they were
never traced). `run` is a `-test.run` pattern over the package's own top-level tests:

```bash
mutrim select-tests -mutants mutants.json -blocks blocks.json -in-diff pr.diff \
  -test-srcs "$(ls ./calc/*_test.go | paste -sd,)" report.json > selection.json
go test ./calc -run "$(jq -r .run selection.json)"
```

An added line no mutant or block covers, such as a package-level declaration, is listed in
`unmapped`, and a test may depend on it through anything it reaches: run every test then.
The selection is only as fresh as the reports, so refresh them with the periodic full run.
