---
title: External mutants
description: "Have an LLM propose mutants, feed in those mined from bug fixes, and hand the survivors out."
---

The rule-based operators stay the default. External mutants are opt-in: mutrim reads
them, type-checks them and runs them like its own, and exports what survives. `mutrim
propose` fills the file by asking a language model, through a command you give it: mutrim
contains no SDK, model name or key. Both directions are plain JSON, so any other loop (a
coding agent, a script mining a project's bug-fix commits) can sit on the other side too.

LLM mutants find more real faults than rule-based ones (Wang et al., TOSEM 2026: 88% vs
42% fault detection on 851 bugs) but compile less often and duplicate more; operators
mined from a project's own fixes catch faults classic ones cannot (Brown et al., FSE
2017). mutrim's type check and content-hash IDs are what make such proposals usable.

## Propose: `mutrim propose`

```sh
# Ask about the functions a branch changes; -cmd is any command that reads a
# prompt on stdin and prints the answer.
mutrim propose -cmd 'claude -p --tools ""' -in-diff origin/main ./...

# Run what was kept next to the generated mutants.
mutrim test -extra mutrim.extra.json ./...
```

The command runs once per function, `-p` at a time. A prompt holds the function, the imports
of its file, the declarations of the package it uses, and the mutants that already exist. Of
the answer, mutrim keeps the proposals that name one site, compile (also in the form the
schemata give them) and repeat no other mutant. The reasons for the others go back to the
model in a second prompt (`-rounds`, default 2). A function without a rule-based mutant to
run, such as a logging helper, is not asked about.

What is kept is added to `mutrim.extra.json` (`-o`). **Commit that file**: a model answers
differently each time, so the file, not the model, is what makes a run reproducible, and a
build or a CI run needs neither a model nor a network. Review it like code, since its
rewrites run inside your tests. Mutant IDs hash the rewrite and not its description, so
`-previous` and the accept file work as for generated mutants.

Running it again only fills gaps. A function that has `-n` entries (default 3, and at most one
per statement) is not asked about, and an entry whose code has changed is taken out and
listed under `stale`. The result is printed as JSON, with every rejection and its reason.

| Flag                                 | Meaning                                                                                                      |
| ------------------------------------ | ------------------------------------------------------------------------------------------------------------ |
| `-cmd`                               | shell command answering a prompt; without it, the prompts are printed as JSON and nothing is run or written  |
| `-o`                                 | the file to add to (default `mutrim.extra.json`); one per module, or one per package under Bazel             |
| `-n`                                 | proposals to have per function; `0` asks nothing and only checks the file, taking out what no longer applies |
| `-rounds`                            | times to ask about a function                                                                                |
| `-in-diff <ref>`                     | only the functions `git diff --merge-base <ref>` adds lines to                                               |
| `-match`, `-files`, `-exclude-files` | only these functions and files, as `gen`                                                                     |
| `-p`, `-timeout`                     | commands run at once (default 4), and the time limit of each (default 5m)                                    |

Each function costs one or two calls, and its source goes to whatever `-cmd` talks to. Run it
without `-cmd` first to see how many prompts there are and what they say.

A proposal that survives is worth a look even as `SUSPECT_EQUIVALENT`: that verdict means no
test took another path, which a wrong value nobody asserts on does not do either.

`skills/mutrim-propose-mutants/SKILL.md` is a Claude Code skill for the case where the agent
in the session writes the proposals itself.

## Input: `gen -extra`

```json
[
  {
    "file": "calc.go",
    "func": "Clamp",
    "line": 11,
    "original": "hi",
    "replacement": "hi - 1",
    "description": "off-by-one upper bound"
  },
  {
    "file": "calc.go",
    "func": "Words",
    "original": "n++",
    "replacement": "n += 2"
  }
]
```

```sh
mutrim gen -extra extra.json -schemata out -o mutants.json ./calc
mutrim test -extra extra.json ./...   # the one-shot driver takes it too
```

- `file` is best written relative to the module's root, which names one file. A trailing part
  goes to the first loaded package that has such a file.
- The site is found by its source text: `original` is compared with every expression or
  statement of `file` regardless of spacing. `func`,
  `line` and `col` narrow the search; an `original` matching several sites is an error
  that asks for them.
- When `original` and `replacement` both parse as expressions, the expression is
  replaced; otherwise `original` is one statement and `replacement` zero or more
  (empty removes it). A call that is a statement (`mu.Lock()`) is replaced as one.
- Each entry becomes a mutant of operator `extra`, with its own content-hash ID, which
  the description is no part of. It is
  type-checked by re-checking the whole package with the rewrite in place, so an unused
  variable or a mismatched type is caught; a failing entry is `viable: false` with the
  error in `reason`. Entries that name no single site are reported on stderr and skipped,
  fatal only with `-extra-strict`.
- An entry whose rewrite a generated mutant (or an earlier entry) already makes is
  ignored as `duplicate`, with `reason` naming that mutant; one that changes nothing is
  `equivalent: "identical"`.
- Inline directives (`//mutrim:disable extra`) and the gen filters apply; the arid rules
  do not, since a proposal is deliberate.
- Schemata embed an expression as `func() T { if mut.Active(id) { return repl }; return orig }()`
  and a statement as `if mut.Active(id) { repl } else { orig }`, so only one side runs.
  The type check tries that form too. An expression that must be addressable or constant, whose type the file cannot name,
  or a statement that declares or carries a label is not viable.

### Keep past bugs caught

A bug worth breaking the code for once, to see the test fail, is worth an entry: the check
can then be run again. For that use, run the file alone and let nothing drop out of it.

```python
mutation_test(
    name = "mutant_calc_extra",
    srcs = ["calc_test.go"],
    embed = [":calc"],
    count_suspect = True,
    extra = "mutrim.extra.json",
    extra_strict = True,
    operators = ["extra"],
    threshold = 1.0,
)
```

- `operators = ["extra"]` (`-operators extra`) makes no rule-based mutant, so the threshold
  counts the entries only.
- `extra_strict` (`gen -extra-strict`) fails the build on an entry that makes no mutant to
  run: its code is gone, it does not compile, it changes nothing, or another mutant or a
  filter leaves it out. Otherwise a refactoring would take entries out of the check without
  a word.
- `count_suspect` makes a `SUSPECT_EQUIVALENT` entry a survivor, which the score leaves out
  by default.

## Output: `export-survivors`

```sh
mutrim export-survivors -mutants mutants.json -srcs ./calc -o survivors.json report.json
```

Each LIVED, NO_COVERAGE and SUSPECT_EQUIVALENT mutant comes with its unified diff, the
source of its function, and the tests that reach it (from the trace) with their source:
what a loop needs to write a killing test (Foster et al., FSE 2025: 73% of such generated
tests were accepted at Meta) or to judge the mutant equivalent (Tian et al., ISSTA 2024).
`-srcs` names the files or directories holding the sources and their `_test.go` files.

Each entry also says which step of a fault's detection its tests miss (`gap`, after RIPR) and
gives a `hint` for the test that would kill it: `not_reached` (no test runs the code),
`not_infected` (tests run it, but none makes the mutant compute another value: a boundary
input is missing; each such test is marked `uninfected`), `not_detected` (the value changes
but nothing asserts on it) and `suspect_equivalent` (judge it equivalent or find the input
that tells it apart).

A loop re-checks one survivor in seconds with `run -only <id>` (`mutrim test -only <id>`):
that mutant runs whatever `-previous` says, every other result is copied from `-previous`,
and only the tests that are new, rewritten or reach it are traced again, so the report stays
whole and can be the next run's `-previous`.

An equivalent or intended survivor goes into an accept file instead of a test: `mutrim accept
-reason "..." <id>` adds it to `mutrim.accepted.json` (`-file` names another, `-remove` takes
it out), which is committed with the code. `run -accept <file>` (`mutrim test` reads
`mutrim.accepted.json` when it exists) reports an accepted survivor `ACCEPTED`, with the
status it observed in `verdict` and the file's `reason`; it counts towards no score
(`totals.accepted`), no weak spot and no threshold. An accepted mutant still runs, and an
entry that no longer applies is listed in `stale_accepts`: `killed` (a test kills it now),
`not_viable`, `excluded` (a filter, directive or static rule already leaves it out) or
`missing` (no mutant has the ID any more: the code changed). Mutant IDs are content hashes,
so an entry survives a move of the code but not an edit of the mutated site.

`skills/mutrim-kill-survivors/SKILL.md` is a Claude Code skill for that loop: export, act on
the gap, re-check with `-only`, accept what is equivalent.
