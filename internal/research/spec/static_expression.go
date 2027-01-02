package spec

import (
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/lonegunmanb/golden"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

var researchAttributeNames = map[string]struct{}{
	"phase_mode": {},
	"sandbox":    {}, "harness": {},
	"model_provider": {}, "model": {}, "profile": {}, "reasoning_effort": {}, "system_prompt": {}, "prompt": {}, "final_qc_strictness": {},
	"tool_ids": {}, "tool_call_quota": {}, "terminate_tool_id": {}, "allowed_tools": {},
	"disallowed_tools": {}, "skill_directories": {}, "skills": {}, "disabled_skills": {},
	"permission": {}, "max_protocol_attempts": {}, "timeout": {},
	"collection_model_provider": {}, "collection_tool_ids": {}, "collection_mcp_tool_ids": {}, "collection_mcp_resource_ids": {}, "collection_skill_directories": {}, "collection_skills": {},
	"collection_disabled_skills": {}, "collection_allowed_builtin_tools": {}, "collection_qc_allowed_builtin_tools": {},
	"research_allowed_builtin_tools": {}, "final_qc_allowed_builtin_tools": {}, "collection_batch_size": {}, "max_collection_rounds": {},
	"context_window": {}, "auto_compact_token_limit": {}, "read_only_call_cap": {}, "tolerations": {},
}

func (b *ResearchBlock) Decode(block *golden.HclBlock, context *hcl.EvalContext) error {
	b.deferredTaskExpression = ""
	b.deferredImportsOnly = false
	b.plannedTaskValue = cty.NilVal
	expanded := block
	var err error
	if researchHasDynamicBlocks(block) {
		expanded, err = block.ExpandDynamicBlocks(context)
		if err != nil {
			return err
		}
	}
	if err := validateReviseTriageEnabled(expanded); err != nil {
		return err
	}
	diagnostics := gohcl.DecodeBody(researchDecodeBody(expanded), context, b)
	unknownImports := false
	for _, imported := range b.ImportArtifactBlocks {
		if !imported.Sources.IsWhollyKnown() {
			unknownImports = true
			break
		}
	}
	unknownTolerations := !isAbsentCtyValue(b.Tolerations) && !b.Tolerations.IsWhollyKnown()
	unknownScalars := b.hasUnknownDeferredScalars()
	if !diagnostics.HasErrors() {
		if err := decodeToolUseValidations(expanded, context, b); err != nil {
			return err
		}
		if !unknownImports && !unknownTolerations && !unknownScalars {
			return nil
		}
		b.deferredImportsOnly = unknownImports && !unknownTolerations && !unknownScalars
	}
	iteratorBindings, err := collectExpandedIteratorBindings(block, expanded, context)
	if err != nil {
		return err
	}
	expression, err := staticResearchTaskExpression(expanded, iteratorBindings)
	if err != nil {
		return err
	}
	parsed, parseDiagnostics := hclsyntax.ParseExpression(
		[]byte(expression), block.Range().Filename, block.Range().Start,
	)
	if parseDiagnostics.HasErrors() {
		return parseDiagnostics
	}
	value, valueDiagnostics := parsed.Value(context)
	if valueDiagnostics.HasErrors() {
		return diagnostics
	}
	if value.IsWhollyKnown() {
		return diagnostics
	}
	b.deferredTaskExpression = expression
	b.plannedTaskValue = value
	return nil
}

func (b *ResearchBlock) hasUnknownDeferredScalars() bool {
	for _, value := range []cty.Value{b.ContextWindow, b.AutoCompactTokenLimit, b.ReadOnlyCallCap} {
		if !isAbsentCtyValue(value) && !value.IsWhollyKnown() {
			return true
		}
	}
	for _, qc := range b.QCBlocks {
		for _, triage := range qc.ReviseTriageBlocks {
			for _, value := range []cty.Value{
				triage.ModelProvider, triage.Model, triage.ReasoningEffort, triage.Timeout, triage.MaxOutputTokens,
			} {
				if !isAbsentCtyValue(value) && !value.IsWhollyKnown() {
					return true
				}
			}
		}
	}
	return false
}

func researchHasDynamicBlocks(block *golden.HclBlock) bool {
	if block == nil {
		return false
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type == "dynamic" || researchHasDynamicBlocks(nested) {
			return true
		}
	}
	return false
}

func validateReviseTriageEnabled(block *golden.HclBlock) error {
	if block == nil {
		return nil
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type == "revise_triage" {
			if _, exists := nested.Attributes()["enabled"]; exists {
				return errors.New("revise_triage does not support enabled; omit the block to disable")
			}
		}
		if err := validateReviseTriageEnabled(nested); err != nil {
			return err
		}
	}
	return nil
}

func researchDecodeBody(block *golden.HclBlock) *hclsyntax.Body {
	body := &hclsyntax.Body{Attributes: make(hclsyntax.Attributes)}
	for name, attribute := range block.Body.Attributes {
		if golden.MetaAttributeNames.Contains(name) {
			continue
		}
		body.Attributes[name] = attribute
	}
	for _, nested := range block.Body.Blocks {
		if golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		if nested.Type != "tool_use" {
			body.Blocks = append(body.Blocks, nested)
			continue
		}
		copyBlock := *nested
		copyBody := *nested.Body
		copyBody.Blocks = make(hclsyntax.Blocks, 0, len(nested.Body.Blocks))
		for _, child := range nested.Body.Blocks {
			if child.Type != "validation" {
				copyBody.Blocks = append(copyBody.Blocks, child)
			}
		}
		copyBlock.Body = &copyBody
		body.Blocks = append(body.Blocks, &copyBlock)
	}
	return body
}

func decodeToolUseValidations(
	block *golden.HclBlock,
	context *hcl.EvalContext,
	research *ResearchBlock,
) error {
	toolBlocks := nestedBlocks(block, "tool_use")
	if len(toolBlocks) != len(research.ToolUseBlocks) {
		return fmt.Errorf("tool_use validation decoding lost block alignment")
	}
	for index, toolBlock := range toolBlocks {
		validations, err := decodeValidationBlocks(toolBlock, context)
		if err != nil {
			return fmt.Errorf("tool_use %q validation: %w", research.ToolUseBlocks[index].Name, err)
		}
		research.ToolUseBlocks[index].validations = validations
	}
	return nil
}

func decodeValidationBlocks(block *golden.HclBlock, context *hcl.EvalContext) ([]corespec.Condition, error) {
	result := make([]corespec.Condition, 0)
	for _, nested := range block.NestedBlocks() {
		if nested.Type != "validation" {
			return nil, fmt.Errorf("unsupported block type %q", nested.Type)
		}
		for name := range nested.Attributes() {
			if name != "condition" && name != "error_message" {
				return nil, fmt.Errorf("unsupported validation argument %q", name)
			}
		}
		conditionAttribute, ok := nested.Attributes()["condition"]
		if !ok {
			return nil, fmt.Errorf("condition is required")
		}
		errorAttribute, ok := nested.Attributes()["error_message"]
		if !ok {
			return nil, fmt.Errorf("error_message is required")
		}
		errorValue, diagnostics := errorAttribute.Expr.Value(context)
		if diagnostics.HasErrors() {
			return nil, diagnostics
		}
		errorValue, _ = errorValue.UnmarkDeep()
		if !errorValue.IsWhollyKnown() || errorValue.IsNull() || !errorValue.Type().Equals(cty.String) {
			return nil, fmt.Errorf("error_message must be a known string")
		}
		condition := corespec.Condition{
			Expression:   conditionAttribute.ExprString(),
			ErrorMessage: errorValue.AsString(),
		}
		if err := validateConditionRoots(condition.Expression, "input"); err != nil {
			return nil, err
		}
		result = append(result, condition)
	}
	return result, nil
}

func validateConditionRoots(source, allowedRoot string) error {
	expression, diagnostics := hclsyntax.ParseExpression([]byte(source), "validation", hcl.InitialPos)
	if diagnostics.HasErrors() {
		return fmt.Errorf("parse condition: %w", diagnostics)
	}
	for _, traversal := range expression.Variables() {
		if traversal.RootName() != allowedRoot {
			return fmt.Errorf("condition may only reference %s; found %q", allowedRoot, traversal.RootName())
		}
	}
	return nil
}

func staticResearchTaskExpression(block *golden.HclBlock, bindings deferredIteratorBindings) (string, error) {
	for name := range block.Attributes() {
		if golden.MetaAttributeNames.Contains(name) {
			continue
		}
		if _, ok := researchAttributeNames[name]; !ok {
			return "", fmt.Errorf("unsupported argument %q in research block", name)
		}
	}
	for _, required := range []string{"model", "system_prompt"} {
		if _, ok := block.Attributes()[required]; !ok {
			return "", fmt.Errorf("research %s is required", required)
		}
	}

	retryBlocks := nestedBlocks(block, "retry")
	qcBlocks := nestedBlocks(block, "qc")
	collectionQCBlocks := nestedBlocks(block, "collection_qc")
	collectionBlocks := nestedBlocks(block, "collection")
	starlarkBlocks := nestedBlocks(block, "starlark")
	if len(retryBlocks) > 1 {
		return "", fmt.Errorf("research supports at most one retry block")
	}
	if len(qcBlocks) > 1 {
		return "", fmt.Errorf("research supports at most one qc block")
	}
	if len(collectionQCBlocks) > 1 {
		return "", fmt.Errorf("research supports at most one collection_qc block")
	}
	if len(collectionBlocks) > 1 {
		return "", fmt.Errorf("research supports at most one collection block")
	}
	if len(starlarkBlocks) > 1 {
		return "", fmt.Errorf("research supports at most one starlark block")
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type == "retry" || nested.Type == "artifact" || nested.Type == "import_artifact" || nested.Type == "qc" ||
			nested.Type == "collection_qc" || nested.Type == "collection" || nested.Type == "starlark" || nested.Type == "tool_use" || golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		return "", fmt.Errorf("unsupported block type %q in research block", nested.Type)
	}

	var result strings.Builder
	result.WriteString("{\n")
	writeExpressionAttributes(&result, block.Attributes(), researchAttributeNames, bindings[block])
	result.WriteString("retry = ")
	if len(retryBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		writeObject(&result, retryBlocks[0], nil, bindings)
	}
	result.WriteString("artifact = {\n")
	for _, artifact := range nestedBlocks(block, "artifact") {
		name := ""
		if len(artifact.Labels) > 0 {
			name = artifact.Labels[len(artifact.Labels)-1]
		}
		result.WriteString(strconv.Quote(name))
		result.WriteString(" = ")
		writeObject(&result, artifact, map[string]string{
			"name": strconv.Quote(name), "required": "false", "non_empty": "false",
		}, bindings)
		result.WriteString("\n")
	}
	result.WriteString("}\n")
	result.WriteString("import_artifact = {\n")
	for _, imported := range nestedBlocks(block, "import_artifact") {
		name := ""
		if len(imported.Labels) > 0 {
			name = imported.Labels[len(imported.Labels)-1]
		}
		result.WriteString(strconv.Quote(name))
		result.WriteString(" = ")
		writeObject(&result, imported, nil, bindings)
		result.WriteString("\n")
	}
	result.WriteString("}\n")
	result.WriteString("tool_use = {\n")
	for _, toolUse := range nestedBlocks(block, "tool_use") {
		name := ""
		if len(toolUse.Labels) > 0 {
			name = toolUse.Labels[len(toolUse.Labels)-1]
		}
		result.WriteString(strconv.Quote(name))
		result.WriteString(" = ")
		writeToolUseObject(&result, toolUse, map[string]string{
			"terminate": "false", "input": "{}", "input_from_agent": "{}",
		}, bindings)
		result.WriteString("\n")
	}
	result.WriteString("}\nqc = ")
	if len(qcBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		if err := writeQCObject(&result, qcBlocks[0], bindings); err != nil {
			return "", err
		}
	}
	result.WriteString("collection_qc = ")
	if len(collectionQCBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		if err := writeCollectionQCObject(&result, collectionQCBlocks[0], bindings); err != nil {
			return "", err
		}
	}
	result.WriteString("collection = ")
	if len(collectionBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		if err := writeCollectionObject(&result, collectionBlocks[0], bindings); err != nil {
			return "", err
		}
	}
	result.WriteString("starlark = ")
	if len(starlarkBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		writeObject(&result, starlarkBlocks[0], nil, bindings)
	}
	result.WriteString("}\n")
	return result.String(), nil
}

func writeToolUseObject(
	result *strings.Builder,
	block *golden.HclBlock,
	defaults map[string]string,
	bindings deferredIteratorBindings,
) {
	result.WriteString("{\n")
	for _, name := range sortedKeys(defaults) {
		if _, exists := block.Attributes()[name]; !exists {
			fmt.Fprintf(result, "%s = %s\n", name, defaults[name])
		}
	}
	writeExpressionAttributes(result, block.Attributes(), nil, bindings[block])
	validations := nestedBlocks(block, "validation")
	if len(validations) > 0 {
		result.WriteString("validation = [\n")
		for _, validation := range validations {
			condition, conditionOK := validation.Attributes()["condition"]
			errorMessage, errorOK := validation.Attributes()["error_message"]
			if !conditionOK || !errorOK {
				continue
			}
			fmt.Fprintf(result, "{ condition = %s, error_message = %s },\n",
				strconv.Quote(condition.ExprString()),
				renderDeferredAttributeExpression(errorMessage, bindings[validation]))
		}
		result.WriteString("]\n")
	}
	result.WriteString("}\n")
}

func nestedBlocks(block *golden.HclBlock, blockType string) []*golden.HclBlock {
	var result []*golden.HclBlock
	for _, nested := range block.NestedBlocks() {
		if nested.Type == blockType {
			result = append(result, nested)
		}
	}
	return result
}

func writeQCObject(result *strings.Builder, block *golden.HclBlock, bindings deferredIteratorBindings) error {
	if _, exists := block.Attributes()["revise_triage"]; exists {
		return errors.New("qc revise_triage must be a block, not an attribute")
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type == "retry" || nested.Type == "revise_triage" || golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		return fmt.Errorf("unsupported block type %q in qc block", nested.Type)
	}
	retryBlocks := nestedBlocks(block, "retry")
	if len(retryBlocks) > 1 {
		return fmt.Errorf("qc supports at most one retry block")
	}
	reviseTriageBlocks := nestedBlocks(block, "revise_triage")
	if len(reviseTriageBlocks) > 1 {
		return fmt.Errorf("qc supports at most one revise_triage block")
	}
	result.WriteString("{\n")
	writeExpressionAttributes(result, block.Attributes(), nil, bindings[block])
	result.WriteString("retry = ")
	if len(retryBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		writeObject(result, retryBlocks[0], nil, bindings)
	}
	result.WriteString("revise_triage = ")
	if len(reviseTriageBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		triage := reviseTriageBlocks[0]
		if err := validateReviseTriageBlockShape(triage); err != nil {
			return err
		}
		writeObject(result, triage, nil, bindings)
	}
	result.WriteString("}\n")
	return nil
}

func validateReviseTriageBlockShape(block *golden.HclBlock) error {
	if len(block.Labels) > 0 {
		return errors.New("revise_triage block does not support labels")
	}
	for _, nested := range block.NestedBlocks() {
		if golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		return fmt.Errorf("unsupported block type %q in revise_triage block", nested.Type)
	}
	for name := range block.Attributes() {
		if golden.MetaAttributeNames.Contains(name) {
			continue
		}
		switch name {
		case "model_provider", "model", "reasoning_effort", "timeout", "max_output_tokens":
		case "enabled":
			return errors.New("revise_triage does not support enabled; omit the block to disable")
		default:
			return fmt.Errorf("unsupported argument %q in revise_triage block", name)
		}
	}
	return nil
}

func writeCollectionQCObject(result *strings.Builder, block *golden.HclBlock, bindings deferredIteratorBindings) error {
	if _, exists := block.Attributes()["revise_triage"]; exists {
		return fmt.Errorf("collection_qc does not support revise_triage")
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type == "retry" || golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		return fmt.Errorf("unsupported block type %q in collection_qc block", nested.Type)
	}
	retryBlocks := nestedBlocks(block, "retry")
	if len(retryBlocks) > 1 {
		return fmt.Errorf("collection qc supports at most one retry block")
	}
	result.WriteString("{\n")
	writeExpressionAttributes(result, block.Attributes(), nil, bindings[block])
	result.WriteString("retry = ")
	if len(retryBlocks) == 0 {
		result.WriteString("null\n")
	} else {
		writeObject(result, retryBlocks[0], nil, bindings)
	}
	result.WriteString("}\n")
	return nil
}

func writeCollectionObject(result *strings.Builder, block *golden.HclBlock, bindings deferredIteratorBindings) error {
	for _, nested := range block.NestedBlocks() {
		if golden.MetaNestedBlockNames.Contains(nested.Type) {
			continue
		}
		return fmt.Errorf("unsupported block type %q in collection block", nested.Type)
	}
	result.WriteString("{\n")
	writeExpressionAttributes(result, block.Attributes(), nil, bindings[block])
	result.WriteString("}\n")
	return nil
}

func writeObject(
	result *strings.Builder,
	block *golden.HclBlock,
	defaults map[string]string,
	bindings deferredIteratorBindings,
) {
	result.WriteString("{\n")
	for _, name := range sortedKeys(defaults) {
		if _, exists := block.Attributes()[name]; !exists {
			fmt.Fprintf(result, "%s = %s\n", name, defaults[name])
		}
	}
	writeExpressionAttributes(result, block.Attributes(), nil, bindings[block])
	result.WriteString("}\n")
}

func writeExpressionAttributes(
	result *strings.Builder,
	attributes map[string]*golden.HclAttribute,
	allowed map[string]struct{},
	bindings deferredIteratorScope,
) {
	for _, name := range sortedKeys(attributes) {
		if golden.MetaAttributeNames.Contains(name) {
			continue
		}
		if allowed != nil {
			if _, ok := allowed[name]; !ok {
				continue
			}
		}
		fmt.Fprintf(result, "%s = %s\n", name, renderDeferredAttributeExpression(attributes[name], bindings))
	}
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type deferredIteratorBindings map[*golden.HclBlock]deferredIteratorScope

type deferredIteratorScope []deferredIteratorBinding

type deferredIteratorBinding struct {
	name   string
	value  cty.Value
	source string
	index  int
}

func (s deferredIteratorScope) with(binding deferredIteratorBinding) deferredIteratorScope {
	result := append(deferredIteratorScope(nil), s...)
	for index := range result {
		if result[index].name == binding.name {
			result[index] = binding
			return result
		}
	}
	return append(result, binding)
}

func collectExpandedIteratorBindings(
	original *golden.HclBlock,
	expanded *golden.HclBlock,
	context *hcl.EvalContext,
) (deferredIteratorBindings, error) {
	if !researchHasDynamicBlocks(original) {
		return nil, nil
	}
	bindings := make(deferredIteratorBindings)
	if err := alignExpandedIteratorBindings(original, expanded, context, nil, bindings); err != nil {
		return nil, err
	}
	return bindings, nil
}

func alignExpandedIteratorBindings(
	original *golden.HclBlock,
	expanded *golden.HclBlock,
	context *hcl.EvalContext,
	scope deferredIteratorScope,
	bindings deferredIteratorBindings,
) error {
	if len(scope) > 0 {
		bindings[expanded] = append(deferredIteratorScope(nil), scope...)
	}
	originalBlocks := original.NestedBlocks()
	expandedBlocks := expanded.NestedBlocks()
	expandedIndex := 0
	for _, originalBlock := range originalBlocks {
		if originalBlock.Type != "dynamic" {
			if expandedIndex >= len(expandedBlocks) {
				return fmt.Errorf("dynamic block expansion alignment mismatch")
			}
			if err := alignExpandedIteratorBindings(
				originalBlock, expandedBlocks[expandedIndex], context, scope, bindings,
			); err != nil {
				return err
			}
			expandedIndex++
			continue
		}
		forEachAttribute, ok := originalBlock.Attributes()["for_each"]
		if !ok {
			return fmt.Errorf("`dynamic` block must have `for_each` attribute")
		}
		forEachValue, diagnostics := forEachAttribute.Expr.Value(contextWithIteratorScope(context, scope))
		if diagnostics.HasErrors() {
			return diagnostics
		}
		forEachUnmarked, forEachMarks := forEachValue.UnmarkDeepWithPaths()
		if !forEachUnmarked.IsKnown() || forEachUnmarked.IsNull() || !forEachUnmarked.CanIterateElements() {
			return fmt.Errorf("`dynamic` block `for_each` must be known during plan")
		}
		iteratorName := ""
		if len(originalBlock.Labels) > 0 {
			iteratorName = originalBlock.Labels[0]
		}
		forEachSource := forEachAttribute.ExprString()
		rootMarks := forEachValue.Marks()
		iterator := forEachUnmarked.ElementIterator()
		elementIndex := 0
		for iterator.Next() {
			key, value := iterator.Element()
			keyMarks, valuePathMarks := iteratorElementMarks(forEachMarks, forEachUnmarked.Type(), key, elementIndex)
			value = value.MarkWithPaths(valuePathMarks).WithMarks(rootMarks)
			nextScope := scope.with(deferredIteratorBinding{
				name: iteratorName,
				value: cty.ObjectVal(map[string]cty.Value{
					"key": key.WithMarks(rootMarks, keyMarks), "value": value,
				}),
				source: forEachSource,
				index:  elementIndex,
			})
			for _, contentBlock := range originalBlock.NestedBlocks() {
				if contentBlock.Type != "content" {
					return fmt.Errorf("`dynamic` block should contain `content` block only")
				}
				if expandedIndex >= len(expandedBlocks) {
					return fmt.Errorf("dynamic block expansion alignment mismatch")
				}
				if err := alignExpandedIteratorBindings(
					contentBlock, expandedBlocks[expandedIndex], context, nextScope, bindings,
				); err != nil {
					return err
				}
				expandedIndex++
			}
			elementIndex++
		}
	}
	if expandedIndex != len(expandedBlocks) {
		return fmt.Errorf("dynamic block expansion alignment mismatch")
	}
	return nil
}

func iteratorElementMarks(
	pathMarks []cty.PathValueMarks,
	collectionType cty.Type,
	key cty.Value,
	index int,
) (cty.ValueMarks, []cty.PathValueMarks) {
	var keyMarks cty.ValueMarks
	var valueMarks []cty.PathValueMarks
	keyUnmarked, _ := key.UnmarkDeep()
	for _, pathMark := range pathMarks {
		if len(pathMark.Path) == 0 {
			continue
		}
		matches := false
		switch step := pathMark.Path[0].(type) {
		case cty.IndexStep:
			switch {
			case collectionType.IsListType() || collectionType.IsTupleType():
				if step.Key.IsKnown() && !step.Key.IsNull() && step.Key.Type().Equals(cty.Number) {
					number, accuracy := step.Key.AsBigFloat().Int64()
					matches = accuracy == big.Exact && int(number) == index
				}
			case collectionType.IsMapType() || collectionType.IsSetType():
				matches = step.Key.IsKnown() && !step.Key.IsNull() && step.Key.RawEquals(keyUnmarked)
			}
		case cty.GetAttrStep:
			matches = keyUnmarked.IsKnown() && !keyUnmarked.IsNull() && keyUnmarked.Type().Equals(cty.String) &&
				keyUnmarked.AsString() == step.Name
		}
		if !matches {
			continue
		}
		valueMarks = append(valueMarks, cty.PathValueMarks{
			Path:  append(cty.Path(nil), pathMark.Path[1:]...),
			Marks: pathMark.Marks,
		})
		if collectionType.IsSetType() {
			keyMarks = mergeValueMarks(keyMarks, pathMark.Marks)
		}
	}
	return keyMarks, valueMarks
}

func mergeValueMarks(target, source cty.ValueMarks) cty.ValueMarks {
	if len(source) == 0 {
		return target
	}
	if target == nil {
		target = make(cty.ValueMarks, len(source))
	}
	for mark := range source {
		target[mark] = struct{}{}
	}
	return target
}

func contextWithIteratorScope(context *hcl.EvalContext, scope deferredIteratorScope) *hcl.EvalContext {
	if len(scope) == 0 {
		return context
	}
	if context == nil {
		context = &hcl.EvalContext{}
	}
	child := context.NewChild()
	child.Variables = make(map[string]cty.Value, len(scope))
	for _, binding := range scope {
		child.Variables[binding.name] = binding.value
	}
	return child
}

func renderDeferredAttributeExpression(attribute *golden.HclAttribute, scope deferredIteratorScope) string {
	expression := attribute.ExprString()
	if len(scope) == 0 {
		return expression
	}
	referenced := expressionRoots(expression)
	if referenced == nil {
		return expression
	}
	lastReferenced := -1
	for index, binding := range scope {
		if _, ok := referenced[binding.name]; ok {
			lastReferenced = index
		}
	}
	if lastReferenced < 0 {
		return expression
	}
	needAncestors := false
	for index := 0; index <= lastReferenced; index++ {
		binding := scope[index]
		if _, ok := referenced[binding.name]; ok && !iteratorBindingLiteralSafe(binding.value) {
			needAncestors = true
			break
		}
	}
	filtered := make(deferredIteratorScope, 0, lastReferenced+1)
	for index := 0; index <= lastReferenced; index++ {
		binding := scope[index]
		if _, ok := referenced[binding.name]; ok || needAncestors {
			filtered = append(filtered, binding)
		}
	}
	result := expression
	for _, binding := range slices.Backward(filtered) {
		bindingExpression := renderIteratorBindingValue(binding, referenced)
		result = fmt.Sprintf("[for %s in [%s] :\n%s\n][0]", binding.name, bindingExpression, result)
	}
	return result
}

func expressionRoots(expressions ...string) map[string]struct{} {
	result := make(map[string]struct{})
	for _, source := range expressions {
		parsed, diagnostics := hclsyntax.ParseExpression(
			[]byte(source), "deferred-expression", hcl.InitialPos,
		)
		if diagnostics.HasErrors() {
			return nil
		}
		for _, traversal := range parsed.Variables() {
			result[traversal.RootName()] = struct{}{}
		}
	}
	return result
}

func iteratorBindingLiteralSafe(value cty.Value) bool {
	unmarked, marks := value.UnmarkDeepWithPaths()
	return unmarked.IsWhollyKnown() && len(marks) == 0
}

func renderIteratorBindingValue(binding deferredIteratorBinding, referenced map[string]struct{}) string {
	unmarked, marks := binding.value.UnmarkDeepWithPaths()
	if unmarked.IsWhollyKnown() && len(marks) == 0 {
		return string(hclwrite.TokensForValue(unmarked).Bytes())
	}
	roots := expressionRoots(binding.source)
	for name := range referenced {
		if roots == nil {
			roots = make(map[string]struct{})
		}
		roots[name] = struct{}{}
	}
	keyName, valueName := safeForVariables(roots, "r42_iterator_key", "r42_iterator_value")
	return fmt.Sprintf(
		"[for %s, %s in (%s) : { key = %s, value = %s }][%d]",
		keyName, valueName, binding.source, keyName, valueName, binding.index,
	)
}

func safeForVariables(roots map[string]struct{}, keyName, valueName string) (string, string) {
	for {
		_, keyCollision := roots[keyName]
		_, valueCollision := roots[valueName]
		if !keyCollision && !valueCollision {
			return keyName, valueName
		}
		keyName += "_"
		valueName += "_"
	}
}

func deferredStaticResearchValues(task cty.Value) map[string]cty.Value {
	values := map[string]cty.Value{
		"phase_mode":     cty.StringVal(string(PhaseModeFull)),
		"sandbox":        cty.NullVal(cty.EmptyObject),
		"harness":        cty.NullVal(cty.EmptyObject),
		"model_provider": cty.NullVal(cty.EmptyObject), "profile": cty.UnknownVal(cty.String),
		"reasoning_effort":    cty.NullVal(cty.String),
		"final_qc_strictness": cty.StringVal(DefaultFinalQCStrictness),
		"prompt":              cty.NullVal(cty.String), "tool_ids": cty.EmptyTupleVal,
		"tool_call_quota": cty.EmptyObjectVal, "terminate_tool_id": cty.NullVal(cty.String),
		"allowed_tools": cty.EmptyTupleVal, "disallowed_tools": cty.EmptyTupleVal,
		"skill_directories": cty.EmptyTupleVal, "skills": cty.EmptyTupleVal,
		"disabled_skills": cty.EmptyTupleVal, "permission": cty.NullVal(cty.String),
		"max_protocol_attempts": cty.NullVal(cty.Number), "timeout": cty.NullVal(cty.String),
		"retry": cty.EmptyTupleVal, "artifact": cty.EmptyObjectVal, "tool_use": cty.EmptyTupleVal, "qc": cty.ListValEmpty(qcBlockType()),
		"collection_model_provider":           cty.NullVal(cty.EmptyObject),
		"collection_tool_ids":                 cty.EmptyTupleVal,
		"collection_mcp_tool_ids":             cty.EmptyTupleVal,
		"collection_mcp_resource_ids":         cty.EmptyTupleVal,
		"collection_allowed_builtin_tools":    cty.EmptyTupleVal,
		"collection_qc_allowed_builtin_tools": cty.EmptyTupleVal,
		"research_allowed_builtin_tools":      cty.EmptyTupleVal,
		"final_qc_allowed_builtin_tools":      cty.EmptyTupleVal,
		"collection_skill_directories":        cty.EmptyTupleVal,
		"collection_skills":                   cty.EmptyTupleVal,
		"collection_disabled_skills":          cty.EmptyTupleVal,
		"collection_batch_size":               cty.NumberIntVal(DefaultCollectionBatchSize),
		"max_collection_rounds":               cty.NullVal(cty.Number),
		"context_window":                      cty.NullVal(cty.Number),
		"auto_compact_token_limit":            cty.NullVal(cty.Number),
		"read_only_call_cap":                  cty.NullVal(cty.Number),
		"tolerations":                         cty.EmptyTupleVal,
		"collection_qc":                       cty.EmptyTupleVal,
		"collection":                          cty.EmptyTupleVal,
		"starlark":                            cty.EmptyTupleVal,
	}
	if task.IsKnown() && task.Type().IsObjectType() {
		taskUnmarked, taskMarks := task.Unmark()
		for name, value := range taskUnmarked.AsValueMap() {
			switch name {
			case "artifact":
				values["artifact"] = artifactMapValue(value)
			case "import_artifact":
				// Imports authorize runtime access but are not an output value.
			case "tool_use":
				values["tool_use"] = toolUseListValue(value)
			case "qc":
				values[name] = projectDeferredQCValue(value)
			case "tolerations":
				values[name] = projectTolerationsPublicValue(value, nil)
			case "retry", "collection_qc", "collection", "starlark":
				if !value.IsNull() {
					values[name] = cty.TupleVal([]cty.Value{value})
				}
			default:
				values[name] = value
			}
		}
		if _, exists := task.Type().AttributeTypes()["profile"]; !exists || task.GetAttr("profile").IsNull() {
			values["profile"] = values["model"]
		}
		if len(taskMarks) > 0 {
			for name, value := range values {
				values[name] = value.WithMarks(taskMarks)
			}
		}
	}
	for _, name := range []string{"context_window", "auto_compact_token_limit", "read_only_call_cap"} {
		values[name] = normalizedOptionalIntValue(values[name])
	}
	if taskHasTerminatingTool(task) {
		values["result"] = cty.UnknownVal(cty.String)
	}
	return values
}

func projectDeferredQCValue(raw cty.Value) cty.Value {
	if isAbsentCtyValue(raw) {
		return cty.ListValEmpty(qcBlockType())
	}
	unmarked, _ := raw.UnmarkDeep()
	if unmarked.IsNull() {
		return cty.ListValEmpty(qcBlockType())
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.List(qcBlockType()))
		if corespec.IsSensitive(raw) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return cty.ListValEmpty(qcBlockType())
	}
	qcObject, _ := raw.Unmark()
	projected := cty.ObjectVal(map[string]cty.Value{
		"criteria":          projectCriteriaField(qcObject),
		"harness":           projectOptionalObjectField(qcObject, "harness"),
		"model_provider":    projectOptionalObjectField(qcObject, "model_provider"),
		"model":             projectStringField(qcObject, "model"),
		"reasoning_effort":  projectStringField(qcObject, "reasoning_effort"),
		"tool_ids":          projectStringListField(qcObject, "tool_ids"),
		"tool_call_quota":   projectNumberMapField(qcObject, "tool_call_quota"),
		"allowed_tools":     projectStringListField(qcObject, "allowed_tools"),
		"disallowed_tools":  projectStringListField(qcObject, "disallowed_tools"),
		"skill_directories": projectStringListField(qcObject, "skill_directories"),
		"skills":            projectStringListField(qcObject, "skills"),
		"disabled_skills":   projectStringListField(qcObject, "disabled_skills"),
		"permission":        projectStringField(qcObject, "permission"),
		"max_qc_rounds":     projectNumberField(qcObject, "max_qc_rounds"),
		"retry":             projectRetryField(qcObject),
		"revise_triage":     projectReviseTriageField(qcObject),
	})
	if corespec.IsSensitive(raw) {
		projected = corespec.MarkSensitive(projected)
	}
	return cty.ListVal([]cty.Value{projected})
}

func projectCriteriaField(object cty.Value) cty.Value {
	value, ok := taskAttribute(object, "criteria")
	if !ok {
		return cty.UnknownVal(cty.Map(cty.String))
	}
	unmarked, _ := value.UnmarkDeep()
	if isAbsentCtyValue(value) || !unmarked.IsKnown() || unmarked.IsNull() ||
		(!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		out := cty.UnknownVal(cty.Map(cty.String))
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	container, _ := value.Unmark()
	attributes := container.AsValueMap()
	values := make(map[string]cty.Value, len(attributes))
	for name, criterion := range attributes {
		criterionUnmarked, _ := criterion.UnmarkDeep()
		if criterionUnmarked.IsKnown() && !criterionUnmarked.IsNull() && criterionUnmarked.Type().Equals(cty.String) {
			out := cty.StringVal(criterionUnmarked.AsString())
			if corespec.IsSensitive(criterion) {
				out = corespec.MarkSensitive(out)
			}
			values[name] = out
			continue
		}
		out := cty.UnknownVal(cty.String)
		if corespec.IsSensitive(criterion) {
			out = corespec.MarkSensitive(out)
		}
		values[name] = out
	}
	var out cty.Value
	if len(values) == 0 {
		out = cty.MapValEmpty(cty.String)
	} else {
		out = cty.MapVal(values)
	}
	if corespec.IsSensitive(value) {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func projectOptionalObjectField(object cty.Value, name string) cty.Value {
	value, ok := taskAttribute(object, name)
	if !ok {
		return cty.NullVal(cty.EmptyObject)
	}
	if isAbsentCtyValue(value) {
		return cty.NullVal(cty.EmptyObject)
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		out := cty.NullVal(cty.EmptyObject)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	return value
}

func projectStringField(object cty.Value, name string) cty.Value {
	value, ok := taskAttribute(object, name)
	if !ok {
		return cty.NullVal(cty.String)
	}
	return tolerationFieldString(value)
}

func projectNumberField(object cty.Value, name string) cty.Value {
	value, ok := taskAttribute(object, name)
	if !ok {
		return cty.NullVal(cty.Number)
	}
	if isAbsentCtyValue(value) {
		return cty.NullVal(cty.Number)
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		out := cty.NullVal(cty.Number)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.Number)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().Equals(cty.Number) {
		return value
	}
	return normalizedOptionalIntValue(value)
}

func projectStringListField(object cty.Value, name string) cty.Value {
	value, ok := taskAttribute(object, name)
	if !ok {
		return cty.ListValEmpty(cty.String)
	}
	if isAbsentCtyValue(value) {
		return cty.ListValEmpty(cty.String)
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		out := cty.ListValEmpty(cty.String)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.List(cty.String))
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.CanIterateElements() {
		return value
	}
	container, _ := value.Unmark()
	items := make([]cty.Value, 0, container.LengthInt())
	iterator := container.ElementIterator()
	for iterator.Next() {
		_, element := iterator.Element()
		items = append(items, tolerationFieldString(element))
	}
	var out cty.Value
	if len(items) == 0 {
		out = cty.ListValEmpty(cty.String)
	} else {
		out = cty.ListVal(items)
	}
	if corespec.IsSensitive(value) {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func projectNumberMapField(object cty.Value, name string) cty.Value {
	value, ok := taskAttribute(object, name)
	if !ok {
		return cty.MapValEmpty(cty.Number)
	}
	if isAbsentCtyValue(value) {
		return cty.MapValEmpty(cty.Number)
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		out := cty.MapValEmpty(cty.Number)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.Map(cty.Number))
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return value
	}
	container, _ := value.Unmark()
	attributes := container.AsValueMap()
	values := make(map[string]cty.Value, len(attributes))
	for key, entry := range attributes {
		if isAbsentCtyValue(entry) {
			values[key] = cty.NullVal(cty.Number)
			continue
		}
		entryUnmarked, _ := entry.UnmarkDeep()
		switch {
		case entryUnmarked.IsNull():
			out := cty.NullVal(cty.Number)
			if corespec.IsSensitive(entry) {
				out = corespec.MarkSensitive(out)
			}
			values[key] = out
		case entryUnmarked.IsKnown() && entryUnmarked.Type().Equals(cty.Number):
			values[key] = normalizedOptionalIntValue(entry)
		default:
			out := cty.UnknownVal(cty.Number)
			if corespec.IsSensitive(entry) {
				out = corespec.MarkSensitive(out)
			}
			values[key] = out
		}
	}
	var out cty.Value
	if len(values) == 0 {
		out = cty.MapValEmpty(cty.Number)
	} else {
		out = cty.MapVal(values)
	}
	if corespec.IsSensitive(value) {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func projectRetryField(object cty.Value) cty.Value {
	value, ok := taskAttribute(object, "retry")
	if !ok {
		return cty.ListValEmpty(retryBlockType)
	}
	if isAbsentCtyValue(value) {
		return cty.ListValEmpty(retryBlockType)
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return cty.ListValEmpty(retryBlockType)
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.List(retryBlockType))
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return cty.ListValEmpty(retryBlockType)
	}
	retryObject, _ := value.Unmark()
	projected := cty.ObjectVal(map[string]cty.Value{
		"lifecycle_retries":    projectNumberField(retryObject, "lifecycle_retries"),
		"model_call_retries":   projectNumberField(retryObject, "model_call_retries"),
		"interval_seconds":     projectNumberField(retryObject, "interval_seconds"),
		"max_interval_seconds": projectNumberField(retryObject, "max_interval_seconds"),
		"error_message_regex":  projectStringListField(retryObject, "error_message_regex"),
	})
	if corespec.IsSensitive(value) {
		projected = corespec.MarkSensitive(projected)
	}
	return cty.ListVal([]cty.Value{projected})
}

func projectReviseTriageField(qcObject cty.Value) cty.Value {
	value, ok := taskAttribute(qcObject, "revise_triage")
	if !ok {
		return cty.ListValEmpty(reviseTriageBlockType())
	}
	if isAbsentCtyValue(value) {
		return cty.ListValEmpty(reviseTriageBlockType())
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return cty.ListValEmpty(reviseTriageBlockType())
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.List(reviseTriageBlockType()))
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return cty.ListValEmpty(reviseTriageBlockType())
	}
	triageObject, _ := value.Unmark()
	projected := cty.ObjectVal(map[string]cty.Value{
		"model_provider":    projectOptionalObjectField(triageObject, "model_provider"),
		"model":             projectStringField(triageObject, "model"),
		"reasoning_effort":  projectStringField(triageObject, "reasoning_effort"),
		"timeout":           projectStringField(triageObject, "timeout"),
		"max_output_tokens": projectNumberField(triageObject, "max_output_tokens"),
	})
	if corespec.IsSensitive(value) {
		projected = corespec.MarkSensitive(projected)
	}
	return cty.ListVal([]cty.Value{projected})
}

func normalizedOptionalIntValue(value cty.Value) cty.Value {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return cty.NullVal(cty.Number)
	}
	unmarked, marks := value.Unmark()
	if unmarked.IsNull() {
		return cty.NullVal(cty.Number).WithMarks(marks)
	}
	if !unmarked.IsKnown() || !unmarked.Type().Equals(cty.Number) {
		return value
	}
	integer, accuracy := unmarked.AsBigFloat().Int64()
	if accuracy != big.Exact {
		return value
	}
	return cty.NumberIntVal(integer).WithMarks(marks)
}

func artifactMapValue(value cty.Value) cty.Value {
	unmarked, marks := value.Unmark()
	if unmarked.Type().IsMapType() {
		return unmarked.WithMarks(marks)
	}
	if !unmarked.Type().IsObjectType() {
		return value
	}
	attributes := unmarked.AsValueMap()
	if len(attributes) == 0 {
		return cty.MapValEmpty(artifactValueType).WithMarks(marks)
	}
	for name, artifact := range attributes {
		fields := artifact.AsValueMap()
		fields["id"] = cty.UnknownVal(cty.String)
		fields["kind"] = cty.StringVal("artifact")
		attributes[name] = cty.ObjectVal(fields)
	}
	return cty.MapVal(attributes).WithMarks(marks)
}

func toolUseListValue(value cty.Value) cty.Value {
	unmarked, marks := value.Unmark()
	if !unmarked.IsKnown() || unmarked.IsNull() ||
		(!unmarked.Type().IsMapType() && !unmarked.Type().IsObjectType()) {
		return value
	}
	items := make([]cty.Value, 0, unmarked.LengthInt())
	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		key, item := iterator.Element()
		if item.Type().IsObjectType() {
			attributes := maps.Clone(item.AsValueMap())
			attributes["name"] = key
			item = cty.ObjectVal(attributes)
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return cty.EmptyTupleVal.WithMarks(marks)
	}
	return cty.TupleVal(items).WithMarks(marks)
}

func taskHasTerminatingTool(task cty.Value) bool {
	unmarked, _ := task.UnmarkDeep()
	if !unmarked.Type().IsObjectType() {
		return false
	}
	if unmarked.Type().HasAttribute("terminate_tool_id") {
		return true
	}
	if !unmarked.Type().HasAttribute("tool_use") {
		return false
	}
	toolUses := unmarked.GetAttr("tool_use")
	if !toolUses.IsKnown() || toolUses.IsNull() ||
		(!toolUses.Type().IsMapType() && !toolUses.Type().IsObjectType()) {
		return false
	}
	iterator := toolUses.ElementIterator()
	for iterator.Next() {
		_, toolUse := iterator.Element()
		if !toolUse.Type().IsObjectType() || !toolUse.Type().HasAttribute("terminate") {
			continue
		}
		terminate, _ := toolUse.GetAttr("terminate").Unmark()
		if terminate.IsKnown() && !terminate.IsNull() && terminate.Type().Equals(cty.Bool) && terminate.True() {
			return true
		}
	}
	return false
}
