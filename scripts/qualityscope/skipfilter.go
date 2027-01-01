package qualityscope

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
)

const (
	maxSkipDiagnosticBytes  = 16 * 1024
	missingSkipDiagnostic   = "<missing skip diagnostic>"
	truncatedSkipDiagnostic = "<truncated skip diagnostic>"
)

type skipEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

const goTestDiagnosticPrefix = `^(?:[A-Za-z]:)?[^\r\n:]+(?:[/\\][^\r\n:]+)*\.go:\d+: `

type skipDiagnosticPattern struct {
	pattern        *regexp.Regexp
	windowsOnly    bool
	nonWindowsOnly bool
}

func (p skipDiagnosticPattern) applies() bool {
	if p.windowsOnly {
		return runtime.GOOS == "windows"
	}
	if p.nonWindowsOnly {
		return runtime.GOOS != "windows"
	}
	return true
}

type skipRule struct {
	diagnostics []skipDiagnosticPattern
}

var permittedSkipRules = map[string]skipRule{
	"github.com/lonegunmanb/r42/internal/cli TestCollectionProtocolToolsRejectArtifactSymlinkOutsideWorkspace": {
		diagnostics: []skipDiagnosticPattern{{
			pattern: regexp.MustCompile(goTestDiagnosticPrefix + `symlinks unavailable: .+$`),
		}},
	},
	"github.com/lonegunmanb/r42/internal/s3/spec TestListSourceFilesSkipsSymlinksAndSpecialFiles": {
		diagnostics: []skipDiagnosticPattern{{
			pattern: regexp.MustCompile(goTestDiagnosticPrefix + `symlinks unavailable: .+$`),
		}},
	},
	"github.com/lonegunmanb/r42/internal/s3/spec TestResolveSourceRejectsRootSymlink": {
		diagnostics: []skipDiagnosticPattern{{
			pattern: regexp.MustCompile(goTestDiagnosticPrefix + `symlinks unavailable on [a-z0-9]+: .+$`),
		}},
	},
	"github.com/lonegunmanb/r42/internal/s3/spec TestResolveSourceRejectsPathOnAnotherWindowsVolume": {
		diagnostics: []skipDiagnosticPattern{
			{
				pattern:        regexp.MustCompile(goTestDiagnosticPrefix + `volume-relative paths are Windows-specific$`),
				nonWindowsOnly: true,
			},
			{
				pattern:     regexp.MustCompile(goTestDiagnosticPrefix + `alternate volume unavailable: .+$`),
				windowsOnly: true,
			},
		},
	},
	"github.com/lonegunmanb/r42/internal/e2e TestJSONLWorkerSubprocessCancellationUsesTerminalAndExitStatus": {
		diagnostics: []skipDiagnosticPattern{{
			pattern:     regexp.MustCompile(goTestDiagnosticPrefix + `os\.Process\.Signal does not support os\.Interrupt on Windows$`),
			windowsOnly: true,
		}},
	},
}

type skipOutput struct {
	text      string
	truncated bool
}

// CollectSkipReasons extracts each skipped test's emitted diagnostic from a go test -json stream.
func CollectSkipReasons(r io.Reader) (map[string]string, error) {
	reasons := make(map[string]string)
	outputs := make(map[string]skipOutput)
	reader := bufio.NewReader(r)
	for lineNo := 1; ; lineNo++ {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "{") {
			var event skipEvent
			if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
				return nil, fmt.Errorf("decode go test JSON line %d: %w", lineNo, err)
			}
			key := strings.TrimSpace(event.Package + " " + event.Test)
			switch event.Action {
			case "output":
				if event.Test != "" && event.Output != "" {
					accumulated := outputs[key]
					accumulated.text, accumulated.truncated = appendSkipOutput(accumulated.text, event.Output)
					outputs[key] = accumulated
				}
			case "skip":
				if event.Test != "" {
					accumulated := outputs[key]
					candidate := cleanSkipReason(accumulated.text)
					if accumulated.truncated {
						candidate = truncatedSkipDiagnostic + "\n" + candidate
					}
					recordSkipReason(reasons, key, candidate)
					delete(outputs, key)
				}
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return reasons, nil
		}
		return nil, fmt.Errorf("read go test JSON line %d: %w", lineNo, readErr)
	}
}

// UnexpectedSkips returns skipped tests lacking a recognized platform or environment reason.
func UnexpectedSkips(skipped []string, reasons map[string]string) []string {
	var unexpected []string
	for _, name := range skipped {
		trimmed := strings.TrimSpace(name)
		if !isApprovedSkip(trimmed, reasons[trimmed]) {
			unexpected = append(unexpected, trimmed)
		}
	}
	return unexpected
}

func recordSkipReason(reasons map[string]string, key, candidate string) {
	if candidate == "" {
		candidate = missingSkipDiagnostic
	}
	if existing, ok := reasons[key]; ok {
		if existing != candidate {
			reasons[key] = existing + "\n" + candidate
		}
		return
	}
	reasons[key] = candidate
}

func isApprovedSkip(name, reason string) bool {
	rule, ok := permittedSkipRules[name]
	if !ok {
		return false
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || strings.ContainsAny(reason, "\r\n") {
		return false
	}
	lowerReason := strings.ToLower(reason)
	if strings.Contains(lowerReason, "pending_impl") || strings.Contains(lowerReason, "not implemented") {
		return false
	}
	for _, allowed := range rule.diagnostics {
		if allowed.applies() && allowed.pattern.MatchString(reason) {
			return true
		}
	}
	return false
}

func appendSkipOutput(existing, chunk string) (string, bool) {
	combined := existing + chunk
	if len(combined) <= maxSkipDiagnosticBytes {
		return combined, false
	}
	return combined[len(combined)-maxSkipDiagnosticBytes:], true
}

func cleanSkipReason(output string) string {
	lines := make([]string, 0, strings.Count(output, "\n"))
	for raw := range strings.SplitSeq(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "--- ") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
