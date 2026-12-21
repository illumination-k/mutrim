package runner

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/illumination-k/mutrim/mutator"
)

// Status is the outcome of one mutant.
type Status string

const (
	// Killed means at least one test failed with the mutant active.
	Killed Status = "KILLED"
	// Lived means every test that reaches the mutant passed with it active.
	Lived Status = "LIVED"
	// Timeout means the test binary exceeded the per-mutant timeout; it
	// counts as killed in the totals, since the original suite passed.
	Timeout Status = "TIMEOUT"
	// RunError means the test binary died from outside the tests — the
	// runtime hit a fatal error, the process was killed by a signal, or
	// the binary exited with a code the testing package never uses — so
	// nothing the run observed says anything about the mutant. It is no
	// kill (nothing failed) and no survivor (nothing passed either): it
	// counts towards no score and is executed again on the next run.
	RunError Status = "RUN_ERROR"
	// NoCoverage means no test reaches the mutant's site, so it was not
	// executed; it counts as surviving in the totals.
	NoCoverage Status = "NO_COVERAGE"
	// NotViable means the mutant was never executed: it did not
	// type-check or could not be embedded as schemata.
	NotViable Status = "NOT_VIABLE"
	// Skipped means a diff scoped the run (Options.InDiff) or the run's
	// sample left the mutant out (Options.Sample), so it was never
	// executed; like Ignored it counts towards no score.
	Skipped Status = "SKIPPED"
	// Ignored means a gen filter or an inline //mutrim:disable directive
	// excluded the mutant, so it was never built or executed; like
	// NotViable it counts towards no score, but it says the suppression
	// was asked for.
	Ignored Status = "IGNORED"
	// Equivalent means a static rule proved the mutant computes what the
	// original does (mutator.Mutant.Equivalent), so it was never built
	// or executed; it counts towards no score.
	Equivalent Status = "EQUIVALENT"
	// SuspectEquivalent means every test reaching the mutant passed, as
	// for LIVED, and reached exactly the sites it reaches without the
	// mutant: the mutant changed neither the outcome nor the path taken,
	// which predicts an equivalent mutant (Schuler & Zeller, STVR 2013).
	// It counts towards no score unless Report.CountSuspect.
	SuspectEquivalent Status = "SUSPECT_EQUIVALENT"
	// Accepted means the run's verdict was a survivor (Result.Verdict) and
	// an accept file (Options.Accepted) records the mutant as one to keep,
	// usually equivalent: it counts towards no score, the weak spots or
	// the threshold, and minimize ignores it like an equivalent mutant.
	Accepted Status = "ACCEPTED"
)

// Executed reports whether the status came from running the tests, and
// so is worth copying forward from a previous report. A RUN_ERROR came
// from outside the tests, so it says nothing about the mutant: copying
// it forward would hide a mutant whose runs keep dying from
// infrastructure, so it is executed again instead.
func (s Status) Executed() bool {
	return s == Killed || s == Lived || s == Timeout || s == SuspectEquivalent
}

// Test is one entry of the report's tests, a row of the kill matrix: a
// top-level test, or with Options.Subtests a subtest, run on its own
// against the unmutated package.
type Test struct {
	// Name is the test's name, qualified as Pkg.TestX when it belongs to
	// another package than the mutated one (Options.ExtraTests).
	Name string `json:"name"`
	// Pkg is the import path of the package of an extra test binary; empty
	// for the mutated package's own tests.
	Pkg string `json:"pkg,omitempty"`
	// Parent is the test that runs this one as a subtest (`TestX` for
	// `TestX/case`), qualified like Name; empty for a top-level test.
	Parent string `json:"parent,omitempty"`
	// Hash is the SHA-256 of the source text of the test function (of
	// the parent for a subtest), with the declarations of the test files
	// it uses and the testdata files it names (HashTests), read from
	// Options.TestSrcs or
	// Binary.Srcs; empty without them. Options.Previous copies a result
	// forward only while the tests it was observed with keep their hash.
	Hash       string `json:"hash,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	// Sites lists the IDs of the mutants whose site the test reaches; only
	// these can be killed by it.
	Sites []string `json:"sites"`
	// Uninfected lists the sites among Sites whose mutant never computed
	// another value than the original while the test ran (weak mutation,
	// see mut): the test runs exactly as it would with the mutant active,
	// so it cannot kill it, and the mutant is not run against it.
	Uninfected []string `json:"uninfected,omitempty"`
	// Blocks lists the IDs of the blocks (mutator.Block) the test reaches:
	// the rest of its trace, which covers code with no mutant site too.
	Blocks []string `json:"blocks"`
	// Flaky says the test failed in some of the Options.ConfirmBaseline
	// runs against the unmutated package and passed in others. Its
	// failures are no kills (they land in Result.SuspiciousBy), and
	// minimize leaves it out of the cover entirely.
	Flaky bool `json:"flaky,omitzero"`
	// Status is TestFailing for a test that fails without a mutant, which
	// Options.SkipFailing keeps out of the run instead of failing it; empty
	// otherwise. Such a test reaches nothing and kills nothing, and
	// minimize leaves it out of the cover.
	Status TestStatus `json:"status,omitempty"`
}

// TestStatus is the state of a Test other than a passing one.
type TestStatus string

// TestFailing marks a test that fails without a mutant (Options.SkipFailing).
const TestFailing TestStatus = "failing"

// Result is one entry of report.json.
type Result struct {
	MutantID string `json:"mutant_id"`
	Status   Status `json:"status"`
	// Class is the mutant's class (mutator.Mutant.Class), which
	// Totals.Classes groups the score by.
	Class string `json:"class,omitempty"`
	// Critical copies mutator.Mutant.Critical: a survivor fails the run
	// (Report.CriticalSurvivors).
	Critical bool `json:"critical,omitzero"`
	// FuncHash is the hash of the mutant's function the result was
	// observed with (mutator.Mutant.FuncHash). Options.Previous copies the
	// result forward only while it is unchanged.
	FuncHash string `json:"func_hash,omitempty"`
	// DepsHash is mutator.Mutant.DepsHash, checked like FuncHash.
	DepsHash string `json:"deps_hash,omitempty"`
	// TestsRun counts the rows (see Test) that ran: those reaching the
	// mutant's site, fewer when a panic stopped the run early.
	TestsRun int `json:"tests_run"`
	// KilledBy lists the rows that failed, or on a timeout the ones that
	// never finished, and whose failure Options.ConfirmKills reproduced.
	KilledBy []string `json:"killed_by,omitempty"`
	// Verdict is the status the run observed for an ACCEPTED mutant
	// (LIVED, NO_COVERAGE or SUSPECT_EQUIVALENT); Reason is the accept
	// file's reason.
	Verdict Status `json:"verdict,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Partial says the run stopped at the first kill (Options.FirstKill)
	// before every row that reaches the mutant ran: KilledBy is a subset
	// of its killers, so the result is no full row of the kill matrix.
	Partial bool `json:"partial,omitzero"`
	// SuspiciousBy lists the rows whose failure is not trusted: a kill a
	// rerun did not reproduce (mutmut's SUSPICIOUS), or any failure of a
	// row Test.Flaky marks. They are no kills, so a mutant only these
	// rows failed against is LIVED.
	SuspiciousBy []string `json:"suspicious_by,omitempty"`
	DurationMS   int64    `json:"duration_ms"`
	// TimeoutMS is the timeout each of the mutant's test processes ran
	// under, so a TIMEOUT can be audited; zero when nothing ran.
	TimeoutMS int64 `json:"timeout_ms,omitzero"`
	// NotInfected marks a LIVED mutant that was not executed: tests reach
	// its site, but none made its mutant compute another value than the
	// original (Test.Uninfected), so none can kill it. A test with an
	// input that tells the two apart (a boundary value) is missing.
	NotInfected bool `json:"not_infected,omitzero"`
	// Changed says the mutant lies on a line the diff scoping the run
	// adds (Options.InDiff), as opposed to one only its tests reach.
	Changed bool `json:"changed,omitzero"`
}

// Totals summarizes a report. Score is (killed + timeout) / (killed +
// timeout + lived + no_coverage), or zero when nothing is viable; with
// Report.CountSuspect, suspect_equivalent joins the denominator.
// CoveredScore is the same without no_coverage (PIT's test strength): how
// well the tests check the code they reach. Coverage is the fraction of
// viable mutants a test reaches: covered / (covered + no_coverage), or
// zero when nothing is viable. It answers how much the tests reach at
// all; Score and CoveredScore answer how well the reached ones are
// checked (issue #34). With a sample (run -sample), the mutants it did
// not keep are Skipped and stay out of every score; Sampled records the
// fraction of the mutants it could select that it did select.
type Totals struct {
	Mutants int `json:"mutants"`
	Killed  int `json:"killed"`
	Lived   int `json:"lived"`
	// NotInfected counts the LIVED mutants no reaching test infected
	// (Result.NotInfected); they are part of Lived.
	NotInfected int `json:"not_infected"`
	Timeout     int `json:"timeout"`
	// RunError counts the mutants whose run died from infrastructure: no
	// test failed, so nothing the run observed says anything about them.
	// They count towards no score and are never copied forward.
	RunError   int `json:"run_error"`
	NoCoverage int `json:"no_coverage"`
	NotViable  int `json:"not_viable"`
	Ignored    int `json:"ignored"`
	Skipped    int `json:"skipped"`
	Equivalent int `json:"equivalent"`
	// SuspectEquivalent counts the survivors whose trace the mutant left
	// unchanged; see SuspectEquivalent.
	SuspectEquivalent int `json:"suspect_equivalent"`
	// Accepted counts the survivors the accept file keeps out of the score.
	Accepted int `json:"accepted"`
	// Suspicious counts the mutants with at least one unconfirmed kill
	// (Result.SuspiciousBy). It overlaps the statuses above rather than
	// partitioning them, and says how much of the run is flaky.
	Suspicious   int     `json:"suspicious"`
	Score        float64 `json:"score"`
	CoveredScore float64 `json:"covered_score"`
	// Coverage is the fraction of viable mutants a test reaches: covered /
	// (covered + no_coverage), or zero when nothing is viable.
	Coverage float64 `json:"coverage"`
	// Sampled is the fraction of the mutants the sample could select
	// (run -sample) that it kept: 1 without a sample or when the sample
	// kept everything. The mutants it did not keep are Skipped, so the
	// score is computed over the sample.
	Sampled float64 `json:"sampled"`
	// Classes breaks the score down by mutant class (mutator.ClassErrPath,
	// ClassConcurrency, ClassDefault), so the score of error-handling code
	// can be read next to the overall one.
	Classes map[string]ClassTotals `json:"classes,omitempty"`
	// Diff is the score of a run a diff scoped (a result is Skipped or
	// Changed); nil otherwise.
	Diff *DiffTotals `json:"diff,omitempty"`
	// Critical scores the critical mutants on their own, a
	// SUSPECT_EQUIVALENT among them always counted as a survivor; nil
	// when the run has none.
	Critical *ClassTotals `json:"critical,omitempty"`
}

// DiffTotals scores a run scoped to a diff twice: over the mutants on its
// changed lines, and over every commit-relevant mutant the run kept
// (Options.DiffExpand), which the two report apart since they correlate
// only weakly (Ma et al., ICSME 2020).
type DiffTotals struct {
	ChangedLines   ClassTotals `json:"changed_lines"`
	CommitRelevant ClassTotals `json:"commit_relevant"`
}

// ClassTotals is the score of a group of mutants, counted as in Totals:
// Killed includes timeouts, Survived the mutants the score counts as
// survivors (Report.Survived).
type ClassTotals struct {
	Mutants  int     `json:"mutants"`
	Killed   int     `json:"killed"`
	Survived int     `json:"survived"`
	Score    float64 `json:"score"`
}

// Report is the JSON written by Run.
type Report struct {
	// Pkg is the import path of the mutated package, taken from its
	// mutants; empty when there were none.
	Pkg        string `json:"pkg"`
	BaselineMS int64  `json:"baseline_ms"`
	// TimeoutMS is the longest a mutant's test process may run:
	// Options.Timeout, or the cap of the derived per-mutant timeouts.
	TimeoutMS int64 `json:"timeout_ms"`
	// CountSuspect says SUSPECT_EQUIVALENT mutants count as survivors:
	// in the score, the weak spots and the exported reports.
	CountSuspect bool     `json:"count_suspect,omitzero"`
	Tests        []Test   `json:"tests"`
	Results      []Result `json:"results"`
	Totals       Totals   `json:"totals"`
	// Regressions compares the run with Options.Previous; nil without
	// one, so a missing comparison is never read as "nothing regressed".
	Regressions *Regressions `json:"regressions,omitempty"`
	// StaleAccepts lists the accept file's entries that no longer apply.
	StaleAccepts []StaleAccept `json:"stale_accepts,omitempty"`
	// OverBudget counts the mutants Options.TimeBudget left Skipped.
	OverBudget int `json:"over_budget,omitzero"`
	// Warnings says what makes the run see less than it seems to (a test
	// starting a subprocess, a changed test file left out of the run).
	Warnings []string `json:"warnings,omitempty"`
	// CriticalSurvivors lists the critical mutants that survived (LIVED,
	// NO_COVERAGE, SUSPECT_EQUIVALENT) and are not accepted; any fails
	// the run after the report is written.
	CriticalSurvivors []string `json:"critical_survivors,omitempty"`
}

// Accept is an entry of an accept file (`mutrim accept`, committed with
// the code): a surviving mutant to keep out of the score, by its stable
// ID, and why (it is equivalent, the behavior is intended, ...).
type Accept struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// StaleAccept is an Accept that no longer applies: the mutant is now
// killed (Why "killed"), it no longer compiles ("not_viable"), a filter,
// directive or static rule already excludes it ("excluded"), or no mutant
// has its ID any more ("missing", the code changed).
type StaleAccept struct {
	Accept
	Why string `json:"why"`
}

// accept applies the accept file to the run's results: an accepted
// survivor becomes ACCEPTED with its verdict kept, and an accepted mutant
// that is no survivor is a StaleAccept. A previous ACCEPTED result was
// turned back into its verdict before (unaccept), so an entry removed from
// the file scores the mutant again.
func (r *Report) accept(accepted []Accept, mutants []mutator.Mutant) {
	known := map[string]bool{}
	for _, m := range mutants {
		known[m.ID] = true
	}
	byID := map[string]int{}
	for i := range r.Results {
		byID[r.Results[i].MutantID] = i
	}
	for _, a := range accepted {
		i, ran := byID[a.ID]
		switch {
		case !known[a.ID]:
			r.StaleAccepts = append(r.StaleAccepts, StaleAccept{a, "missing"})
		case !ran:
			// Another shard's mutant.
		default:
			res := &r.Results[i]
			switch res.Status {
			case Lived, NoCoverage, SuspectEquivalent:
				res.Verdict, res.Status, res.Reason = res.Status, Accepted, a.Reason
			case Killed, Timeout:
				r.StaleAccepts = append(r.StaleAccepts, StaleAccept{a, "killed"})
			case NotViable:
				r.StaleAccepts = append(r.StaleAccepts, StaleAccept{a, "not_viable"})
			case Ignored, Equivalent:
				r.StaleAccepts = append(r.StaleAccepts, StaleAccept{a, "excluded"})
			}
		}
	}
}

// unaccept turns an ACCEPTED result back into the verdict it was
// observed with, which is what a later run reuses or re-accepts.
func unaccept(res Result) Result {
	if res.Status == Accepted {
		res.Status, res.Verdict, res.Reason = res.Verdict, "", ""
	}
	return res
}

// Regressions lists the mutants a previous run killed that this run no
// longer does although their function is unchanged: the tests lost
// detection power, typically because a test was deleted or weakened
// (mutator's --include-test-changes). It checks a minimized suite.
type Regressions struct {
	// Compared counts the mutants the previous run killed whose function
	// is unchanged (both results carry the same FuncHash) and that this
	// run scored.
	Compared int          `json:"compared"`
	Mutants  []Regression `json:"mutants"`
}

// Regression is one mutant that lost its kill.
type Regression struct {
	MutantID string `json:"mutant_id"`
	// Was is the previous status (KILLED or TIMEOUT), Now this run's.
	Was Status `json:"was"`
	Now Status `json:"now"`
	// KilledBy are the previous killers, Missing those of them that are
	// no row of this run any more (deleted or renamed).
	KilledBy []string `json:"killed_by"`
	Missing  []string `json:"missing,omitempty"`
}

// CompareKills returns the Regressions of cur against prev: every mutant
// prev killed (KILLED or TIMEOUT) that cur scores as a survivor
// (Report.Survived, NO_COVERAGE included) while both results carry the
// same non-empty FuncHash. A changed function, or a mutant cur did not
// score (SKIPPED, RUN_ERROR, ...), is no comparison.
func CompareKills(prev, cur *Report) *Regressions {
	was := map[string]Result{}
	for _, r := range prev.Results {
		if r.Status == Killed || r.Status == Timeout {
			was[r.MutantID] = r
		}
	}
	rows := map[string]bool{}
	for _, t := range cur.Tests {
		rows[t.Name] = true
	}
	out := &Regressions{Mutants: []Regression{}}
	for _, r := range cur.Results {
		p, ok := was[r.MutantID]
		if !ok || r.FuncHash == "" || p.FuncHash != r.FuncHash || p.DepsHash != r.DepsHash {
			continue
		}
		survived := cur.Survived(r.Status) || r.Status == SuspectEquivalent
		if !survived && r.Status != Killed && r.Status != Timeout {
			continue // not scored this time
		}
		out.Compared++
		if !survived {
			continue
		}
		reg := Regression{MutantID: r.MutantID, Was: p.Status, Now: r.Status, KilledBy: p.KilledBy}
		for _, k := range p.KilledBy {
			if !rows[k] {
				reg.Missing = append(reg.Missing, k)
			}
		}
		out.Mutants = append(out.Mutants, reg)
	}
	return out
}

// ReadReport loads a report written by an earlier run.
func ReadReport(path string) (*Report, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("runner: parse %s: %w", path, err)
	}
	return &r, nil
}

// Merge joins the results of several reports (the packages of one `mutrim
// test` run) into one report with their combined totals, which a Threshold
// can check. Tests are left out: the rows of different packages are only
// joined by minimize. SUSPECT_EQUIVALENT counts as a survivor when it does
// in any of the reports.
func Merge(reports ...*Report) *Report {
	m := &Report{Tests: []Test{}, Results: []Result{}}
	for _, r := range reports {
		m.CountSuspect = m.CountSuspect || r.CountSuspect
		m.Results = append(m.Results, r.Results...)
		m.StaleAccepts = append(m.StaleAccepts, r.StaleAccepts...)
		m.Warnings = append(m.Warnings, r.Warnings...)
		if r.Regressions != nil {
			if m.Regressions == nil {
				m.Regressions = &Regressions{Mutants: []Regression{}}
			}
			m.Regressions.Compared += r.Regressions.Compared
			m.Regressions.Mutants = append(m.Regressions.Mutants, r.Regressions.Mutants...)
		}
	}
	m.total()
	m.Totals.Sampled = 1 // the driver runs no sample
	return m
}

func (r *Report) total() {
	t := Totals{Classes: map[string]ClassTotals{}}
	var diff DiffTotals
	var critical ClassTotals
	r.CriticalSurvivors = nil
	for _, res := range r.Results {
		if res.Critical {
			strict := &Report{CountSuspect: true}
			strict.add(&critical, res.Status)
			if strict.Survived(res.Status) {
				r.CriticalSurvivors = append(r.CriticalSurvivors, res.MutantID)
			}
		}
		t.Mutants++
		class := cmp.Or(res.Class, mutator.ClassDefault)
		c := t.Classes[class]
		r.add(&c, res.Status)
		t.Classes[class] = c
		if res.Status != Skipped {
			r.add(&diff.CommitRelevant, res.Status)
		}
		if res.Changed {
			r.add(&diff.ChangedLines, res.Status)
		}
		if len(res.SuspiciousBy) > 0 {
			t.Suspicious++
		}
		switch res.Status {
		case Killed:
			t.Killed++
		case Lived:
			t.Lived++
			if res.NotInfected {
				t.NotInfected++
			}
		case Timeout:
			t.Timeout++
		case RunError:
			t.RunError++
		case NoCoverage:
			t.NoCoverage++
		case NotViable:
			t.NotViable++
		case Ignored:
			t.Ignored++
		case Skipped:
			t.Skipped++
		case Equivalent:
			t.Equivalent++
		case SuspectEquivalent:
			t.SuspectEquivalent++
		case Accepted:
			t.Accepted++
		}
	}
	if t.Skipped > 0 || diff.ChangedLines.Mutants > 0 {
		t.Diff = &diff
	}
	if critical.Mutants > 0 {
		t.Critical = &critical
	}
	killed, covered := r.scored(t)
	if viable := covered + t.NoCoverage; viable > 0 {
		t.Score = float64(killed) / float64(viable)
		t.Coverage = float64(covered) / float64(viable)
	}
	if covered > 0 {
		t.CoveredScore = float64(killed) / float64(covered)
	}
	r.Totals = t
}

// add counts a mutant with status s into c.
func (r *Report) add(c *ClassTotals, s Status) {
	c.Mutants++
	switch {
	case s == Killed || s == Timeout:
		c.Killed++
	case r.Survived(s):
		c.Survived++
	}
	if c.Killed+c.Survived > 0 {
		c.Score = float64(c.Killed) / float64(c.Killed+c.Survived)
	}
}

// scored returns the killed mutants of t and the covered ones the score
// counts: killed and survivors other than NO_COVERAGE.
func (r *Report) scored(t Totals) (killed, covered int) {
	killed = t.Killed + t.Timeout
	covered = killed + t.Lived
	if r.CountSuspect {
		covered += t.SuspectEquivalent
	}
	return killed, covered
}

// Threshold is the minimum Score and CoveredScore of a passing run; a zero
// bound is off.
type Threshold struct {
	Score, Covered float64
}

// Check returns an error naming each score of r below its bound, and the
// critical survivors, which fail a run whatever its bounds. A score with
// nothing to count (an empty shard, a run whose every mutant was skipped)
// passes.
func (th Threshold) Check(r *Report) error {
	killed, covered := r.scored(r.Totals)
	var errs []error
	if n := len(r.CriticalSurvivors); n > 0 {
		errs = append(errs, fmt.Errorf("%d critical mutants survive (kill them, or accept them with a reason): %s", n, strings.Join(r.CriticalSurvivors, ", ")))
	}
	if viable := covered + r.Totals.NoCoverage; th.Score > 0 && viable > 0 && r.Totals.Score < th.Score {
		errs = append(errs, fmt.Errorf("score %.4f (%d of %d killed) is below the threshold %g", r.Totals.Score, killed, viable, th.Score))
	}
	if th.Covered > 0 && covered > 0 && r.Totals.CoveredScore < th.Covered {
		errs = append(errs, fmt.Errorf("covered score %.4f (%d of %d covered killed) is below the threshold %g", r.Totals.CoveredScore, killed, covered, th.Covered))
	}
	return errors.Join(errs...)
}

// Survived reports whether a mutant with status s counts as a survivor
// in r: LIVED and NO_COVERAGE, and SUSPECT_EQUIVALENT when CountSuspect.
func (r *Report) Survived(s Status) bool {
	return s == Lived || s == NoCoverage || (s == SuspectEquivalent && r.CountSuspect)
}

// Spot is a function with surviving mutants: either no test reaches them
// or the tests that do cannot tell the difference.
type Spot struct {
	Func string `json:"func"`
	File string `json:"file"`
	// Line is the first mutated line of the function.
	Line       int `json:"line"`
	Killed     int `json:"killed"`
	Lived      int `json:"lived"`
	NoCoverage int `json:"no_coverage"`
}

// WeakSpots lists the functions of mutants that have a surviving mutant
// in reports, most survivors first. Mutants absent from every report are
// ignored, so shard reports can be passed together.
//
// A SUSPECT_EQUIVALENT mutant is a survivor only in a report that
// counts it (Report.CountSuspect).
//
// A RUN_ERROR mutant is no survivor — the run died from infrastructure,
// so nothing was observed about the mutant — and counts towards nothing:
// the function it is in is a weak spot only through its other mutants.
func WeakSpots(mutants []mutator.Mutant, reports ...*Report) []Spot {
	status := map[string]Status{}
	for _, r := range reports {
		for _, res := range r.Results {
			status[res.MutantID] = res.Status
			if res.Status == SuspectEquivalent && r.Survived(res.Status) {
				status[res.MutantID] = Lived
			}
		}
	}
	spots := map[string]*Spot{} // keyed by package and function, since reports may span packages
	for _, m := range mutants {
		key := m.Pkg + "." + m.Func
		s, ok := spots[key]
		if !ok {
			s = &Spot{Func: m.Func, File: m.File, Line: m.Line}
			spots[key] = s
		}
		s.Line = min(s.Line, m.Line)
		switch status[m.ID] {
		case Killed, Timeout:
			s.Killed++
		case Lived:
			s.Lived++
		case NoCoverage:
			s.NoCoverage++
		}
	}
	out := []Spot{}
	for _, s := range spots {
		if s.Lived+s.NoCoverage > 0 {
			out = append(out, *s)
		}
	}
	SortSpots(out)
	return out
}

// Removable is code a test runs but whose removal no test notices: a
// statement-deletion mutant (a call removed, a store dropped, a branch
// emptied, a panic, defer or send removed) that is LIVED or
// SUSPECT_EQUIVALENT. Either an assertion is missing or the code is not
// needed; mutrim cannot tell which (mutator's "possibly unneeded code").
type Removable struct {
	MutantID    string `json:"mutant_id"`
	Func        string `json:"func"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Description string `json:"description"`
	Status      Status `json:"status"`
}

// Removables lists the Removable code of reports, by file and line.
// NO_COVERAGE is not removable code: no test runs it at all.
func Removables(mutants []mutator.Mutant, reports ...*Report) []Removable {
	status := map[string]Status{}
	for _, r := range reports {
		for _, res := range r.Results {
			status[res.MutantID] = res.Status
		}
	}
	out := []Removable{}
	for _, m := range mutants {
		s := status[m.ID]
		if (s != Lived && s != SuspectEquivalent) || !deletes(m.Description) {
			continue
		}
		out = append(out, Removable{MutantID: m.ID, Func: m.Func, File: m.File, Line: m.Line, Description: m.Description, Status: s})
	}
	slices.SortFunc(out, func(a, b Removable) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.MutantID, b.MutantID))
	})
	return out
}

// deletes reports whether a mutant's rewrite deletes code rather than
// changing it.
func deletes(description string) bool {
	return strings.HasSuffix(description, "-> removed") || strings.HasSuffix(description, "-> dropped") || strings.HasSuffix(description, "-> empty")
}

// SortSpots orders weak spots most survivors first.
func SortSpots(spots []Spot) {
	slices.SortFunc(spots, func(a, b Spot) int {
		// Same-named functions of two packages are told apart by file.
		return cmp.Or(cmp.Compare(b.Lived+b.NoCoverage, a.Lived+a.NoCoverage), cmp.Compare(a.Func, b.Func), cmp.Compare(a.File, b.File))
	})
}

// Gap is a function with blocks no test reaches: code that no test
// executes at all, which site coverage cannot see when it holds no
// mutant site.
type Gap struct {
	Func string `json:"func"`
	File string `json:"file"`
	// Line is the first line of the first unreached block.
	Line int `json:"line"`
	// Blocks counts the function's blocks, Unreached those no test reaches.
	Blocks    int `json:"blocks"`
	Unreached int `json:"unreached"`
}

// Uncovered lists the functions with a block no test of reports reaches,
// most unreached blocks first. Only the blocks of the reports' packages
// count, so blocks.json may list more packages than were run. A flaky
// test's trace still counts: it did execute the code.
func Uncovered(blocks []mutator.Block, reports ...*Report) []Gap {
	reached, pkgs := map[string]bool{}, map[string]bool{}
	for _, r := range reports {
		pkgs[r.Pkg] = true
		for _, t := range r.Tests {
			for _, id := range t.Blocks {
				reached[id] = true
			}
		}
	}
	funcs := map[string]*Gap{} // keyed by package and function, like WeakSpots
	for _, b := range blocks {
		if !pkgs[b.Pkg] {
			continue
		}
		key := b.Pkg + "." + b.Func
		u, ok := funcs[key]
		if !ok {
			u = &Gap{Func: b.Func, File: b.File}
			funcs[key] = u
		}
		u.Blocks++
		if !reached[b.ID] {
			if u.Unreached == 0 || b.Line < u.Line {
				u.Line = b.Line
			}
			u.Unreached++
		}
	}
	out := []Gap{}
	for _, u := range funcs {
		if u.Unreached > 0 {
			out = append(out, *u)
		}
	}
	slices.SortFunc(out, func(a, b Gap) int {
		return cmp.Or(cmp.Compare(b.Unreached, a.Unreached), cmp.Compare(a.Func, b.Func), cmp.Compare(a.File, b.File))
	})
	return out
}
