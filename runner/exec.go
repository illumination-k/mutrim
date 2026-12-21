// Process execution: how a test binary runs, how its exit is classified,
// and how the runs are traced and rerun against a mutant. What runs, in
// what order, and what the output means is runner.go's.
package runner

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// traceTests runs every row on its own with GOMUTANT_TRACE set and
// returns, per row, its duration and the sites and blocks it reached. Options.
// ConfirmBaseline repeats each row, and the results are merged: the sites
// of every run, the longest duration, and Flaky when the row failed in
// some runs but not all. A row that fails every run is an error, like a
// failing baseline, unless Options.SkipFailing records it TestFailing;
// a row in failing (failed in the baseline) is recorded so without being
// traced, and a row in kept keeps that trace without being run. A row whose run dies from infrastructure is an
// error too: nothing was observed, so flakiness cannot be told from a
// broken trace and the run stops.
func (o Options) traceTests(ctx context.Context, rows []row, failing map[string]bool, kept map[string]Test) ([]Test, error) {
	dir, err := os.MkdirTemp("", "mutrim-trace-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a leftover temp dir is harmless

	runs := max(o.ConfirmBaseline, 1)
	tests := make([]Test, len(rows))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(o.jobs())
	for i, rw := range rows {
		if failing[o.qualify(rw)] {
			tests[i] = o.failingTest(rw)
			continue
		}
		if t, ok := kept[o.qualify(rw)]; ok {
			tests[i] = t
			continue
		}
		g.Go(func() error {
			t, err := o.traceTest(ctx, rw, runs, func(run int) string {
				return filepath.Join(dir, fmt.Sprintf("%d-%d.trace", i, run))
			})
			tests[i] = t
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return tests, nil
}

// traceTest runs row rw runs times on its own, tracing run k to trace(k),
// and merges the runs as traceTests describes.
func (o Options) traceTest(ctx context.Context, rw row, runs int, trace func(run int) string) (Test, error) {
	t := o.test(rw)
	name := t.Name
	sites, weak, infected := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var failures int
	var failed *execResult
	for run := range runs {
		res, err := o.exec(ctx, o.bins[rw.bin], "", trace(run), testPattern([]string{rw.name}), "", 0)
		if err != nil {
			return Test{}, err
		}
		if res.Status == RunError {
			return Test{}, fmt.Errorf("runner: %s: infrastructure failure while run on its own; the tests must pass without a mutant\n%s", name, res.output)
		}
		if res.Status != Lived {
			failures++
			failed = res
		}
		tr, err := readTrace(trace(run))
		if err != nil {
			return Test{}, err
		}
		maps.Copy(sites, tr.reached)
		maps.Copy(weak, tr.weak)
		maps.Copy(infected, tr.infected)
		t.DurationMS = max(t.DurationMS, res.DurationMS)
	}
	if failures == runs {
		if o.SkipFailing {
			return o.failingTest(rw), nil
		}
		return Test{}, fmt.Errorf("runner: %s fails when run on its own (%s); the tests must pass without a mutant\n%s", name, failed.Status, failed.output)
	}
	t.Flaky = failures > 0
	// A traced ID that is no mutant's is a block's (mut.Reach).
	t.Sites, t.Blocks = []string{}, []string{}
	for _, id := range slices.Sorted(maps.Keys(sites)) {
		if !o.sites[id] {
			t.Blocks = append(t.Blocks, id)
			continue
		}
		t.Sites = append(t.Sites, id)
		// A site whose mutant no run made compute another value: the
		// row cannot kill it (weak mutation; see mut).
		if weak[id] && !infected[id] {
			t.Uninfected = append(t.Uninfected, id)
		}
	}
	return t, nil
}

// test is row rw's entry in the report, before it is traced.
func (o Options) test(rw row) Test {
	top, _, _ := strings.Cut(rw.name, "/")
	t := Test{Name: o.qualify(rw), Pkg: o.bins[rw.bin].Pkg, Hash: o.hashes[rw.bin][top], Sites: []string{}, Blocks: []string{}}
	if p := parent(rw.name); p != "" {
		t.Parent = o.qualify(row{rw.bin, p})
	}
	return t
}

// failingTest is the entry of row rw failing without a mutant: it reaches
// nothing, so it runs against no mutant.
func (o Options) failingTest(rw row) Test {
	t := o.test(rw)
	t.Status = TestFailing
	return t
}

// traced is what a GOMUTANT_TRACE file lists: the sites and blocks the
// process reached, the sites among them whose helper compared its mutant
// with the original (weak), and the ones whose mutant computed another
// value at least once (infected).
type traced struct {
	reached, weak, infected map[string]bool
}

// readTrace reads a GOMUTANT_TRACE file (see mut for its lines) and
// removes it; a missing file means nothing was reached.
func readTrace(path string) (traced, error) {
	tr := traced{reached: map[string]bool{}, weak: map[string]bool{}, infected: map[string]bool{}}
	data, err := os.ReadFile(path) //nolint:gosec // our own temp file
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return tr, err
	}
	for line := range strings.FieldsSeq(string(data)) {
		switch {
		case strings.HasPrefix(line, "!"):
			tr.infected[line[1:]] = true
		case strings.HasPrefix(line, "?"):
			tr.weak[line[1:]] = true
			tr.reached[line[1:]] = true
		default:
			tr.reached[line] = true
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return tr, err
	}
	return tr, nil
}

// runMutant runs the rows reaching mutant id against it and merges the
// outcomes. A -test.run pattern selects the subtests of one parent, so the
// rows run in one process per binary and parent; KILLED wins over TIMEOUT, which wins
// over RUN_ERROR, which wins over LIVED, and every process's killers are
// recorded, so killed_by is the complete kill matrix.
//
// A failure is a kill only when it is trustworthy: a row flaky marks fails
// on its own, so its failure says nothing about the mutant, and with
// Options.ConfirmKills the other failures must reproduce in every rerun.
// The rest are recorded in suspicious_by, and a group whose every killer
// turned suspicious counts as LIVED.
//
// A group that dies from infrastructure is a RUN_ERROR: no test failed, so
// nothing can be said of the mutant. It never overrides a kill of another
// group — that kill is a real observation — but it does override LIVED:
// nothing was observed to pass either.
//
// Every process is traced, and a LIVED mutant no row failed against, not
// even suspiciously, and whose processes reached exactly the sites and
// blocks their rows reach without it is SUSPECT_EQUIVALENT: it changed
// neither an outcome nor the path taken. The trace is the union over a process's
// rows, compared with the union of their own.
//
// With Options.FirstKill the groups run in killOrder and the run stops at
// the first one that kills: a result killed before every row ran is
// Partial.
func (o Options) runMutant(ctx context.Context, id string, rows []row, timeout time.Duration, ref baseline, killers []string) (Result, error) {
	r := Result{MutantID: id, Status: Lived, TimeoutMS: timeout.Milliseconds()}
	differed := false
	byBin := make([][]string, len(o.bins))
	for _, rw := range rows {
		byBin[rw.bin] = append(byBin[rw.bin], rw.name)
	}
	var groups []group
	for bin, names := range byBin {
		for _, g := range groupByParent(names) {
			groups = append(groups, group{bin: bin, rows: g})
		}
	}
	if o.FirstKill {
		o.killOrder(groups, killers, ref)
	}
	for _, g := range groups {
		status, changed, err := o.runGroup(ctx, &r, g.bin, g.rows, timeout, ref)
		if err != nil {
			return Result{}, err
		}
		differed = differed || changed
		if rank[status] > rank[r.Status] {
			r.Status = status
		}
		if o.FirstKill && (status == Killed || status == Timeout) {
			break
		}
	}
	if r.Status == Lived && !differed {
		r.Status = SuspectEquivalent
	}
	r.Partial = o.FirstKill && (r.Status == Killed || r.Status == Timeout) && r.TestsRun < len(rows)
	return r, nil
}

// group is the rows of one binary and parent, which run in one process.
type group struct {
	bin  int
	rows []string
}

// killOrder sorts groups for Options.FirstKill: those holding a row that
// killed the mutant before (killers, by their name in the report) first,
// then the fastest, by the traced durations of their rows.
func (o Options) killOrder(groups []group, killers []string, ref baseline) {
	key := func(g group) (killed bool, ms int64) {
		for _, name := range g.rows {
			q := o.qualify(row{g.bin, name})
			killed = killed || slices.Contains(killers, q)
			ms += ref.durations[q]
		}
		return killed, ms
	}
	slices.SortStableFunc(groups, func(a, b group) int {
		ka, ma := key(a)
		kb, mb := key(b)
		if ka != kb {
			if ka {
				return -1
			}
			return 1
		}
		return cmp.Compare(ma, mb)
	})
}

// baseline is what the trace runs observed without a mutant, which a
// mutant's runs are judged against.
type baseline struct {
	// flaky holds the rows Test.Flaky marks, by their name in the report.
	flaky map[string]bool
	// sites holds the sites and blocks each row reaches (Test.Sites and
	// Test.Blocks), by its name in the report.
	sites map[string][]string
	// traceDir receives the traces of the mutants' runs.
	traceDir string
	// durations holds each row's traced duration, by its name in the report.
	durations map[string]int64
}

// reached is the union of the sites the rows reach.
func (b baseline) reached(rows []string) map[string]bool {
	out := map[string]bool{}
	for _, r := range rows {
		for _, id := range b.sites[r] {
			out[id] = true
		}
	}
	return out
}

// runGroup runs the rows of one binary and parent against mutant r,
// records its kills in r and returns the group's status, and whether the
// mutant made a row fail or changed the sites the rows reach.
func (o Options) runGroup(ctx context.Context, r *Result, bin int, group []string, timeout time.Duration, ref baseline) (status Status, changed bool, err error) {
	b := o.bins[bin]
	trace := filepath.Join(ref.traceDir, r.MutantID+".trace")
	run := o
	if o.FirstKill {
		// A group's run stops at its first failure too; the kill reruns
		// of confirmKills do not, since every killer must reproduce.
		run.Args = append([]string{"-test.failfast"}, o.Args...)
	}
	res, err := run.exec(ctx, b, r.MutantID, trace, testPattern(group), "", timeout)
	if err != nil {
		return "", false, err
	}
	tr, err := readTrace(trace)
	if err != nil {
		return "", false, err
	}
	reached := tr.reached
	qualified := make([]string, len(group))
	for i, name := range group {
		qualified[i] = o.qualify(row{bin, name})
	}
	ran, failed := parseOutput(res.output, res.Status == Timeout, group)
	changed = len(failed) > 0 || !maps.Equal(reached, ref.reached(qualified))
	r.TestsRun += ran
	r.DurationMS += res.DurationMS

	candidates := []string{}
	for _, name := range failed {
		if q := o.qualify(row{bin, name}); ref.flaky[q] {
			r.SuspiciousBy = append(r.SuspiciousBy, q)
		} else {
			candidates = append(candidates, name)
		}
	}
	killed, suspicious, ms, err := o.confirmKills(ctx, b, r.MutantID, candidates, timeout)
	if err != nil {
		return "", false, err
	}
	for _, name := range killed {
		r.KilledBy = append(r.KilledBy, o.qualify(row{bin, name}))
	}
	for _, name := range suspicious {
		r.SuspiciousBy = append(r.SuspiciousBy, o.qualify(row{bin, name}))
	}
	r.DurationMS += ms

	if len(failed) > 0 && len(killed) == 0 {
		// Every failure of this group is suspicious, so nothing here
		// tells the mutant from the original.
		return Lived, changed, nil
	}
	return res.Status, changed, nil
}

// rank orders the statuses of a group's run, weakest first: the run's own
// verdicts count more than what it could not observe.
var rank = map[Status]int{Lived: 0, RunError: 1, Timeout: 2, Killed: 3}

// confirmKills reruns the rows of binary b that failed against mutant id,
// which share a parent, until each of them has failed Options.ConfirmKills runs in
// total or has passed once. It returns the rows whose failure reproduced
// every time, in the order given, the rest as suspicious, and the time the
// reruns took. Fewer than two runs confirms nothing and reruns nothing.
func (o Options) confirmKills(ctx context.Context, b Binary, id string, killers []string, timeout time.Duration) (killed, suspicious []string, ms int64, err error) {
	if o.ConfirmKills < 2 || len(killers) == 0 {
		return killers, nil, 0, nil
	}
	still := killers
	for range o.ConfirmKills - 1 {
		if len(still) == 0 {
			break
		}
		res, err := o.exec(ctx, b, id, "", testPattern(still), "", timeout)
		if err != nil {
			return nil, nil, 0, err
		}
		ms += res.DurationMS
		_, still = parseOutput(res.output, res.Status == Timeout, still)
	}
	for _, name := range killers {
		if slices.Contains(still, name) {
			killed = append(killed, name)
		} else {
			suspicious = append(suspicious, name)
		}
	}
	return killed, suspicious, ms, nil
}

type execResult struct {
	Status     Status
	DurationMS int64
	output     []byte
}

var (
	// panicLine matches the runtime's panic header, which a test's
	// failure prints before any --- FAIL: line the run would show.
	panicLine = regexp.MustCompile(`(?m)^panic:`)
	// runtimeStack matches a goroutine dump, which the runtime prints
	// around a fatal error or a panic it could not recover.
	runtimeStack = regexp.MustCompile(`(?m)^goroutine \d+ \[`)
	// fatalErrors are the runtime's fatal errors that never come from a
	// test: out of memory, deadlocks, concurrent map misuse. The runtime
	// prints them with a stack and exits 2.
	fatalError = []byte("fatal error:")
)

// exec runs the tests of binary b the -test.run pattern selects (all when
// empty) with mutant id active (none when empty), tracing to the trace
// file when given, and classifies the exit. The -test.skip pattern skip
// (none when empty) drops tests from the selection. A zero timeout means
// none.
func (o Options) exec(ctx context.Context, b Binary, id, trace, pattern, skip string, timeout time.Duration) (*execResult, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	args := []string{"-test.v"}
	if pattern != "" {
		args = append(args, "-test.run", pattern)
	}
	if skip != "" {
		args = append(args, "-test.skip", skip)
	}
	args = append(args, o.Args...)

	cmd := exec.CommandContext(ctx, b.Path, args...) //nolint:gosec // running the user's test binary is the point
	cmd.Dir = b.Dir
	cmd.Env = childEnv(os.Environ(), id, trace)
	cmd.WaitDelay = time.Second

	start := time.Now()
	out, err := cmd.CombinedOutput()
	res := &execResult{output: out, DurationMS: time.Since(start).Milliseconds()}

	var exitErr *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Status = Timeout
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err == nil:
		res.Status = Lived
	case errors.As(err, &exitErr):
		res.Status = classifyExit(res.output, exitErr.ExitCode())
	default:
		return nil, fmt.Errorf("runner: exec %s: %w", b.Path, err)
	}
	return res, nil
}

// classifyExit reclassifies the non-zero exit of the test binary. A ---
// FAIL: or panic: line in the output means the failure came from inside
// a test, so the tests' verdict stands: a kill, whatever else the run
// printed (the gomutants rule). Otherwise anything that says the process
// died from outside the tests is a RUN_ERROR — the infrastructure
// failed, not the tests:
//
//   - the runtime hit a fatal error (out of memory, a deadlock), which
//     looks the same from a mutant that deadlocks,
//   - the process was killed by a signal (a sandbox kill): os.ExitCode
//     reports -1, the parent's "signal: killed",
//   - exit status 2 with a runtime stack (the runtime could not recover
//     a signal, so it dumped the goroutines and exited), or
//   - an exit code the testing package never uses, which only an os.Exit
//     of the tests themselves or a mutant flipping the condition
//     guarding one produces.
//
// Anything else — a bare exit 1 or 2 without a test failing — is a
// kill: the testing package exits 1 when a test fails and 2 is left to
// the binary itself, and no pattern tells those apart.
func classifyExit(out []byte, exitCode int) Status {
	if failLine.Match(out) || panicLine.Match(out) {
		return Killed
	}
	if bytes.Contains(out, fatalError) || exitCode == -1 || (exitCode == 2 && runtimeStack.Match(out)) || exitCode >= 3 {
		return RunError
	}
	return Killed
}

// droppedEnv lists the variables the test binary must not inherit: the
// mutant selection and tracing themselves, and the parts of Bazel's test
// protocol that a rules_go test binary acts on. Under a sharded
// mutation_test the binary would otherwise shard its own tests again,
// apply --test_filter over the runner's -test.run, fail fast, time itself
// out, and overwrite the runner's test.xml with the last mutant's outcome.
var droppedEnv = map[string]bool{
	"GOMUTANT_ID":                      true,
	"GOMUTANT_TRACE":                   true,
	"TEST_TOTAL_SHARDS":                true,
	"TEST_SHARD_INDEX":                 true,
	"TEST_SHARD_STATUS_FILE":           true,
	"TESTBRIDGE_TEST_ONLY":             true,
	"TESTBRIDGE_TEST_RUNNER_FAIL_FAST": true,
	"TEST_TIMEOUT":                     true,
	"XML_OUTPUT_FILE":                  true,
}

// childEnv derives the test binary's environment from env, with mutant id
// selected (none when empty) and reached sites traced to the trace file
// (not traced when empty).
func childEnv(env []string, id, trace string) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if !droppedEnv[key] {
			out = append(out, kv)
		}
	}
	out = append(out, "GOMUTANT_ID="+id)
	if trace != "" {
		out = append(out, "GOMUTANT_TRACE="+trace)
	}
	return out
}
