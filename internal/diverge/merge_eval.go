package diverge

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/lonegunmanb/golden"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

const (
	overrideFilename  = "diverge-override.r42.hcl"
	evaluatedFilename = "diverge-evaluated.r42.hcl"
)

var labelledOverrideBlocks = map[string]struct{}{
	"artifact":        {},
	"import_artifact": {},
	"tool_use":        {},
}

var singletonOverrideBlocks = map[string]struct{}{
	"collection":    {},
	"collection_qc": {},
	"policy":        {},
	"qc":            {},
	"retry":         {},
	"revise_triage": {},
	"starlark":      {},
}

var forbiddenOverrideMetaAttributes = map[string]struct{}{
	"count":      {},
	"depends_on": {},
	"for_each":   {},
}

// EvaluateOverride applies an editable research override to one root static
// research node, validates the result, and rebuilds the immutable plan.
func EvaluateOverride(
	planned *plan.Plan,
	nodeAddr string,
	overrideHCL string,
	mode OverrideMode,
) (DivergeResult, error) {
	parsedMode, err := ParseOverrideMode(string(mode))
	if err != nil {
		return overrideFailure("invalid override mode", err)
	}
	node, researchPlan, err := locateStaticResearchNode(planned, nodeAddr)
	if err != nil {
		return overrideFailure("invalid diverge target", err)
	}
	name, err := rootStaticResearchName(nodeAddr)
	if err != nil {
		return overrideFailure("invalid diverge target", err)
	}
	overrideBlock, diagnostics, err := parseOverrideHCL(overrideHCL, name)
	if err != nil {
		return DivergeResult{Diagnostics: diagnostics}, err
	}
	baseBody, _, err := researchBodyFromPlan(researchPlan, effectiveSensitiveAttrs(node.Config, researchPlan))
	if err != nil {
		return overrideFailure("render research node", err)
	}
	overrideBody := hclBodyFromWrite(overrideBlock.Body())
	normalizeOverrideBody(overrideBody)
	var mergedBody *hclBodyNode
	if parsedMode == OverrideModeReplace {
		mergedBody = cloneHCLBody(overrideBody)
	} else {
		mergedBody = mergeHCLBodies(baseBody, overrideBody)
	}
	rendered := renderBlockHCL(&hclBlockNode{
		typ: "research", labels: []string{"static", name}, body: mergedBody,
	})
	hclBlock, diagnostics, err := parseEvaluatedHCLBlock(rendered)
	if err != nil {
		return DivergeResult{Diagnostics: diagnostics}, err
	}
	evalContext := unmarkEvalContext(buildOverrideEvalContext(planned, researchPlan, node.Config))
	researchBlock := &researchspec.ResearchBlock{}
	if err := researchBlock.Decode(hclBlock, evalContext); err != nil {
		return overrideErrorFromFailure("decode override HCL", err)
	}
	if researchBlock.DeferredTaskExpression() != "" {
		return overrideFailure("override HCL must be fully evaluable", errors.New("deferred expressions are not supported"))
	}
	if err := researchBlock.ExecuteDuringPlan(); err != nil {
		return overrideErrorFromFailure("validate override HCL", err)
	}
	updatedConfig := researchBlock.ResearchConfig()
	if err := updatedConfig.Validate(); err != nil {
		return overrideErrorFromFailure("validate research configuration", err)
	}
	if err := modulespec.ValidateResearchToolIDs(updatedConfig, planned.Tools()); err != nil {
		return overrideErrorFromFailure("validate research tool references", err)
	}
	updatedResearchPlan := researchPlan
	updatedResearchPlan.Config = updatedConfig
	updatedResearchPlan.SensitiveAttrs = mergedSensitiveAttrs(node.Config, researchPlan, updatedConfig)
	encodedConfig, err := modulespec.EncodeResearchPlanValue(updatedResearchPlan, corespec.IsSensitive(node.Config))
	if err != nil {
		return overrideFailure("encode updated research plan", err)
	}
	nodes := planned.Nodes()
	replaced := false
	for index := range nodes {
		if nodes[index].Address != nodeAddr {
			continue
		}
		nodes[index].Config = encodedConfig
		replaced = true
		break
	}
	if !replaced {
		return overrideFailure("invalid diverge target", fmt.Errorf("node %q was not found in the planned plan", nodeAddr))
	}
	updatedPlan, err := plan.NewForRunWithTools(
		planned.Directory(),
		planned.RunDirectory(),
		nodes,
		planned.Outputs(),
		planned.Context(),
		planned.LocalExpressions(),
		planned.Tools(),
	)
	if err != nil {
		return overrideFailure("rebuild immutable plan", err)
	}
	rerunAddrs, clonedAddrs, err := ComputeDivergeSubgraph(planned, []string{nodeAddr})
	if err != nil {
		return overrideFailure("compute diverge subgraph", err)
	}
	return DivergeResult{
		UpdatedPlan: updatedPlan,
		RerunAddrs:  rerunAddrs,
		ClonedAddrs: clonedAddrs,
	}, nil
}

func parseOverrideHCL(overrideHCL, expectedName string) (*hclwrite.Block, []Diagnostic, error) {
	source := []byte(overrideHCL)
	syntaxFile, parseDiagnostics := hclsyntax.ParseConfig(source, overrideFilename, hcl.Pos{Line: 1, Column: 1})
	if parseDiagnostics.HasErrors() {
		diagnostics := diagnosticsFromHCL(parseDiagnostics)
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	writeFile, writeDiagnostics := hclwrite.ParseConfig(source, overrideFilename, hcl.Pos{Line: 1, Column: 1})
	if writeDiagnostics.HasErrors() {
		diagnostics := diagnosticsFromHCL(writeDiagnostics)
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	body, ok := syntaxFile.Body.(*hclsyntax.Body)
	if !ok {
		diagnostics := []Diagnostic{{
			Severity: DiagnosticSeverityError,
			Summary:  "override could not be parsed into an HCL syntax body",
		}}
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	diagnostics := make([]Diagnostic, 0)
	if len(body.Attributes) > 0 {
		name, attribute := firstAttribute(body.Attributes)
		diagnostics = append(diagnostics, Diagnostic{
			Severity: DiagnosticSeverityError,
			Summary:  "override must contain exactly one research block",
			Detail:   fmt.Sprintf("top-level attribute %q is not allowed in an override", name),
			Line:     attribute.SrcRange.Start.Line,
			Col:      attribute.SrcRange.Start.Column,
		})
	}
	if len(body.Blocks) != 1 {
		diagnostics = append(diagnostics, Diagnostic{
			Severity: DiagnosticSeverityError,
			Summary:  "override must contain exactly one research block",
			Detail:   fmt.Sprintf("found %d top-level blocks; expected exactly one research \"static\" %q block", len(body.Blocks), expectedName),
			Line:     body.SrcRange.Start.Line,
			Col:      body.SrcRange.Start.Column,
		})
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	block := body.Blocks[0]
	if block.Type != "research" || !slices.Equal(block.Labels, []string{"static", expectedName}) {
		line, col := block.TypeRange.Start.Line, block.TypeRange.Start.Column
		if len(block.LabelRanges) > 0 {
			line, col = block.LabelRanges[0].Start.Line, block.LabelRanges[0].Start.Column
		}
		diagnostics = append(diagnostics, Diagnostic{
			Severity: DiagnosticSeverityError,
			Summary:  "override block type or labels do not match the target node",
			Detail:   fmt.Sprintf("expected research \"static\" %q, found %s with labels %v", expectedName, block.Type, block.Labels),
			Line:     line,
			Col:      col,
		})
	}
	if diagnostic := rejectForbiddenMetaAttributes(block.Body); diagnostic != nil {
		diagnostics = append(diagnostics, *diagnostic)
	}
	if duplicate := rejectDuplicateOverrideBlocks(block.Body); duplicate != nil {
		diagnostics = append(diagnostics, *duplicate)
	}
	if len(diagnostics) > 0 {
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	writeBlocks := writeFile.Body().Blocks()
	if len(writeBlocks) != 1 || !slices.Equal(writeBlocks[0].Labels(), block.Labels) || writeBlocks[0].Type() != block.Type {
		diagnostics = []Diagnostic{{
			Severity: DiagnosticSeverityError,
			Summary:  "override could not be rendered consistently",
			Detail:   "syntax and token views of the override block do not match",
			Line:     block.TypeRange.Start.Line,
			Col:      block.TypeRange.Start.Column,
		}}
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	return writeBlocks[0], nil, nil
}

func firstAttribute(attributes hclsyntax.Attributes) (string, *hclsyntax.Attribute) {
	names := make([]string, 0, len(attributes))
	for name := range attributes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names[0], attributes[names[0]]
}

func rejectForbiddenMetaAttributes(body *hclsyntax.Body) *Diagnostic {
	if body == nil {
		return nil
	}
	names := make([]string, 0, len(body.Attributes))
	for name := range body.Attributes {
		if _, forbidden := forbiddenOverrideMetaAttributes[name]; forbidden {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		attribute := body.Attributes[names[0]]
		return &Diagnostic{
			Severity: DiagnosticSeverityError,
			Summary:  "override cannot modify block meta attributes",
			Detail:   fmt.Sprintf("attribute %q is read-only in diverge overrides", names[0]),
			Line:     attribute.NameRange.Start.Line,
			Col:      attribute.NameRange.Start.Column,
		}
	}
	for _, block := range body.Blocks {
		if diagnostic := rejectForbiddenMetaAttributes(block.Body); diagnostic != nil {
			return diagnostic
		}
	}
	return nil
}

func rejectDuplicateOverrideBlocks(body *hclsyntax.Body) *Diagnostic {
	if body == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for _, block := range body.Blocks {
		key := blockIdentity(block.Type, block.Labels)
		if _, duplicate := seen[key]; duplicate {
			return &Diagnostic{
				Severity: DiagnosticSeverityError,
				Summary:  "override contains a duplicate block",
				Detail:   fmt.Sprintf("block %s %v appears more than once", block.Type, block.Labels),
				Line:     block.TypeRange.Start.Line,
				Col:      block.TypeRange.Start.Column,
			}
		}
		seen[key] = struct{}{}
		if diagnostic := rejectDuplicateOverrideBlocks(block.Body); diagnostic != nil {
			return diagnostic
		}
	}
	return nil
}

func parseEvaluatedHCLBlock(rendered []byte) (*golden.HclBlock, []Diagnostic, error) {
	syntaxFile, syntaxDiagnostics := hclsyntax.ParseConfig(rendered, evaluatedFilename, hcl.Pos{Line: 1, Column: 1})
	if syntaxDiagnostics.HasErrors() {
		diagnostics := diagnosticsFromHCL(syntaxDiagnostics)
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	writeFile, writeDiagnostics := hclwrite.ParseConfig(rendered, evaluatedFilename, hcl.Pos{Line: 1, Column: 1})
	if writeDiagnostics.HasErrors() {
		diagnostics := diagnosticsFromHCL(writeDiagnostics)
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	syntaxBody, ok := syntaxFile.Body.(*hclsyntax.Body)
	if !ok || len(syntaxBody.Blocks) != 1 || len(writeFile.Body().Blocks()) != 1 {
		diagnostics := []Diagnostic{{
			Severity: DiagnosticSeverityError,
			Summary:  "evaluated override must contain exactly one research block",
		}}
		return nil, diagnostics, diagnosticListError(diagnostics)
	}
	return golden.NewHclBlock(syntaxBody.Blocks[0], writeFile.Body().Blocks()[0], nil), nil, nil
}

func mergeHCLBodies(base, override *hclBodyNode) *hclBodyNode {
	result := cloneHCLBody(base)
	for name, tokens := range override.attrs {
		result.attrs[name] = append(hclwrite.Tokens(nil), tokens...)
	}
	for _, overrideBlock := range override.blocks {
		if _, labelled := labelledOverrideBlocks[overrideBlock.typ]; labelled {
			replaced := false
			for index, existing := range result.blocks {
				if existing.typ == overrideBlock.typ && slices.Equal(existing.labels, overrideBlock.labels) {
					result.blocks[index] = cloneHCLBlockNode(overrideBlock)
					replaced = true
					break
				}
			}
			if !replaced {
				result.blocks = append(result.blocks, cloneHCLBlockNode(overrideBlock))
			}
			continue
		}
		merged := false
		for index, existing := range result.blocks {
			if existing.typ != overrideBlock.typ {
				continue
			}
			if _, singleton := singletonOverrideBlocks[overrideBlock.typ]; !singleton {
				continue
			}
			result.blocks[index] = &hclBlockNode{
				typ:    existing.typ,
				labels: slices.Clone(existing.labels),
				body:   mergeHCLBodies(existing.body, overrideBlock.body),
			}
			merged = true
			break
		}
		if !merged {
			result.blocks = append(result.blocks, cloneHCLBlockNode(overrideBlock))
		}
	}
	return result
}

func cloneHCLBlockNode(block *hclBlockNode) *hclBlockNode {
	return &hclBlockNode{
		typ:    block.typ,
		labels: slices.Clone(block.labels),
		body:   cloneHCLBody(block.body),
	}
}

func blockIdentity(blockType string, labels []string) string {
	return blockType + "\x00" + strings.Join(labels, "\x00")
}

func unmarkEvalContext(context *hcl.EvalContext) *hcl.EvalContext {
	if context == nil {
		return &hcl.EvalContext{}
	}
	variables := make(map[string]cty.Value, len(context.Variables))
	for name, value := range context.Variables {
		unmarked, _ := value.UnmarkDeep()
		variables[name] = unmarked
	}
	return &hcl.EvalContext{Variables: variables, Functions: context.Functions}
}

func mergedSensitiveAttrs(nodeConfig cty.Value, researchPlan modulespec.ResearchPlan, config researchspec.Config) []string {
	attrs := effectiveSensitiveAttrs(nodeConfig, researchPlan)
	result := make([]string, 0, len(attrs))
	for attr := range attrs {
		switch attr {
		case "prompt":
			if config.Prompt == nil {
				continue
			}
		case "system_prompt":
			if config.SystemPrompt == "" {
				continue
			}
		}
		result = append(result, attr)
	}
	sort.Strings(result)
	return result
}

func overrideFailure(summary string, err error) (DivergeResult, error) {
	diagnostic := Diagnostic{
		Severity: DiagnosticSeverityError,
		Summary:  summary,
		Detail:   err.Error(),
	}
	return DivergeResult{Diagnostics: []Diagnostic{diagnostic}}, fmt.Errorf("%s: %s", summary, diagnostic.Detail)
}

func overrideErrorFromFailure(summary string, err error) (DivergeResult, error) {
	var hclDiagnostics hcl.Diagnostics
	if errors.As(err, &hclDiagnostics) && len(hclDiagnostics) > 0 {
		diagnostics := diagnosticsFromHCL(hclDiagnostics)
		return DivergeResult{Diagnostics: diagnostics}, fmt.Errorf("%s: %s", summary, diagnosticListError(diagnostics).Error())
	}
	return overrideFailure(summary, err)
}

func diagnosticsFromHCL(input hcl.Diagnostics) []Diagnostic {
	diagnostics := make([]Diagnostic, 0, len(input))
	for _, diagnostic := range input {
		if diagnostic == nil {
			continue
		}
		severity := DiagnosticSeverityError
		if diagnostic.Severity == hcl.DiagWarning {
			severity = DiagnosticSeverityWarning
		}
		entry := Diagnostic{
			Severity: severity,
			Summary:  diagnostic.Summary,
			Detail:   diagnostic.Detail,
		}
		if diagnostic.Subject != nil {
			entry.Line = diagnostic.Subject.Start.Line
			entry.Col = diagnostic.Subject.Start.Column
		}
		diagnostics = append(diagnostics, entry)
	}
	return diagnostics
}

func diagnosticListError(diagnostics []Diagnostic) error {
	if len(diagnostics) == 0 {
		return errors.New("override evaluation failed")
	}
	first := diagnostics[0]
	message := first.Summary
	if first.Detail != "" {
		message += ": " + first.Detail
	}
	return errors.New(message)
}
