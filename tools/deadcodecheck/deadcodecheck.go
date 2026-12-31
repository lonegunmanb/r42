// Package deadcodecheck parses deadcode -json output and diffs it bidirectionally against an explicit allowlist.
package deadcodecheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
)

// AllowlistPath is the repository-relative path to the deadcode allowlist.
const AllowlistPath = "scripts/deadcode-allowlist.txt"

// Finding represents one unreachable non-generated, non-marker function reported by deadcode.
type Finding struct {
	Package string
	File    string
	Line    int
	Func    string
}

// AllowlistEntry represents one explicitly justified entry in scripts/deadcode-allowlist.txt.
type AllowlistEntry struct {
	File   string
	Func   string
	Reason string
}

// Report contains unlisted dead functions and stale allowlist keys.
type Report struct {
	Unlisted []Finding
	Stale    []string
}

type deadcodePackage struct {
	Name  string             `json:"Name"`
	Path  string             `json:"Path"`
	Funcs []deadcodeFunction `json:"Funcs"`
}

type deadcodeFunction struct {
	Name      string           `json:"Name"`
	Position  deadcodePosition `json:"Position"`
	Generated bool             `json:"Generated"`
	Marker    bool             `json:"Marker"`
}

type deadcodePosition struct {
	File string `json:"File"`
	Line int    `json:"Line"`
	Col  int    `json:"Col"`
}

// ParseJSON decodes `deadcode -test -json` output and normalizes file paths relative to repoRoot.
func ParseJSON(data []byte, repoRoot string) ([]Finding, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("deadcode produced empty JSON output")
	}
	var packages []deadcodePackage
	if err := json.Unmarshal(trimmed, &packages); err != nil {
		return nil, fmt.Errorf("decode deadcode JSON array: %w", err)
	}
	slashRoot := normalizeSlashPath(repoRoot)
	var findings []Finding
	for _, pkg := range packages {
		pkgName := pkg.Path
		if pkgName == "" {
			pkgName = pkg.Name
		}
		for _, fn := range pkg.Funcs {
			if fn.Generated || fn.Marker {
				continue
			}
			findings = append(findings, Finding{
				Package: pkgName,
				File:    relativizeFile(fn.Position.File, slashRoot),
				Line:    fn.Position.Line,
				Func:    fn.Name,
			})
		}
	}
	return findings, nil
}

// ParseAllowlist parses `<file> <FuncOrMethod> # <reason>` lines from r.
func ParseAllowlist(r io.Reader) (map[string]AllowlistEntry, error) {
	entries := make(map[string]AllowlistEntry)
	scanner := bufio.NewScanner(r)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		trimmed := strings.TrimSpace(scanner.Text())
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		before, after, ok := strings.Cut(trimmed, "#")
		if !ok {
			return nil, fmt.Errorf("deadcode allowlist line %d: missing '# <reason>'", lineNo)
		}
		reason := strings.TrimSpace(after)
		if reason == "" {
			return nil, fmt.Errorf("deadcode allowlist line %d: empty reason after '#'", lineNo)
		}
		fields := strings.Fields(before)
		if len(fields) != 2 {
			return nil, fmt.Errorf("deadcode allowlist line %d: expected '<file> <Func> # <reason>', got %d fields", lineNo, len(fields))
		}
		file := normalizeSlashPath(fields[0])
		key := file + " " + fields[1]
		if _, exists := entries[key]; exists {
			return nil, fmt.Errorf("deadcode allowlist line %d: duplicate entry %q", lineNo, key)
		}
		entries[key] = AllowlistEntry{File: file, Func: fields[1], Reason: reason}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read deadcode allowlist: %w", err)
	}
	return entries, nil
}

// Diff compares observed findings against allowlist entries bidirectionally.
func Diff(findings []Finding, allowlist map[string]AllowlistEntry) Report {
	seen := make(map[string]bool, len(findings))
	var report Report
	for _, f := range findings {
		key := f.File + " " + f.Func
		seen[key] = true
		if _, ok := allowlist[key]; !ok {
			report.Unlisted = append(report.Unlisted, f)
		}
	}
	for key := range allowlist {
		if !seen[key] {
			report.Stale = append(report.Stale, key)
		}
	}
	sort.Slice(report.Unlisted, func(i, j int) bool {
		if report.Unlisted[i].File != report.Unlisted[j].File {
			return report.Unlisted[i].File < report.Unlisted[j].File
		}
		return report.Unlisted[i].Func < report.Unlisted[j].Func
	})
	sort.Strings(report.Stale)
	return report
}

// OK reports whether neither unlisted deadcode nor stale allowlist entries exist.
func (r Report) OK() bool {
	return len(r.Unlisted) == 0 && len(r.Stale) == 0
}

// Error formats unlisted dead functions and stale allowlist entries.
func (r Report) Error() string {
	if r.OK() {
		return ""
	}
	var sections []string
	if len(r.Unlisted) > 0 {
		lines := make([]string, 0, len(r.Unlisted)+1)
		lines = append(lines, "deadcode: unreachable functions found (delete, wire up, or justify in scripts/deadcode-allowlist.txt):")
		for _, f := range r.Unlisted {
			lines = append(lines, fmt.Sprintf("  %s %s (%s:%d)", f.File, f.Func, f.Package, f.Line))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if len(r.Stale) > 0 {
		lines := make([]string, 0, len(r.Stale)+1)
		lines = append(lines, "deadcode: stale entries in scripts/deadcode-allowlist.txt (remove them):")
		for _, key := range r.Stale {
			lines = append(lines, "  "+key)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	return strings.Join(sections, "\n")
}

func normalizeSlashPath(p string) string {
	normalized := strings.ReplaceAll(filepath.Clean(p), "\\", "/")
	normalized = strings.TrimPrefix(normalized, "./")
	return strings.TrimSuffix(normalized, "/")
}

func relativizeFile(rawFile, slashRoot string) string {
	normalized := strings.ReplaceAll(rawFile, "\\", "/")
	normalized = strings.TrimPrefix(normalized, "./")
	if slashRoot == "" || slashRoot == "." {
		return normalized
	}
	lowerFile := strings.ToLower(normalized)
	lowerPrefix := strings.ToLower(slashRoot) + "/"
	if strings.HasPrefix(lowerFile, lowerPrefix) {
		return normalized[len(lowerPrefix):]
	}
	return normalized
}
