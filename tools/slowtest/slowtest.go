// Package slowtest parses go test -json streams, diagnoses failures, and enforces single-test duration budgets.
package slowtest

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultBudget is the maximum wall-clock duration allowed for a single top-level Test* outside the allowlist.
	DefaultBudget = 15 * time.Second
	// AllowlistPath is the repository-relative path to the slow-test exception allowlist.
	AllowlistPath = "scripts/slow-test-allowlist.txt"
	// MaxFailureOutputBytes caps promoted failure diagnostics so large panics never flood terminal logs.
	MaxFailureOutputBytes = 64 * 1024

	maxPackageOutputBytes = 32 * 1024
	truncationMarker      = "\n... [truncated]"
	modulePath            = "github.com/lonegunmanb/r42"
)

// Timing records the elapsed duration of one top-level test function.
type Timing struct {
	Package string
	Test    string
	Elapsed time.Duration
}

// JSONSummary aggregates timings, skipped tests, and failure output from a go test -json stream.
type JSONSummary struct {
	Timings        []Timing
	SkippedTests   []string
	FailedPackages []string
	FailureOutput  string
}

// AllowlistEntry represents one justified exception in scripts/slow-test-allowlist.txt.
type AllowlistEntry struct {
	Package string
	Test    string
	Reason  string
}

// Report ranks test timings from slowest to fastest and lists budget violations.
type Report struct {
	Top        []Timing
	Violations []Timing
}

type testEvent struct {
	Action     string  `json:"Action"`
	Package    string  `json:"Package"`
	Test       string  `json:"Test"`
	Elapsed    float64 `json:"Elapsed"`
	Output     string  `json:"Output"`
	ImportPath string  `json:"ImportPath"`
}

type failureBuffer struct {
	data      []byte
	truncated bool
}

type parseState struct {
	summary       JSONSummary
	pkgOutput     map[string][]byte
	pkgConsumed   map[string]int
	rawOutput     []byte
	failures      failureBuffer
	failedSeen    map[string]bool
	packageResult bool
	hasFailure    bool
}

// ParseJSON decodes a go test -json output stream into a JSONSummary.
func ParseJSON(r io.Reader) (JSONSummary, error) {
	state := newParseState()
	err := readLines(r, func(line string, lineNo int) error {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return nil
		}
		if !strings.HasPrefix(trimmed, "{") {
			state.addRaw(line)
			return nil
		}
		var event testEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return fmt.Errorf("invalid go test JSON on line %d: %w", lineNo, err)
		}
		state.apply(event)
		return nil
	})
	if err != nil {
		return JSONSummary{}, err
	}
	state.finish()
	state.summary.FailureOutput = string(state.failures.data)
	return state.summary, nil
}

// ParseAllowlist parses `<pkg> <TestName> # <reason>` lines from r.
func ParseAllowlist(r io.Reader) (map[string]AllowlistEntry, error) {
	entries := make(map[string]AllowlistEntry)
	err := readLines(r, func(line string, lineNo int) error {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			return nil
		}
		before, after, ok := strings.Cut(trimmed, "#")
		if !ok {
			return fmt.Errorf("allowlist line %d: missing '# <reason>'", lineNo)
		}
		reason := strings.TrimSpace(after)
		if reason == "" {
			return fmt.Errorf("allowlist line %d: empty reason after '#'", lineNo)
		}
		fields := strings.Fields(before)
		if len(fields) != 2 {
			return fmt.Errorf("allowlist line %d: expected '<pkg> <test> # <reason>', got %d fields", lineNo, len(fields))
		}
		key := fields[0] + " " + fields[1]
		if _, exists := entries[key]; exists {
			return fmt.Errorf("allowlist line %d: duplicate entry %q", lineNo, key)
		}
		entries[key] = AllowlistEntry{Package: fields[0], Test: fields[1], Reason: reason}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// ResolveBudget parses an optional duration override string ("0" disables budget enforcement).
func ResolveBudget(envVal string, defaultBudget time.Duration) (time.Duration, error) {
	if envVal == "" {
		return defaultBudget, nil
	}
	if envVal == "0" {
		return 0, nil
	}
	budget, err := time.ParseDuration(envVal)
	if err != nil {
		return 0, fmt.Errorf("invalid slow test budget %q: %w", envVal, err)
	}
	if budget < 0 {
		return 0, fmt.Errorf("slow test budget must not be negative: %s", envVal)
	}
	return budget, nil
}

// Evaluate sorts timings descending and collects non-allowlisted tests exceeding budget.
func Evaluate(timings []Timing, budget time.Duration, allowlist map[string]AllowlistEntry) Report {
	ranked := slices.Clone(timings)
	slices.SortFunc(ranked, compareTimings)
	report := Report{Top: ranked}
	if budget <= 0 {
		return report
	}
	for _, timing := range ranked {
		if timing.Elapsed > budget && !isAllowlisted(timing, allowlist) {
			report.Violations = append(report.Violations, timing)
		}
	}
	return report
}

// FormatTop formats up to the n slowest tests for console summary output.
func (r Report) FormatTop(n int) string {
	if n <= 0 || len(r.Top) == 0 {
		return ""
	}
	limit := min(n, len(r.Top))
	lines := make([]string, 0, limit+1)
	lines = append(lines, fmt.Sprintf("Top %d slowest tests:", limit))
	for _, timing := range r.Top[:limit] {
		lines = append(lines, fmt.Sprintf("  %-10s %s %s", timing.Elapsed, timing.Package, timing.Test))
	}
	return strings.Join(lines, "\n")
}

// Error formats budget violations into an actionable failure message.
func (r Report) Error() string {
	if len(r.Violations) == 0 {
		return ""
	}
	lines := make([]string, 0, len(r.Violations)+1)
	lines = append(lines, fmt.Sprintf("slowtest: %d test(s) exceeded the per-test budget:", len(r.Violations)))
	for _, timing := range r.Violations {
		lines = append(lines, fmt.Sprintf("  %s %s (%s)", timing.Package, timing.Test, timing.Elapsed))
	}
	return strings.Join(lines, "\n")
}

func newParseState() *parseState {
	return &parseState{
		pkgOutput:   make(map[string][]byte),
		pkgConsumed: make(map[string]int),
		failedSeen:  make(map[string]bool),
	}
}

func (s *parseState) apply(event testEvent) {
	switch event.Action {
	case "output", "build-output":
		s.bufferOutput(event)
	case "fail", "build-fail":
		if event.Test == "" || event.Action == "build-fail" {
			s.packageResult = true
		}
		s.promoteFailure(eventKey(event))
	case "pass":
		if event.Test == "" {
			s.packageResult = true
		}
		s.recordPass(event)
	case "skip":
		if event.Test != "" {
			s.summary.SkippedTests = append(s.summary.SkippedTests, strings.TrimSpace(event.Package+" "+event.Test))
		}
	}
}

func (s *parseState) bufferOutput(event testEvent) {
	key := eventKey(event)
	if key == "" || event.Output == "" {
		return
	}
	remaining := maxPackageOutputBytes - s.pkgConsumed[key]
	if remaining <= 0 {
		return
	}
	s.pkgOutput[key] = appendCapped(s.pkgOutput[key], event.Output, remaining)
}

func (s *parseState) addRaw(line string) {
	if s.hasFailure {
		s.failures.append([]byte(line))
		return
	}
	s.rawOutput = appendCapped(s.rawOutput, line, MaxFailureOutputBytes+1)
}

func (s *parseState) promoteFailure(key string) {
	s.hasFailure = true
	s.flushRaw()
	if key == "" {
		return
	}
	if buffered := s.pkgOutput[key]; len(buffered) > 0 {
		s.failures.append(buffered)
		s.pkgConsumed[key] += len(buffered)
		delete(s.pkgOutput, key)
	}
	if !s.failedSeen[key] {
		s.failedSeen[key] = true
		s.summary.FailedPackages = append(s.summary.FailedPackages, key)
	}
}

func (s *parseState) flushRaw() {
	if len(s.rawOutput) == 0 {
		return
	}
	s.failures.append(s.rawOutput)
	s.rawOutput = nil
}

func (s *parseState) finish() {
	if !s.packageResult && !s.hasFailure {
		s.flushRaw()
	}
}

func (s *parseState) recordPass(event testEvent) {
	if event.Test == "" || strings.Contains(event.Test, "/") {
		return
	}
	elapsed := time.Duration(math.Round(event.Elapsed * float64(time.Second)))
	s.summary.Timings = append(s.summary.Timings, Timing{
		Package: event.Package,
		Test:    event.Test,
		Elapsed: elapsed,
	})
}

func eventKey(event testEvent) string {
	if (event.Action == "build-output" || event.Action == "build-fail") && event.ImportPath != "" {
		return event.ImportPath
	}
	if event.Package != "" {
		return event.Package
	}
	return event.ImportPath
}

func appendCapped(buffer []byte, chunk string, limit int) []byte {
	if len(buffer) >= limit {
		return buffer
	}
	remaining := limit - len(buffer)
	if len(chunk) <= remaining {
		return append(buffer, chunk...)
	}
	return append(buffer, chunk[:remaining]...)
}

func (b *failureBuffer) append(chunk []byte) {
	if b.truncated || len(chunk) == 0 {
		return
	}
	if len(b.data)+len(chunk) <= MaxFailureOutputBytes {
		b.data = append(b.data, chunk...)
		return
	}
	limit := MaxFailureOutputBytes - len(truncationMarker)
	if len(b.data) > limit {
		b.data = b.data[:limit]
	}
	if remaining := limit - len(b.data); remaining > 0 {
		b.data = append(b.data, chunk[:min(remaining, len(chunk))]...)
	}
	b.data = append(b.data, truncationMarker...)
	b.truncated = true
}

func compareTimings(left, right Timing) int {
	if order := cmp.Compare(right.Elapsed, left.Elapsed); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Package, right.Package); order != 0 {
		return order
	}
	return cmp.Compare(left.Test, right.Test)
}

func normalizePackage(pkg string) string {
	normalized := strings.TrimPrefix(strings.ReplaceAll(pkg, "\\", "/"), "./")
	if normalized == modulePath {
		return "."
	}
	return strings.TrimPrefix(normalized, modulePath+"/")
}

func isAllowlisted(timing Timing, allowlist map[string]AllowlistEntry) bool {
	for _, entry := range allowlist {
		if entry.Test == timing.Test && normalizePackage(entry.Package) == normalizePackage(timing.Package) {
			return true
		}
	}
	return false
}

func readLines(r io.Reader, visit func(line string, lineNo int) error) error {
	reader := bufio.NewReader(r)
	for lineNo := 1; ; lineNo++ {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			if err := visit(line, lineNo); err != nil {
				return err
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		return fmt.Errorf("read line %d: %w", lineNo, readErr)
	}
}
