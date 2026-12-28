package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/tools/go/packages"

	"github.com/illumination-k/mutrim/mutator"
	"github.com/illumination-k/mutrim/propose"
)

// proposeOutput is the JSON of `mutrim propose -cmd`.
type proposeOutput struct {
	// Functions is the number of functions asked about, Kept the number of
	// proposals added to the file, and Entries what it holds now.
	Functions int `json:"functions"`
	Kept      int `json:"kept"`
	Entries   int `json:"entries"`
	// Rejected are the proposals no run could use, by reason.
	Rejected []propose.Rejection `json:"rejected"`
	// Stale are the entries taken out of the file.
	Stale []propose.Rejection `json:"stale"`
	// Failed are the functions whose command failed or answered no JSON.
	Failed []proposeFailure `json:"failed"`
}

type proposeFailure struct {
	File  string `json:"file"`
	Func  string `json:"func"`
	Error string `json:"error"`
}

// proposer is one `mutrim propose -cmd` run. mu guards everything below
// it: only the commands run in parallel.
type proposer struct {
	command string
	rounds  int
	timeout time.Duration
	path    string
	log     io.Writer

	mu     sync.Mutex
	pkgs   []*propose.Package
	others []mutator.Extra // entries of files no loaded package has
	out    proposeOutput
}

// runPropose is `mutrim propose`: it has a command, a language model's,
// propose mutants per function and keeps the usable ones in the file
// gen -extra reads. mutrim itself calls no model.
func runPropose(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("propose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	command := fs.String("cmd", "", `shell command that answers a prompt, given on stdin, on stdout: "claude -p --tools ''"; without it the prompts are printed as JSON and nothing is run or written`)
	out := fs.String("o", "mutrim.extra.json", "file of proposals to add to (created if missing), for gen -extra and test -extra; commit it with the code")
	n := fs.Int("n", 3, "proposals to have per function, at most one per statement: a function that has them is not asked about again; 0 only takes the stale entries out of the file")
	rounds := fs.Int("rounds", 2, "times to ask about a function, each after the first with the reasons its last proposals were rejected")
	parallel := fs.Int("p", 4, "commands run at once")
	timeout := fs.Duration("timeout", 5*time.Minute, "time limit of one command")
	match := fs.String("match", "", "ask only about the functions whose name matches this regexp, as gen -match")
	files := fs.String("files", "", "ask only about the files matching one of these comma-separated globs, as gen -files")
	excludeFiles := fs.String("exclude-files", "", "leave out the files matching one of these comma-separated regexps, as gen -exclude-files")
	inDiff := fs.String("in-diff", "", "git ref; ask only about the functions `git diff --merge-base <ref>` adds lines to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *n < 0 || *rounds < 1 || *parallel < 1 || *timeout <= 0 {
		return errors.New("propose: -n must not be negative, and -rounds, -p and -timeout must be positive")
	}
	filter, err := mutator.FilterSpec{Match: *match, Files: *files, ExcludeFiles: *excludeFiles}.Compile()
	if err != nil {
		return err
	}
	var touches func(file string, line, endLine int) bool
	if *inDiff != "" {
		diff, derr := gitDiff(ctx, *inDiff)
		if derr != nil {
			return derr
		}
		touches = diff.Touches
	}
	existing, err := readProposals(*out)
	if err != nil {
		return err
	}
	pkgs, err := mutator.Load(".", patterns(fs)...)
	if err != nil {
		return err
	}

	for _, pkg := range pkgs {
		if pkg.Module == nil || pkg.Module.Dir != pkgs[0].Module.Dir {
			return fmt.Errorf("propose: %s and %s are not in one module; run it per module, each with its own -o", pkgs[0].PkgPath, pkg.PkgPath)
		}
	}

	p := &proposer{command: *command, rounds: *rounds, timeout: *timeout, path: *out, log: &syncWriter{w: stderr}}
	p.out = proposeOutput{Rejected: []propose.Rejection{}, Stale: []propose.Rejection{}, Failed: []proposeFailure{}}
	type job struct {
		pkg *propose.Package
		req *propose.Request
	}
	var jobs []job
	reqs := []*propose.Request{}
	p.others = existing
	for _, pkg := range pkgs {
		var mine []mutator.Extra
		mine, p.others = ownExtras(pkg, p.others)
		pp, stale := propose.New(pkg, mutator.Generate(pkg, mutator.Options{TypeCheck: true, Filter: filter}), mine)
		p.pkgs = append(p.pkgs, pp)
		p.out.Stale = append(p.out.Stale, stale...)
		rs, rerr := pp.Requests(*n, touches)
		if rerr != nil {
			return rerr
		}
		for _, r := range rs {
			jobs = append(jobs, job{pp, r})
			reqs = append(reqs, r)
		}
	}
	if *command == "" && *n > 0 {
		return writeJSON("", stdout, reqs)
	}

	for _, s := range p.out.Stale {
		_, _ = fmt.Fprintf(p.log, "mutrim: propose: %s: %s: took out %q: %s\n", s.File, s.Func, s.Original, s.Reason)
	}
	p.out.Functions = len(jobs)
	if err := p.save(); err != nil {
		return err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(*parallel)
	for _, j := range jobs {
		g.Go(func() error { return p.ask(gctx, j.pkg, j.req) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := writeJSON("", stdout, p.out); err != nil {
		return err
	}
	if len(p.out.Failed) > 0 {
		return fmt.Errorf("propose: %d of %d functions failed (the rest is in %s; run it again to ask about them): %s", len(p.out.Failed), len(jobs), *out, p.out.Failed[0].Error)
	}
	return nil
}

// ask runs the rounds of one function. A failing command is recorded, not
// returned, so it stops no other function.
func (p *proposer) ask(ctx context.Context, pkg *propose.Package, r *propose.Request) error {
	for range p.rounds {
		answer, err := p.answer(ctx, r.Prompt)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var done bool
		if done, err = p.take(pkg, r, answer, err); done || err != nil {
			return err
		}
	}
	return nil
}

// take checks and saves an answer, and reports whether to stop asking.
func (p *proposer) take(pkg *propose.Package, r *propose.Request, answer string, err error) (done bool, _ error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept, rejected := 0, []propose.Rejection(nil)
	if err == nil {
		kept, rejected, err = pkg.Answer(r, answer)
	}
	if err != nil {
		_, _ = fmt.Fprintf(p.log, "mutrim: propose: %s: %s: %v\n", r.File, r.Func, err)
		p.out.Failed = append(p.out.Failed, proposeFailure{File: r.File, Func: r.Func, Error: err.Error()})
		return true, nil
	}
	_, _ = fmt.Fprintf(p.log, "mutrim: propose: %s: %s: kept %d, rejected %d\n", r.File, r.Func, kept, len(rejected))
	p.out.Kept += kept
	p.out.Rejected = append(p.out.Rejected, rejected...)
	return r.Want == 0 || len(rejected) == 0, p.save()
}

// answer runs the command on a prompt.
func (p *proposer) answer(ctx context.Context, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "sh", "-c", p.command) //nolint:gosec // the command is the user's
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(prompt), &stdout, &stderr
	cmd.WaitDelay = time.Second // a child of the shell may keep the pipes open
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("no answer within %s", p.timeout)
		}
		return "", fmt.Errorf("-cmd: %w: %.500s", err, strings.TrimSpace(stderr.String()+stdout.String()))
	}
	return stdout.String(), nil
}

// save writes every entry, sorted so that a run changes only the lines of
// what it changed. An interrupted run keeps what it has so far.
func (p *proposer) save() error {
	all := slices.Clone(p.others)
	for _, pkg := range p.pkgs {
		all = append(all, pkg.Extras()...)
	}
	slices.SortStableFunc(all, func(a, b mutator.Extra) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Func, b.Func))
	})
	p.out.Entries = len(all)
	if all == nil {
		all = []mutator.Extra{}
	}
	return writeJSON(p.path, nil, all)
}

// ownExtras splits off the entries of pkg's files. Unlike gen -extra it
// takes only the module-relative path for a match: an entry it takes may be
// dropped as stale, which another package's must not be.
func ownExtras(pkg *packages.Package, extras []mutator.Extra) (mine, rest []mutator.Extra) {
	files := map[string]bool{}
	for _, f := range pkg.GoFiles {
		files[mutator.ModulePath(pkg, f)] = true
	}
	for _, e := range extras {
		if files[e.File] {
			mine = append(mine, e)
		} else {
			rest = append(rest, e)
		}
	}
	return mine, rest
}

// readProposals reads the file propose adds to; a missing one is empty.
func readProposals(path string) ([]mutator.Extra, error) {
	extras, err := readExtras(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return extras, err
}
