package diverge

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	r42config "github.com/lonegunmanb/r42/internal/config"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

const rootStaticResearchPrefix = "research.static."

type hclBodyNode struct {
	attrs  map[string]hclwrite.Tokens
	blocks []*hclBlockNode
}

type hclBlockNode struct {
	typ    string
	labels []string
	body   *hclBodyNode
}

func newHCLBodyNode() *hclBodyNode {
	return &hclBodyNode{attrs: make(map[string]hclwrite.Tokens)}
}

func (b *hclBodyNode) setAttr(name string, tokens hclwrite.Tokens) {
	if tokens == nil {
		tokens = nullTokens()
	}
	b.attrs[name] = tokens
}

func (b *hclBodyNode) addBlock(block *hclBlockNode) {
	b.blocks = append(b.blocks, block)
}

func nullTokens() hclwrite.Tokens {
	return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte("null")}}
}

func selfTokens(path ...string) hclwrite.Tokens {
	steps := make(hcl.Traversal, 0, len(path)+1)
	steps = append(steps, hcl.TraverseRoot{Name: "self"})
	for _, name := range path {
		steps = append(steps, hcl.TraverseAttr{Name: name})
	}
	return hclwrite.TokensForTraversal(steps)
}

func selfIndexTokens(root, label string, rest ...string) hclwrite.Tokens {
	steps := make(hcl.Traversal, 0, len(rest)+3)
	steps = append(steps,
		hcl.TraverseRoot{Name: "self"},
		hcl.TraverseAttr{Name: root},
		hcl.TraverseIndex{Key: cty.StringVal(label)},
	)
	for _, name := range rest {
		steps = append(steps, hcl.TraverseAttr{Name: name})
	}
	return hclwrite.TokensForTraversal(steps)
}

func symbolTokens(address string) hclwrite.Tokens {
	parts := strings.Split(address, ".")
	steps := make(hcl.Traversal, 0, len(parts))
	for index, part := range parts {
		if index == 0 {
			steps = append(steps, hcl.TraverseRoot{Name: part})
			continue
		}
		steps = append(steps, hcl.TraverseAttr{Name: part})
	}
	return hclwrite.TokensForTraversal(steps)
}

func literalTokens(value cty.Value) (hclwrite.Tokens, error) {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return nullTokens(), nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return nullTokens(), nil
	}
	if !unmarked.IsWhollyKnown() {
		return nil, fmt.Errorf("cannot render unknown value as static HCL")
	}
	return hclwrite.TokensForValue(unmarked), nil
}

func cloneHCLBody(body *hclBodyNode) *hclBodyNode {
	result := newHCLBodyNode()
	for name, tokens := range body.attrs {
		result.attrs[name] = append(hclwrite.Tokens(nil), tokens...)
	}
	for _, block := range body.blocks {
		labels := slices.Clone(block.labels)
		result.blocks = append(result.blocks, &hclBlockNode{
			typ: block.typ, labels: labels, body: cloneHCLBody(block.body),
		})
	}
	return result
}

func hclBodyFromWrite(body *hclwrite.Body) *hclBodyNode {
	result := newHCLBodyNode()
	for name, attr := range body.Attributes() {
		result.attrs[name] = attr.Expr().BuildTokens(nil)
	}
	for _, block := range body.Blocks() {
		result.blocks = append(result.blocks, &hclBlockNode{
			typ:    block.Type(),
			labels: slices.Clone(block.Labels()),
			body:   hclBodyFromWrite(block.Body()),
		})
	}
	return result
}

func renderBlockHCL(block *hclBlockNode) []byte {
	file := hclwrite.NewEmptyFile()
	appendBlockNode(file.Body(), block)
	return hclwrite.Format(file.Bytes())
}

func appendBlockNode(body *hclwrite.Body, node *hclBlockNode) {
	block := body.AppendNewBlock(node.typ, node.labels)
	writeBodyNode(block.Body(), node.body)
}

func writeBodyNode(body *hclwrite.Body, node *hclBodyNode) {
	attrNames := make([]string, 0, len(node.attrs))
	for name := range node.attrs {
		attrNames = append(attrNames, name)
	}
	sort.Strings(attrNames)
	for _, name := range attrNames {
		body.SetAttributeRaw(name, node.attrs[name])
	}
	blocks := append([]*hclBlockNode(nil), node.blocks...)
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i].typ != blocks[j].typ {
			return blocks[i].typ < blocks[j].typ
		}
		return strings.Join(blocks[i].labels, "\x00") < strings.Join(blocks[j].labels, "\x00")
	})
	for _, child := range blocks {
		appendBlockNode(body, child)
	}
}

func normalizeOverrideBody(body *hclBodyNode) {
	for _, block := range body.blocks {
		if block.typ == "qc" {
			if tokens, ok := block.body.attrs["max_rounds"]; ok {
				if _, exists := block.body.attrs["max_qc_rounds"]; !exists {
					block.body.attrs["max_qc_rounds"] = tokens
				}
				delete(block.body.attrs, "max_rounds")
			}
		}
		normalizeOverrideBody(block.body)
	}
}

func rootStaticResearchName(nodeAddr string) (string, error) {
	if nodeAddr == "" {
		return "", fmt.Errorf("node address is required")
	}
	if strings.HasPrefix(nodeAddr, "module.") || nodeAddr == "module" {
		return "", fmt.Errorf("module-scoped node %q is outside Stage 2 diverge scope; only root static research nodes are supported", nodeAddr)
	}
	if strings.HasPrefix(nodeAddr, "research.dynamic.") {
		return "", fmt.Errorf("dynamic research node %q is outside Stage 2 diverge scope; only root static research nodes are supported", nodeAddr)
	}
	if name, ok := strings.CutPrefix(nodeAddr, rootStaticResearchPrefix); ok {
		if name == "" || strings.ContainsAny(name, ".[]") {
			return "", fmt.Errorf("node %q is not a root static research block address", nodeAddr)
		}
		return name, nil
	}
	if strings.HasPrefix(nodeAddr, "s3_folder.") || strings.HasPrefix(nodeAddr, "research.") {
		return "", fmt.Errorf("node %q is outside Stage 2 diverge scope; only root static research nodes are supported", nodeAddr)
	}
	return "", fmt.Errorf("node %q is outside Stage 2 diverge scope; only root static research nodes are supported", nodeAddr)
}

func locateStaticResearchNode(planned *plan.Plan, nodeAddr string) (plan.NodeSpec, modulespec.ResearchPlan, error) {
	if planned == nil {
		return plan.NodeSpec{}, modulespec.ResearchPlan{}, fmt.Errorf("planned plan is required")
	}
	if _, err := rootStaticResearchName(nodeAddr); err != nil {
		return plan.NodeSpec{}, modulespec.ResearchPlan{}, err
	}
	for _, node := range planned.Nodes() {
		if node.Address != nodeAddr {
			continue
		}
		researchPlan, err := modulespec.DecodeResearchPlan(node.Config)
		if err != nil {
			return plan.NodeSpec{}, modulespec.ResearchPlan{}, fmt.Errorf("decode research node %q: %w", nodeAddr, err)
		}
		if researchPlan.Expression != "" {
			return plan.NodeSpec{}, modulespec.ResearchPlan{}, fmt.Errorf("research node %q is not fully resolved and cannot be diverged", nodeAddr)
		}
		return node, researchPlan, nil
	}
	return plan.NodeSpec{}, modulespec.ResearchPlan{}, fmt.Errorf("node %q was not found in the planned plan", nodeAddr)
}

// ExportNodeHCL renders one root static research node as editable HCL with
// sensitive attributes replaced by self.<attr> placeholders.
func ExportNodeHCL(planned *plan.Plan, nodeAddr string) (ExportedNodeHCL, error) {
	node, researchPlan, err := locateStaticResearchNode(planned, nodeAddr)
	if err != nil {
		return ExportedNodeHCL{}, err
	}
	name, err := rootStaticResearchName(nodeAddr)
	if err != nil {
		return ExportedNodeHCL{}, err
	}
	sensitiveAttrs := effectiveSensitiveAttrs(node.Config, researchPlan)
	body, masked, err := researchBodyFromPlan(researchPlan, sensitiveAttrs)
	if err != nil {
		return ExportedNodeHCL{}, fmt.Errorf("render research node %q: %w", nodeAddr, err)
	}
	rendered := renderBlockHCL(&hclBlockNode{
		typ: "research", labels: []string{"static", name}, body: body,
	})
	maskedAttrs := make([]string, 0, len(masked))
	for name := range masked {
		maskedAttrs = append(maskedAttrs, name)
	}
	sort.Strings(maskedAttrs)
	return ExportedNodeHCL{
		NodeAddr:         nodeAddr,
		HCL:              string(rendered),
		MaskedAttrs:      maskedAttrs,
		AvailableSymbols: collectAvailableSymbols(planned, researchPlan),
	}, nil
}

func effectiveSensitiveAttrs(nodeConfig cty.Value, researchPlan modulespec.ResearchPlan) map[string]struct{} {
	result := make(map[string]struct{}, len(researchPlan.SensitiveAttrs)+2)
	for _, attr := range researchPlan.SensitiveAttrs {
		if attr != "" {
			result[attr] = struct{}{}
		}
	}
	if len(result) == 0 && corespec.IsSensitive(nodeConfig) {
		result["prompt"] = struct{}{}
		result["system_prompt"] = struct{}{}
	}
	return result
}

type sensitiveMatcher struct {
	attrs map[string]struct{}
}

func newSensitiveMatcher(attrs map[string]struct{}) sensitiveMatcher {
	return sensitiveMatcher{attrs: attrs}
}

func (m sensitiveMatcher) matches(path ...string) bool {
	if len(m.attrs) == 0 || len(path) == 0 {
		return false
	}
	for attr := range m.attrs {
		if attr == "" {
			continue
		}
		parts := strings.Split(attr, ".")
		if pathPrefixMatch(parts, path) || pathPrefixMatch(path, parts) {
			return true
		}
	}
	return false
}

func pathPrefixMatch(prefix, full []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	for index := range prefix {
		if prefix[index] != full[index] {
			return false
		}
	}
	return true
}

type blockRenderer struct {
	body       *hclBodyNode
	matcher    sensitiveMatcher
	masked     map[string]struct{}
	selfPath   []string
	metaPath   []string
	altPaths   [][]string
	selfTokens func(name string) hclwrite.Tokens
}

func newBlockRenderer(body *hclBodyNode, matcher sensitiveMatcher, masked map[string]struct{}, path ...string) *blockRenderer {
	base := slices.Clone(path)
	return &blockRenderer{
		body:     body,
		matcher:  matcher,
		masked:   masked,
		selfPath: base,
		metaPath: base,
		selfTokens: func(name string) hclwrite.Tokens {
			return selfTokens(append(slices.Clone(base), name)...)
		},
	}
}

func newLabelledBlockRenderer(body *hclBodyNode, matcher sensitiveMatcher, masked map[string]struct{}, blockType, label string) *blockRenderer {
	base := []string{blockType, label}
	return &blockRenderer{
		body:     body,
		matcher:  matcher,
		masked:   masked,
		selfPath: base,
		metaPath: base,
		altPaths: [][]string{{blockType}},
		selfTokens: func(name string) hclwrite.Tokens {
			return selfIndexTokens(blockType, label, name)
		},
	}
}

func (r *blockRenderer) attrPath(base []string, name string) []string {
	return append(slices.Clone(base), name)
}

func (r *blockRenderer) sensitive(name string) bool {
	if r.matcher.matches(r.attrPath(r.selfPath, name)...) {
		return true
	}
	if r.matcher.matches(r.attrPath(r.metaPath, name)...) {
		return true
	}
	for _, alt := range r.altPaths {
		if r.matcher.matches(r.attrPath(alt, name)...) {
			return true
		}
	}
	return false
}

func (r *blockRenderer) mask(name string) bool {
	if !r.sensitive(name) {
		return false
	}
	r.body.setAttr(name, r.selfTokens(name))
	r.masked[strings.Join(r.attrPath(r.metaPath, name), ".")] = struct{}{}
	return true
}

func (r *blockRenderer) setValue(name string, value cty.Value) error {
	if r.mask(name) {
		return nil
	}
	tokens, err := literalTokens(value)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.Join(r.attrPath(r.metaPath, name), "."), err)
	}
	r.body.setAttr(name, tokens)
	return nil
}

func (r *blockRenderer) setString(name, value string) error {
	return r.setValue(name, cty.StringVal(value))
}

func (r *blockRenderer) setOptionalString(name string, value *string) error {
	if value == nil {
		return nil
	}
	return r.setString(name, *value)
}

func (r *blockRenderer) setStringList(name string, values []string) error {
	if values == nil {
		return nil
	}
	return r.setValue(name, cty.ListVal(stringListValues(values)))
}

func (r *blockRenderer) setRef(name string, ref r42config.OptionalRef, fallbackAddr string) {
	hasValue := false
	switch ref.State {
	case r42config.RefAddress:
		hasValue = ref.Address != ""
	case r42config.RefExplicitNull:
		hasValue = true
	default:
		hasValue = fallbackAddr != "" && !implicitSymbolAddress(fallbackAddr)
	}
	if !hasValue {
		return
	}
	if r.mask(name) {
		return
	}
	switch ref.State {
	case r42config.RefAddress:
		if ref.Address != "" {
			r.body.setAttr(name, symbolTokens(ref.Address))
			return
		}
	case r42config.RefExplicitNull:
		r.body.setAttr(name, nullTokens())
		return
	}
	if fallbackAddr != "" && !implicitSymbolAddress(fallbackAddr) {
		r.body.setAttr(name, symbolTokens(fallbackAddr))
	}
}

func researchBodyFromPlan(researchPlan modulespec.ResearchPlan, sensitiveAttrs map[string]struct{}) (*hclBodyNode, map[string]struct{}, error) {
	body := newHCLBodyNode()
	masked := make(map[string]struct{})
	configValue := researchPlan.Config
	matcher := newSensitiveMatcher(sensitiveAttrs)
	addAttr := func(name string, value cty.Value) error {
		if matcher.matches(name) {
			body.setAttr(name, selfTokens(name))
			masked[name] = struct{}{}
			return nil
		}
		tokens, err := literalTokens(value)
		if err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
		body.setAttr(name, tokens)
		return nil
	}
	addRefAttr := func(name string, ref r42config.OptionalRef, fallbackAddr string) {
		if matcher.matches(name) {
			body.setAttr(name, selfTokens(name))
			masked[name] = struct{}{}
			return
		}
		switch ref.State {
		case r42config.RefAddress:
			if ref.Address != "" {
				body.setAttr(name, symbolTokens(ref.Address))
				return
			}
		case r42config.RefExplicitNull:
			body.setAttr(name, nullTokens())
			return
		}
		if fallbackAddr != "" && !implicitSymbolAddress(fallbackAddr) {
			body.setAttr(name, symbolTokens(fallbackAddr))
		}
	}
	addString := func(name, value string) error {
		return addAttr(name, cty.StringVal(value))
	}
	addOptionalString := func(name string, value *string) error {
		if value == nil && !matcher.matches(name) {
			return nil
		}
		if value == nil {
			return addAttr(name, cty.NullVal(cty.String))
		}
		return addAttr(name, cty.StringVal(*value))
	}
	addStringList := func(name string, values []string) error {
		if values == nil && !matcher.matches(name) {
			return nil
		}
		return addAttr(name, cty.ListVal(stringListValues(values)))
	}

	if configValue.PhaseMode != "" {
		if err := addString("phase_mode", string(configValue.PhaseMode)); err != nil {
			return nil, nil, err
		}
	}
	addRefAttr("sandbox", configValue.SandboxRef, resolvedSandboxAddress(researchPlan))
	addRefAttr("harness", configValue.HarnessRef, resolvedHarnessAddress(researchPlan))
	addRefAttr("model_provider", configValue.ModelProviderRef, "")
	if err := addString("model", configValue.Model); err != nil {
		return nil, nil, err
	}
	if configValue.Profile != "" && configValue.Profile != configValue.Model {
		if err := addString("profile", configValue.Profile); err != nil {
			return nil, nil, err
		}
	}
	if err := addOptionalString("reasoning_effort", configValue.ReasoningEffort); err != nil {
		return nil, nil, err
	}
	if err := addString("system_prompt", configValue.SystemPrompt); err != nil {
		return nil, nil, err
	}
	if configValue.FinalQCStrictness != "" {
		if err := addString("final_qc_strictness", configValue.FinalQCStrictness); err != nil {
			return nil, nil, err
		}
	}
	if err := addOptionalString("prompt", configValue.Prompt); err != nil {
		return nil, nil, err
	}
	for _, item := range []struct {
		name   string
		values []string
	}{
		{"tool_ids", configValue.Policy.ToolIDs},
		{"allowed_tools", configValue.Policy.AllowedTools},
		{"disallowed_tools", configValue.Policy.DisallowedTools},
		{"skill_directories", configValue.Policy.SkillDirectories},
		{"skills", configValue.Policy.Skills},
		{"disabled_skills", configValue.Policy.DisabledSkills},
		{"collection_tool_ids", configValue.CollectionToolIDs},
		{"collection_mcp_tool_ids", configValue.CollectionMCPToolIDs},
		{"collection_mcp_resource_ids", configValue.CollectionMCPResourceIDs},
		{"collection_allowed_builtin_tools", configValue.CollectionAllowedBuiltinTools},
		{"collection_qc_allowed_builtin_tools", configValue.CollectionQCAllowedBuiltinTools},
		{"research_allowed_builtin_tools", configValue.ResearchAllowedBuiltinTools},
		{"final_qc_allowed_builtin_tools", configValue.FinalQCAllowedBuiltinTools},
		{"collection_skill_directories", configValue.CollectionSkillDirectories},
		{"collection_skills", configValue.CollectionSkills},
		{"collection_disabled_skills", configValue.CollectionDisabledSkills},
	} {
		if err := addStringList(item.name, item.values); err != nil {
			return nil, nil, err
		}
	}
	if len(configValue.Policy.ToolCallQuota) > 0 || matcher.matches("tool_call_quota") {
		quota := make(map[string]cty.Value, len(configValue.Policy.ToolCallQuota))
		for key, value := range configValue.Policy.ToolCallQuota {
			quota[key] = cty.NumberIntVal(int64(value))
		}
		if err := addAttr("tool_call_quota", cty.MapVal(quota)); err != nil {
			return nil, nil, err
		}
	}
	if err := addOptionalString("terminate_tool_id", configValue.TerminateToolID); err != nil {
		return nil, nil, err
	}
	if configValue.Policy.Permission != "" || matcher.matches("permission") {
		if err := addString("permission", string(configValue.Policy.Permission)); err != nil {
			return nil, nil, err
		}
	}
	if configValue.MaxProtocolAttempts > 0 || matcher.matches("max_protocol_attempts") {
		if err := addAttr("max_protocol_attempts", cty.NumberIntVal(int64(configValue.MaxProtocolAttempts))); err != nil {
			return nil, nil, err
		}
	}
	if configValue.Timeout != nil || matcher.matches("timeout") {
		timeout := cty.NullVal(cty.String)
		if configValue.Timeout != nil {
			timeout = cty.StringVal(configValue.Timeout.String())
		}
		if err := addAttr("timeout", timeout); err != nil {
			return nil, nil, err
		}
	}
	if configValue.CollectionModelProviderRef.State != r42config.RefUnset || matcher.matches("collection_model_provider") {
		addRefAttr("collection_model_provider", configValue.CollectionModelProviderRef, resolvedCollectionProviderAddress(researchPlan))
	}
	if configValue.CollectionBatchSize > 0 || matcher.matches("collection_batch_size") {
		if err := addAttr("collection_batch_size", cty.NumberIntVal(int64(configValue.CollectionBatchSize))); err != nil {
			return nil, nil, err
		}
	}
	if configValue.MaxCollectionRounds != nil || matcher.matches("max_collection_rounds") {
		rounds := cty.NullVal(cty.Number)
		if configValue.MaxCollectionRounds != nil {
			rounds = cty.NumberIntVal(int64(*configValue.MaxCollectionRounds))
		}
		if err := addAttr("max_collection_rounds", rounds); err != nil {
			return nil, nil, err
		}
	}
	for _, governor := range []struct {
		name  string
		value int
	}{
		{"context_window", configValue.ContextGovernor.ContextWindow},
		{"auto_compact_token_limit", configValue.ContextGovernor.AutoCompactTokenLimit},
		{"read_only_call_cap", configValue.ContextGovernor.ReadOnlyCallCap},
	} {
		if governor.value > 0 || matcher.matches(governor.name) {
			if err := addAttr(governor.name, cty.NumberIntVal(int64(governor.value))); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(configValue.Tolerations) > 0 || matcher.matches("tolerations") {
		values := make([]cty.Value, len(configValue.Tolerations))
		for index, toleration := range configValue.Tolerations {
			values[index] = cty.ObjectVal(map[string]cty.Value{
				"key": cty.StringVal(toleration.Key), "operator": cty.StringVal(toleration.Operator),
				"value": cty.StringVal(toleration.Value), "effect": cty.StringVal(toleration.Effect),
			})
		}
		if err := addAttr("tolerations", cty.ListVal(values)); err != nil {
			return nil, nil, err
		}
	}

	if hasRetryOverride(configValue.Retry) || matcher.matches("retry") {
		retryNode, err := retryBlockNode(configValue.Retry, matcher, masked, "retry")
		if err != nil {
			return nil, nil, err
		}
		body.addBlock(retryNode)
	}
	for _, artifact := range configValue.Artifacts {
		artifactBody := newHCLBodyNode()
		renderer := newLabelledBlockRenderer(artifactBody, matcher, masked, "artifact", artifact.Name)
		if err := renderer.setString("type", string(artifact.Type)); err != nil {
			return nil, nil, err
		}
		if err := renderer.setString("path", artifact.Path); err != nil {
			return nil, nil, err
		}
		if err := renderer.setString("description", artifact.Description); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("required", cty.BoolVal(artifact.Required)); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("non_empty", cty.BoolVal(artifact.NonEmpty)); err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "artifact", labels: []string{artifact.Name}, body: artifactBody})
	}
	for _, imported := range configValue.Imports {
		importBody := newHCLBodyNode()
		renderer := newLabelledBlockRenderer(importBody, matcher, masked, "import_artifact", imported.Name)
		if err := renderer.setString("desc", imported.Desc); err != nil {
			return nil, nil, err
		}
		sources := imported.Sources
		if sources == cty.NilVal || sources.Type().Equals(cty.NilType) {
			sources = cty.EmptyTupleVal
		}
		if err := renderer.setValue("sources", sources); err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "import_artifact", labels: []string{imported.Name}, body: importBody})
	}
	for _, toolUse := range configValue.ToolUses {
		toolBody := newHCLBodyNode()
		renderer := newLabelledBlockRenderer(toolBody, matcher, masked, "tool_use", toolUse.Name)
		if err := renderer.setString("tool_id", toolUse.ToolID); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("terminate", cty.BoolVal(toolUse.Terminate)); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("input", normalizeObjectValue(toolUse.Input)); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("input_from_agent", normalizeObjectValue(toolUse.InputFromAgent)); err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "tool_use", labels: []string{toolUse.Name}, body: toolBody})
	}
	if configValue.QC != nil {
		qcBody, err := qcBodyFromConfig(researchPlan, *configValue.QC, matcher, masked)
		if err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "qc", body: qcBody})
	}
	if configValue.CollectionQC != nil {
		collectionQCBody, err := collectionQCBodyFromConfig(researchPlan, *configValue.CollectionQC, matcher, masked)
		if err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "collection_qc", body: collectionQCBody})
	}
	if configValue.Collection != nil {
		collectionBody, err := collectionBodyFromConfig(researchPlan, *configValue.Collection, matcher, masked)
		if err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "collection", body: collectionBody})
	}
	if configValue.Starlark != (researchspec.StarlarkConfig{}) && configValue.Starlark != researchspec.DefaultStarlarkConfig() {
		starlarkBody := newHCLBodyNode()
		renderer := newBlockRenderer(starlarkBody, matcher, masked, "starlark")
		if err := renderer.setString("description", configValue.Starlark.Description); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("max_steps", cty.NumberIntVal(int64(configValue.Starlark.MaxSteps))); err != nil {
			return nil, nil, err
		}
		if err := renderer.setString("timeout", configValue.Starlark.Timeout.String()); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("max_source_bytes", cty.NumberIntVal(int64(configValue.Starlark.MaxSourceBytes))); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("max_data_bytes", cty.NumberIntVal(int64(configValue.Starlark.MaxDataBytes))); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("max_result_bytes", cty.NumberIntVal(int64(configValue.Starlark.MaxResultBytes))); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("max_stdout_bytes", cty.NumberIntVal(int64(configValue.Starlark.MaxStdoutBytes))); err != nil {
			return nil, nil, err
		}
		if err := renderer.setValue("memory_limit", cty.NumberIntVal(int64(configValue.Starlark.MemoryLimit))); err != nil {
			return nil, nil, err
		}
		body.addBlock(&hclBlockNode{typ: "starlark", body: starlarkBody})
	}
	return body, masked, nil
}

func qcBodyFromConfig(researchPlan modulespec.ResearchPlan, qc researchspec.QCConfig, matcher sensitiveMatcher, masked map[string]struct{}) (*hclBodyNode, error) {
	body := newHCLBodyNode()
	renderer := newBlockRenderer(body, matcher, masked, "qc")
	criteria := qc.Criteria
	if criteria == cty.NilVal || criteria.Type().Equals(cty.NilType) {
		criteria = cty.MapValEmpty(cty.String)
	}
	if err := renderer.setValue("criteria", criteria); err != nil {
		return nil, err
	}
	renderer.setRef("harness", qc.HarnessRef, phaseHarnessAddress(researchPlan.QCPhase))
	renderer.setRef("model_provider", qc.ModelProviderRef, phaseProviderAddress(researchPlan.QCPhase))
	if err := renderer.setOptionalString("model", qc.Model); err != nil {
		return nil, err
	}
	if err := renderer.setOptionalString("reasoning_effort", qc.ReasoningEffort); err != nil {
		return nil, err
	}
	for _, item := range []struct {
		name   string
		values []string
	}{
		{"tool_ids", qc.ToolIDs},
		{"allowed_tools", qc.AllowedTools},
		{"disallowed_tools", qc.DisallowedTools},
		{"skill_directories", qc.SkillDirectories},
		{"skills", qc.Skills},
		{"disabled_skills", qc.DisabledSkills},
	} {
		if err := renderer.setStringList(item.name, item.values); err != nil {
			return nil, err
		}
	}
	if len(qc.ToolCallQuota) > 0 {
		quota := make(map[string]cty.Value, len(qc.ToolCallQuota))
		for key, value := range qc.ToolCallQuota {
			quota[key] = cty.NumberIntVal(int64(value))
		}
		if err := renderer.setValue("tool_call_quota", cty.MapVal(quota)); err != nil {
			return nil, err
		}
	}
	if qc.Permission != nil && *qc.Permission != "" {
		if err := renderer.setString("permission", string(*qc.Permission)); err != nil {
			return nil, err
		}
	}
	if qc.MaxRounds > 0 {
		if err := renderer.setValue("max_qc_rounds", cty.NumberIntVal(int64(qc.MaxRounds))); err != nil {
			return nil, err
		}
	}
	if hasRetryOverride(qc.Retry) {
		retryNode, err := retryBlockNode(qc.Retry, matcher, masked, "qc", "retry")
		if err != nil {
			return nil, err
		}
		body.addBlock(retryNode)
	}
	if qc.ReviseTriage != nil {
		reviseBody := newHCLBodyNode()
		reviseRenderer := newBlockRenderer(reviseBody, matcher, masked, "qc", "revise_triage")
		reviseRenderer.setRef("model_provider", qc.ReviseTriage.ModelProviderRef, "")
		if err := reviseRenderer.setOptionalString("model", qc.ReviseTriage.Model); err != nil {
			return nil, err
		}
		if err := reviseRenderer.setOptionalString("reasoning_effort", qc.ReviseTriage.ReasoningEffort); err != nil {
			return nil, err
		}
		if qc.ReviseTriage.Timeout > 0 {
			if err := reviseRenderer.setString("timeout", qc.ReviseTriage.Timeout.String()); err != nil {
				return nil, err
			}
		}
		if qc.ReviseTriage.MaxOutputTokens > 0 {
			if err := reviseRenderer.setValue("max_output_tokens", cty.NumberIntVal(int64(qc.ReviseTriage.MaxOutputTokens))); err != nil {
				return nil, err
			}
		}
		body.addBlock(&hclBlockNode{typ: "revise_triage", body: reviseBody})
	}
	return body, nil
}

func collectionQCBodyFromConfig(researchPlan modulespec.ResearchPlan, collectionQC researchspec.CollectionQCConfig, matcher sensitiveMatcher, masked map[string]struct{}) (*hclBodyNode, error) {
	body := newHCLBodyNode()
	renderer := newBlockRenderer(body, matcher, masked, "collection_qc")
	if collectionQC.Criteria != cty.NilVal && !collectionQC.Criteria.Type().Equals(cty.NilType) && !collectionQC.Criteria.IsNull() {
		if err := renderer.setValue("criteria", collectionQC.Criteria); err != nil {
			return nil, err
		}
	}
	renderer.setRef("harness", collectionQC.HarnessRef, phaseHarnessAddress(researchPlan.CollectionQCPhase))
	renderer.setRef("model_provider", collectionQC.ModelProviderRef, phaseProviderAddress(researchPlan.CollectionQCPhase))
	if err := renderer.setOptionalString("model", collectionQC.Model); err != nil {
		return nil, err
	}
	if err := renderer.setOptionalString("reasoning_effort", collectionQC.ReasoningEffort); err != nil {
		return nil, err
	}
	if collectionQC.Permission != nil && *collectionQC.Permission != "" {
		if err := renderer.setString("permission", string(*collectionQC.Permission)); err != nil {
			return nil, err
		}
	}
	if hasRetryOverride(collectionQC.Retry) {
		retryNode, err := retryBlockNode(collectionQC.Retry, matcher, masked, "collection_qc", "retry")
		if err != nil {
			return nil, err
		}
		body.addBlock(retryNode)
	}
	return body, nil
}

func collectionBodyFromConfig(researchPlan modulespec.ResearchPlan, collection researchspec.CollectionConfig, matcher sensitiveMatcher, masked map[string]struct{}) (*hclBodyNode, error) {
	body := newHCLBodyNode()
	renderer := newBlockRenderer(body, matcher, masked, "collection")
	renderer.setRef("harness", collection.HarnessRef, phaseHarnessAddress(researchPlan.CollectionPhase))
	renderer.setRef("model_provider", collection.ModelProviderRef, phaseProviderAddress(researchPlan.CollectionPhase))
	if err := renderer.setOptionalString("model", collection.Model); err != nil {
		return nil, err
	}
	return body, nil
}

func retryBlockNode(retry provider.RetryOverride, matcher sensitiveMatcher, masked map[string]struct{}, basePath ...string) (*hclBlockNode, error) {
	body := newHCLBodyNode()
	renderer := newBlockRenderer(body, matcher, masked, basePath...)
	if retry.LifecycleRetries != nil {
		if err := renderer.setValue("lifecycle_retries", cty.NumberIntVal(int64(*retry.LifecycleRetries))); err != nil {
			return nil, err
		}
	}
	if retry.ModelCallRetries != nil {
		if err := renderer.setValue("model_call_retries", cty.NumberIntVal(int64(*retry.ModelCallRetries))); err != nil {
			return nil, err
		}
	}
	if retry.Interval != nil {
		if err := renderer.setValue("interval_seconds", cty.NumberIntVal(int64(*retry.Interval)/1_000_000_000)); err != nil {
			return nil, err
		}
	}
	if retry.MaxInterval != nil {
		if err := renderer.setValue("max_interval_seconds", cty.NumberIntVal(int64(*retry.MaxInterval)/1_000_000_000)); err != nil {
			return nil, err
		}
	}
	if len(retry.ErrorMessageRegex) > 0 {
		if err := renderer.setValue("error_message_regex", cty.ListVal(stringListValues(retry.ErrorMessageRegex))); err != nil {
			return nil, err
		}
	}
	return &hclBlockNode{typ: "retry", body: body}, nil
}

func hasRetryOverride(retry provider.RetryOverride) bool {
	return retry.LifecycleRetries != nil || retry.ModelCallRetries != nil || retry.Interval != nil ||
		retry.MaxInterval != nil || len(retry.ErrorMessageRegex) > 0
}

func normalizeObjectValue(value cty.Value) cty.Value {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) || value.IsNull() {
		return cty.EmptyObjectVal
	}
	return value
}

func stringListValues(values []string) []cty.Value {
	result := make([]cty.Value, len(values))
	for index, value := range values {
		result[index] = cty.StringVal(value)
	}
	return result
}

func implicitSymbolAddress(address string) bool {
	return address == r42config.ImplicitHostSandboxAddress || address == r42config.ImplicitCopilotAddress
}

func resolvedSandboxAddress(researchPlan modulespec.ResearchPlan) string {
	if researchPlan.Config.SandboxRef.Address != "" {
		return researchPlan.Config.SandboxRef.Address
	}
	if researchPlan.Sandbox != nil && !researchPlan.Sandbox.Implicit {
		return researchPlan.Sandbox.Address
	}
	return ""
}

func resolvedHarnessAddress(researchPlan modulespec.ResearchPlan) string {
	if researchPlan.Config.HarnessRef.Address != "" {
		return researchPlan.Config.HarnessRef.Address
	}
	if researchPlan.Harness != nil && !researchPlan.Harness.Implicit {
		return researchPlan.Harness.Address
	}
	return ""
}

func resolvedCollectionProviderAddress(researchPlan modulespec.ResearchPlan) string {
	if researchPlan.Config.CollectionModelProviderRef.Address != "" {
		return researchPlan.Config.CollectionModelProviderRef.Address
	}
	return phaseProviderAddress(researchPlan.CollectionPhase)
}

func phaseHarnessAddress(phase *modulespec.PhaseExecutionSpec) string {
	if phase == nil {
		return ""
	}
	return phase.HarnessAddr
}

func phaseProviderAddress(phase *modulespec.PhaseExecutionSpec) string {
	if phase == nil {
		return ""
	}
	return phase.ModelProviderAddr
}

func collectAvailableSymbols(planned *plan.Plan, researchPlan modulespec.ResearchPlan) AvailableSymbols {
	sandboxes := make(map[string]struct{})
	harnesses := make(map[string]struct{})
	providers := make(map[string]struct{})
	tools := make(map[string]struct{})
	mcpServers := make(map[string]struct{})

	contextValues := planned.Context()
	addContextNames(contextValues, "sandbox", sandboxes)
	addContextNames(contextValues, "harness", harnesses)
	addContextNames(contextValues, "model_provider", providers)
	addContextNames(contextValues, "go_tool", tools)
	addContextNames(contextValues, "external_tool", tools)
	addContextNames(contextValues, "mcp_server", mcpServers)

	for key, spec := range researchPlan.Sandboxes {
		addSymbolName(sandboxes, "sandbox", key, spec.Name, spec.Address)
	}
	for key, spec := range researchPlan.RootSandboxes {
		addSymbolName(sandboxes, "sandbox", key, spec.Name, spec.Address)
	}
	for key, spec := range researchPlan.Harnesses {
		addSymbolName(harnesses, "harness", key, spec.Name, spec.Address)
	}
	for key, spec := range researchPlan.RootHarnesses {
		addSymbolName(harnesses, "harness", key, spec.Name, spec.Address)
	}
	for key := range researchPlan.Providers {
		addSymbolName(providers, "model_provider", key, "", key)
	}
	for key := range researchPlan.RootProviders {
		addSymbolName(providers, "model_provider", key, "", key)
	}
	for _, tool := range planned.Tools() {
		switch {
		case tool.Address != "":
			tools[tool.Address] = struct{}{}
		case tool.ID != "":
			tools[tool.ID] = struct{}{}
		}
	}
	for _, server := range researchPlan.MCPServers {
		if server.Name != "" {
			mcpServers[server.Name] = struct{}{}
		}
		if server.RuntimeName != "" {
			mcpServers[server.RuntimeName] = struct{}{}
		}
	}
	for _, tool := range researchPlan.MCPTools {
		if tool.Server.Name != "" {
			mcpServers[tool.Server.Name] = struct{}{}
		}
	}
	for _, resource := range researchPlan.MCPResources {
		if resource.Server.Name != "" {
			mcpServers[resource.Server.Name] = struct{}{}
		}
	}
	return AvailableSymbols{
		Sandboxes:      sortedSet(sandboxes),
		Harnesses:      sortedSet(harnesses),
		ModelProviders: sortedSet(providers),
		Tools:          sortedSet(tools),
		MCPServers:     sortedSet(mcpServers),
	}
}

func addContextNames(contextValues map[string]cty.Value, namespace string, result map[string]struct{}) {
	value, ok := contextValues[namespace]
	if !ok {
		return
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() || !unmarked.IsKnown() {
		return
	}
	switch {
	case unmarked.Type().IsObjectType():
		for name := range unmarked.Type().AttributeTypes() {
			result[name] = struct{}{}
		}
	case unmarked.Type().IsMapType():
		for name := range unmarked.AsValueMap() {
			result[name] = struct{}{}
		}
	}
}

func addSymbolName(result map[string]struct{}, kind, key, specName, specAddress string) {
	name := key
	if specName != "" {
		name = specName
	}
	if index := strings.Index(name, kind+"."); index >= 0 {
		name = name[index+len(kind)+1:]
	}
	if name == "" && specAddress != "" {
		name = strings.TrimPrefix(specAddress, kind+".")
	}
	if name != "" {
		result[name] = struct{}{}
	}
}

func sortedSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
