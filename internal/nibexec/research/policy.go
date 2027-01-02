package research

import (
	"context"
	"fmt"
	"strings"

	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
)

const (
	PhaseCollection   = "collection"
	PhaseCollectionQC = "collection_qc"
	PhaseResearch     = "research"
	PhaseFinalQC      = "final_qc"
)

// BlockedToolsForPhase returns the built-in tool names that must be removed
// and denied at the host boundary for a research phase.
func BlockedToolsForPhase(phase string) []string {
	switch normalizePhase(phase) {
	case PhaseCollection, PhaseCollectionQC:
		return researchspec.CollectionBlockedBuiltinTools()
	case PhaseResearch, PhaseFinalQC:
		return researchspec.ClosedWorldBuiltinTools()
	default:
		return nil
	}
}

// IsReadOnlyPhase reports whether the phase must run with read-only tooling.
func IsReadOnlyPhase(phase string) bool {
	switch normalizePhase(phase) {
	case PhaseCollectionQC, PhaseFinalQC:
		return true
	default:
		return false
	}
}

func normalizePhase(phase string) string {
	return strings.ToLower(strings.TrimSpace(phase))
}

// WrapClosedWorldOpener decorates an opener so blocked built-in tool calls are
// denied before the session gate hook runs. The check is intentionally applied
// inside Open, after nib/session assembles the final SessionConfig hook chain.
func WrapClosedWorldOpener(inner runtime.Opener, blocked []string) runtime.Opener {
	if inner == nil {
		return nil
	}
	families := blockedToolFamilies(blocked)
	if len(families) == 0 {
		return inner
	}
	return &closedWorldOpener{inner: inner, blocked: families}
}

type closedWorldOpener struct {
	inner   runtime.Opener
	blocked map[string]struct{}
}

func (o *closedWorldOpener) Capabilities(ctx context.Context) (runtime.Capabilities, error) {
	return o.inner.Capabilities(ctx)
}

func (o *closedWorldOpener) Open(ctx context.Context, cfg runtime.SessionConfig) (runtime.Session, error) {
	delegate := cfg.PreToolUseHook
	cfg.PreToolUseHook = func(ctx context.Context, input runtime.PreToolUseInput) (runtime.PreToolUseOutput, error) {
		if o.isBlocked(input.ToolName) {
			return runtime.PreToolUseOutput{
				Allow:      false,
				DenyReason: fmt.Sprintf("tool %q is disabled for this closed-world research phase", input.ToolName),
			}, nil
		}
		if delegate != nil {
			return delegate(ctx, input)
		}
		return runtime.PreToolUseOutput{Allow: true}, nil
	}
	return o.inner.Open(ctx, cfg)
}

func (o *closedWorldOpener) isBlocked(name string) bool {
	for _, family := range toolFamilies(name) {
		if _, denied := o.blocked[family]; denied {
			return true
		}
	}
	return false
}

func normalizeToolName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func compactToolName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var toolFamilyAliases = map[string][]string{
	"web": {
		"web_fetch", "web_search", "webfetch", "webfetchcontent", "fetchurl", "fetch",
		"readurlcontent", "readurl", "openurl", "httpget", "browseurl",
		"websearch", "searchweb", "websearchcontent", "internetsearch", "searchinternet",
	},
	"shell": {
		"bash", "shell", "sh", "zsh", "powershell", "pwsh", "cmd",
		"runcommand", "execcommand", "executecommand", "terminal",
		"runterminalcommand", "runshellcommand", "command",
	},
	"write": {
		"edit", "write", "multiedit", "notebookedit", "applypatch",
		"editfile", "writefile", "createfile", "strreplaceeditor", "patchfile",
	},
}

var compactToolFamilyLookup = buildCompactToolFamilyLookup()

func buildCompactToolFamilyLookup() map[string]string {
	lookup := make(map[string]string)
	for family, aliases := range toolFamilyAliases {
		lookup[compactToolName(family)] = family
		for _, alias := range aliases {
			lookup[compactToolName(alias)] = family
		}
	}
	return lookup
}

func toolFamilies(name string) []string {
	compact := compactToolName(name)
	if compact == "" {
		return nil
	}
	if family, ok := compactToolFamilyLookup[compact]; ok {
		return []string{family}
	}
	return []string{compact}
}

func blockedToolFamilies(blocked []string) map[string]struct{} {
	families := make(map[string]struct{}, len(blocked))
	for _, name := range blocked {
		for _, family := range toolFamilies(name) {
			if family == "web_fetch" || family == "web_search" {
				family = "web"
			}
			families[family] = struct{}{}
		}
	}
	return families
}

// ExpandBlockedToolsForCapabilities augments the configured closed-world block
// list with the exact names advertised by the selected harness whenever the
// advertised capability belongs to a blocked family (for example Claude's
// WebFetch or Antigravity's read_url_content).
func ExpandBlockedToolsForCapabilities(blocked []string, caps runtime.Capabilities) []string {
	expanded := append([]string(nil), blocked...)
	families := blockedToolFamilies(blocked)
	if len(families) == 0 {
		return expanded
	}
	seen := make(map[string]struct{}, len(expanded))
	for _, name := range expanded {
		seen[normalizeToolName(name)] = struct{}{}
	}
	for _, tool := range caps.BuiltinTools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[normalizeToolName(name)]; dup {
			continue
		}
		matched := false
		for _, family := range toolFamilies(name) {
			if _, denied := families[family]; denied {
				matched = true
				break
			}
		}
		if matched {
			expanded = append(expanded, name)
			seen[normalizeToolName(name)] = struct{}{}
		}
	}
	return expanded
}

// NewContextGovernor decorates an opener with fixed context-window limits.
func NewContextGovernor(inner runtime.Opener, contextWindow, autoCompactTokenLimit int64) runtime.Opener {
	if inner == nil {
		return nil
	}
	return &contextGovernorOpener{
		inner:                 inner,
		contextWindow:         contextWindow,
		autoCompactTokenLimit: autoCompactTokenLimit,
	}
}

type contextGovernorOpener struct {
	inner                 runtime.Opener
	contextWindow         int64
	autoCompactTokenLimit int64
}

func (o *contextGovernorOpener) Capabilities(ctx context.Context) (runtime.Capabilities, error) {
	return o.inner.Capabilities(ctx)
}

func (o *contextGovernorOpener) Open(ctx context.Context, cfg runtime.SessionConfig) (runtime.Session, error) {
	if o.contextWindow > 0 {
		cfg.ContextWindowTokens = o.contextWindow
	}
	if o.autoCompactTokenLimit > 0 {
		cfg.AutoCompactTokenLimit = o.autoCompactTokenLimit
	}
	return o.inner.Open(ctx, cfg)
}
