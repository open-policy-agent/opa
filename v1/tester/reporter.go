// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package tester

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/open-policy-agent/opa/cmd/formats"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/cover"
	"github.com/open-policy-agent/opa/v1/topdown"
	"github.com/open-policy-agent/opa/v1/util/channel"
)

// Reporter defines the interface for reporting test results.
type Reporter interface {

	// Report is called with a channel that will contain test results.
	Report(chan *Result) error
}

// PrettyReporter reports test results in a simple human readable format.
type PrettyReporter struct {
	Output                   io.Writer
	Verbose                  bool
	FailureLine              bool
	LocalVars                bool
	BenchmarkResults         bool
	BenchMarkShowAllocations bool
	BenchMarkGoBenchFormat   bool
}

func (r PrettyReporter) println(a ...any) {
	_, _ = fmt.Fprintln(r.Output, a...)
}

// Report prints the test report to the reporter's output.
// Results are streamed as they arrive from the channel: each test line is
// printed immediately, and the FAILURES detail section and summary are
// printed after all results have been received.
func (r PrettyReporter) Report(ch chan *Result) error {
	dirty := false
	var pass, fail, skip, errs int
	var failures []*Result
	var lastFile string

	for tr := range ch {
		// Count results.
		if tr.Skip {
			skip++
		} else if tr.Error != nil {
			errs++
		} else {
			if tr.Fail {
				failures = append(failures, tr)
			}

			if len(tr.SubResults) > 0 {
				for _, sr := range tr.SubResults.Iter {
					if len(sr.SubResults) == 0 {
						// Only count leaf results
						if sr.Fail {
							fail++
						} else {
							pass++
						}
					}
				}
			} else {
				if tr.Pass() {
					pass++
				} else if tr.Fail {
					fail++
				}
			}
		}

		// Stream: print each result immediately.
		if tr.Pass() && r.BenchmarkResults {
			dirty = true
			for _, line := range r.fmtBenchmarks(tr) {
				r.println(line)
			}
		} else if r.Verbose || !tr.Pass() {
			if tr.Location != nil {
				if lastFile != "" && lastFile != tr.Location.File {
					r.println()
				}
				_, _ = fmt.Fprintf(r.Output, "%s:%d:\n", tr.Location.File, tr.Location.Row)
				lastFile = tr.Location.File
			}

			dirty = true
			r.println(tr.string(false))

			w := newIndentingWriter(r.Output)
			if srs := tr.SubResults; len(srs) > 0 {
				for fullName, sr := range srs.Iter {
					if sr.Fail || r.Verbose {
						_, _ = fmt.Fprintf(w, "%s%s\n",
							strings.Repeat("  ", len(fullName)-1),
							sr.String(),
						)
					}
				}
			}

			if len(tr.Output) > 0 {
				r.println()
				_, _ = fmt.Fprintln(newIndentingWriter(r.Output), strings.TrimSpace(string(tr.Output)))
				r.println()
			}
		}
		if tr.Error != nil {
			_, _ = fmt.Fprintf(r.Output, "  %v\n", tr.Error)
			if tdErr, ok := errors.AsType[*topdown.Error](tr.Error); ok && len(tdErr.StackTrace) > 0 {
				r.println("  Traceback:")
				for _, f := range tdErr.StackTrace {
					_, _ = fmt.Fprintf(r.Output, "    %v\n", f)
				}
			}
		}
		if !tr.Pass() && r.BenchmarkResults {
			// Test cases that passed in a failed test were still benchmarked on their own.
			for _, line := range r.fmtCaseBenchmarks(tr) {
				r.println(line)
			}
		}
	}

	// Print failure details after all results have been streamed.
	if fail > 0 && (r.Verbose || r.FailureLine) {
		r.hl()
		r.println("FAILURES")
		r.hl()

		for _, failure := range failures {
			_, _ = fmt.Fprint(r.Output, failure.string(false))
			r.println()

			if len(failure.SubResults) > 0 {
				// Print trace collectively for all sub-results.
				if err := printFailure(r.Output, failure.Trace, r.Verbose, false, r.LocalVars); err != nil {
					return err
				}

				if r.Verbose || r.FailureLine {
					r.println()
				}

				for fullName, sr := range failure.SubResults.Iter {
					w := newIndentingWriter(r.Output)

					if sr.Fail {
						if len(sr.SubResults) == 0 {
							// Print full test-case lineage for every failed leaf sub-result for readability.
							for _, n := range fullName {
								_, _ = fmt.Fprintf(w, "%s: %s\n", n, sr.outcome())
								w = newIndentingWriter(w)
							}

							if err := printFailure(w, sr.Trace, false, r.FailureLine, r.LocalVars); err != nil {
								return err
							}
						}
					}
				}
			} else {
				if err := printFailure(r.Output, failure.Trace, r.Verbose, r.FailureLine, r.LocalVars); err != nil {
					return err
				}
			}

			r.println()
		}
	}

	// Report summary of test.
	if dirty {
		r.hl()
	}

	total := pass + fail + skip + errs

	if pass != 0 {
		r.println("PASS:", fmt.Sprintf("%d/%d", pass, total))
	}

	if fail != 0 {
		r.println("FAIL:", fmt.Sprintf("%d/%d", fail, total))
	}

	if skip != 0 {
		r.println("SKIPPED:", fmt.Sprintf("%d/%d", skip, total))
	}

	if errs != 0 {
		r.println("ERROR:", fmt.Sprintf("%d/%d", errs, total))
	}

	return nil
}

func printFailure(w io.Writer, trace []*topdown.Event, verbose bool, failureLine bool, localVars bool) error {
	if verbose {
		_, _ = fmt.Fprintln(w)
		topdown.PrettyTraceWithOpts(newIndentingWriter(w), trace, topdown.PrettyTraceOptions{
			Locations:     true,
			ExprVariables: localVars,
		})
	}

	if failureLine {
		_, _ = fmt.Fprintln(w)
		for _, e := range slices.Backward(trace) {

			if e.Op == topdown.FailOp && e.Location != nil && e.QueryID != 0 {
				if expr, isExpr := e.Node.(*ast.Expr); isExpr {
					if _, isEvery := expr.Terms.(*ast.Every); isEvery {
						// We're interested in the failing expression inside the every body.
						continue
					}
				}
				_, _ = fmt.Fprintf(newIndentingWriter(w), "%s:%d:\n", e.Location.File, e.Location.Row)
				if err := topdown.PrettyEvent(newIndentingWriter(w, 4), e, topdown.PrettyEventOpts{PrettyVars: localVars}); err != nil {
					return err
				}
				_, _ = fmt.Fprintln(w)
				break
			}
		}
	}

	return nil
}

func (r PrettyReporter) hl() {
	fmt.Fprintln(r.Output, strings.Repeat("-", 80))
}

// fmtBenchmarks returns the lines of fmtCaseBenchmarks, and a line for tr itself if it
// was benchmarked or none of its test cases were.
func (r PrettyReporter) fmtBenchmarks(tr *Result) []string {
	lines := r.fmtCaseBenchmarks(tr)
	if tr.BenchmarkResult != nil || len(lines) == 0 {
		lines = slices.Insert(lines, 0, r.fmtBenchmark(tr))
	}

	return lines
}

// fmtCaseBenchmarks returns a line for each test case of tr that was benchmarked on its
// own, named <test>/<case>, like Go sub-benchmarks.
func (r PrettyReporter) fmtCaseBenchmarks(tr *Result) []string {
	var lines []string
	for caseName, sr := range tr.SubResults.Iter {
		if sr.BenchmarkResult != nil {
			lines = append(lines, r.fmtBenchmarkResult(r.benchmarkName(tr, caseName), sr.BenchmarkResult))
		}
	}

	return lines
}

// benchmarkName returns the name of the benchmark of tr, or of its test case caseName.
func (r PrettyReporter) benchmarkName(tr *Result, caseName []string) string {
	name := fmt.Sprintf("%v.%v", tr.Package, tr.Name)
	if r.BenchMarkGoBenchFormat {
		// The Golang benchmark data format requires the line start with "Benchmark" and then
		// the next letter needs to be capitalized.
		// https://go.googlesource.com/proposal/+/master/design/14313-benchmark-format.md
		//
		// This converts the test case name like data.foo.bar.test_auth to be more
		// like BenchmarkDataFooBarTestAuth.
		var camelCaseName strings.Builder
		for part := range strings.SplitSeq(strings.ReplaceAll(name, "_", "."), ".") {
			camelCaseName.WriteString(strings.Title(part)) //nolint:staticcheck
		}
		name = "Benchmark" + camelCaseName.String()
	}

	if len(caseName) == 0 {
		return name
	}

	var sb strings.Builder
	sb.WriteString(name)
	for _, n := range caseName {
		if r.BenchMarkGoBenchFormat {
			n = goBenchSubName(n)
		}
		sb.WriteString("/")
		sb.WriteString(n)
	}

	return sb.String()
}

// goBenchSubName returns n with spaces replaced by underscores, as the testing package
// does for the names of sub-benchmarks, so that it stays one field of a benchmark line.
func goBenchSubName(n string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return '_'
		}
		return c
	}, n)
}

// fmtBenchmark returns the line reporting the benchmark of tr.
func (r PrettyReporter) fmtBenchmark(tr *Result) string {
	return r.fmtBenchmarkResult(r.benchmarkName(tr, nil), tr.BenchmarkResult)
}

// fmtBenchmarkResult returns the line reporting br under name.
func (r PrettyReporter) fmtBenchmarkResult(name string, br *testing.BenchmarkResult) string {
	if br == nil {
		return ""
	}

	result := fmt.Sprintf("%s\t%s", name, br.String())
	if r.BenchMarkShowAllocations {
		result += "\t" + br.MemString()
	}

	return result
}

// JSONReporter reports test results as array of JSON objects.
type JSONReporter struct {
	Output io.Writer
	Sort   string
}

// Report prints the test report to the reporter's output.
func (r JSONReporter) Report(ch chan *Result) error {
	report := channel.Collect(ch)
	if r.Sort == formats.SortDuration {
		slices.SortFunc(report, byDuration)
	}

	bs, err := json.MarshalIndent(report, "", "  ")
	if err == nil {
		_, err = r.Output.Write(append(bs, '\n'))
	}
	return err
}

// JSONCoverageReporter reports coverage as a JSON structure.
type JSONCoverageReporter struct {
	Cover     *cover.Cover
	Modules   map[string]*ast.Module
	Output    io.Writer
	Threshold float64
	Verbose   bool
}

// Report writes the coverage report as JSON to the reporter's output. The
// report is written even if tests fail or encounter errors, in which case the
// returned error holds the test results as formatted by PrettyReporter.
// Otherwise, if coverage is below the threshold, no report is written and a
// *cover.CoverageThresholdError is returned.
func (r JSONCoverageReporter) Report(ch chan *Result) error {
	// Results are streamed through PrettyReporter, which only keeps failures,
	// rather than collecting every result and its trace.
	var failed bool
	results := make(chan *Result)
	go func() {
		defer close(results)
		for tr := range ch {
			failed = failed || tr.Fail || tr.Error != nil
			results <- tr
		}
	}()

	var summary strings.Builder
	if err := (PrettyReporter{Output: &summary, Verbose: r.Verbose}).Report(results); err != nil {
		return err
	}

	report := r.Cover.Report(r.Modules)

	if !failed && report.Coverage < r.Threshold {
		err := cover.CoverageThresholdError{
			Coverage:  report.Coverage,
			Threshold: r.Threshold,
		}

		if r.Verbose {
			err.Report = &report
		}

		return &err
	}

	encoder := json.NewEncoder(r.Output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}

	if failed {
		return errors.New(strings.TrimSuffix(summary.String(), "\n"))
	}

	return nil
}

type indentingWriter struct {
	w      io.Writer
	indent int
}

func newIndentingWriter(w io.Writer, indent ...int) indentingWriter {
	i := 2
	if len(indent) > 0 {
		i = indent[0]
	}

	if iw, ok := w.(indentingWriter); ok {
		i += iw.indent
		w = iw.w
	}

	return indentingWriter{
		w:      w,
		indent: i,
	}
}

func (w indentingWriter) Write(bs []byte) (int, error) {
	var written int
	// insert indentation at the start of every line.
	indent := true
	for _, b := range bs {
		if indent {
			wrote, err := w.w.Write([]byte(strings.Repeat(" ", w.indent)))
			if err != nil {
				return written, err
			}
			written += wrote
		}
		wrote, err := w.w.Write([]byte{b})
		if err != nil {
			return written, err
		}
		written += wrote
		indent = b == '\n'
	}
	return written, nil
}

func byDuration(a, b *Result) int {
	return cmp.Compare(b.Duration, a.Duration)
}
