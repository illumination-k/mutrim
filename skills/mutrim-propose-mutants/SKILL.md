---
name: mutrim-propose-mutants
description: Propose mutants that look like real bugs for a Go package and add them to mutrim.extra.json. Use when asked for LLM-based or realistic mutants, or to test whether a package's tests would catch a likely bug.
---

# Propose mutants for mutrim

The rule-based operators swap operators and drop statements. You add the mistakes they cannot
make: a case left out, the wrong variable of the same type, an error swallowed, state not reset.
You write the proposals yourself here; `mutrim propose -cmd` asks a separate model instead.

## 1. Read what to propose for

```sh
mutrim propose -in-diff origin/main ./path/to/pkg   # or no -in-diff for the whole package
```

This prints one entry per function, with a `prompt` holding its source, the mutants that already
exist and the rules a proposal must follow. Nothing is written. Look at the callers and at past
bug fixes of the code too (`git log -p --grep fix -- <file>`): a bug that happened once is the best
proposal.

## 2. Write the entries

Add them to `mutrim.extra.json` in the module's root, or to the file the package's
`mutation_test` names in `extra`:

```json
[
  {
    "file": "path/to/pkg/file.go",
    "func": "(*Cart).Add",
    "original": "append(c.items, x)",
    "replacement": "append(c.items[:0], x)",
    "description": "forgets the earlier items: adding twice leaves one"
  }
]
```

`file` is relative to the module's root. The description names an input that shows the mistake; when
you cannot name one, drop the proposal.

## 3. Check them

```sh
mutrim propose -n 0 ./path/to/pkg
```

An entry that does not compile, names no single place or repeats another mutant is taken out of the
file and listed under `stale` with the reason. Fix it and add it again.

## 4. Run them

```sh
mutrim test -extra mutrim.extra.json ./path/to/pkg
```

Report the proposals that survive, `SUSPECT_EQUIVALENT` ones included: each is a likely bug the
tests would miss. To act on them, follow the `mutrim-kill-survivors` skill.

## Rules

- Keep a mutant inside the process: it runs in the package's tests, so it must not delete files,
  start processes or reach the network where the original does not.
- Never change production code or tests to make a proposal fit.
