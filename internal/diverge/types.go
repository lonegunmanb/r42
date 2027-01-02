package diverge

import (
	"fmt"

	"github.com/lonegunmanb/r42/internal/plan"
)

// OverrideMode selects how an override HCL body is applied to a node.
type OverrideMode string

const (
	OverrideModeMerge   OverrideMode = "merge"
	OverrideModeReplace OverrideMode = "replace"
)

// ParseOverrideMode validates an override mode, defaulting empty input to merge.
func ParseOverrideMode(value string) (OverrideMode, error) {
	switch value {
	case "", string(OverrideModeMerge):
		return OverrideModeMerge, nil
	case string(OverrideModeReplace):
		return OverrideModeReplace, nil
	default:
		return "", fmt.Errorf("unsupported override mode %q: expected merge or replace", value)
	}
}

// Diagnostic reports a structured HCL syntax, contract, or validation failure.
type Diagnostic struct {
	Severity string `json:"severity,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
}

// AvailableSymbols lists the read-only symbol names available to an override.
type AvailableSymbols struct {
	Sandboxes      []string `json:"sandboxes,omitempty"`
	Harnesses      []string `json:"harnesses,omitempty"`
	ModelProviders []string `json:"model_providers,omitempty"`
	Tools          []string `json:"tools,omitempty"`
	MCPServers     []string `json:"mcpservers,omitempty"`
}

// ExportedNodeHCL is the masked, editable HCL view of one static research node.
type ExportedNodeHCL struct {
	NodeAddr         string           `json:"node_addr"`
	HCL              string           `json:"hcl"`
	MaskedAttrs      []string         `json:"masked_attrs,omitempty"`
	AvailableSymbols AvailableSymbols `json:"available_symbols"`
}

// DivergeResult describes the immutable plan rebuild and subgraph partition.
type DivergeResult struct {
	UpdatedPlan *plan.Plan   `json:"-"`
	RerunAddrs  []string     `json:"rerun_addrs,omitempty"`
	ClonedAddrs []string     `json:"cloned_addrs,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

const (
	DiagnosticSeverityError   = "error"
	DiagnosticSeverityWarning = "warning"
)
