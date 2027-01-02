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
	normalized := make(map[string]struct{}, len(blocked))
	for _, name := range blocked {
		if key := normalizeToolName(name); key != "" {
			normalized[key] = struct{}{}
		}
	}
	if len(normalized) == 0 {
		return inner
	}
	return &closedWorldOpener{inner: inner, blocked: normalized}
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
		if _, denied := o.blocked[normalizeToolName(input.ToolName)]; denied {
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

func normalizeToolName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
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
