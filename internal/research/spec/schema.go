package spec

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/lonegunmanb/golden"
	r42config "github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/debuglog"
	"github.com/lonegunmanb/r42/internal/provider"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

var (
	_ golden.CustomDecode = (*ResearchBlock)(nil)
	_ golden.PlanBlock    = (*ResearchBlock)(nil)
	_ golden.ApplyBlock   = (*ResearchBlock)(nil)
	_ golden.Valuable     = (*ResearchBlock)(nil)
)

type ResearchBlock struct {
	*golden.BaseBlock
	PhaseMode                       PhaseMode             `hcl:"phase_mode,optional"`
	Sandbox                         cty.Value             `hcl:"sandbox,optional"`
	Harness                         cty.Value             `hcl:"harness,optional"`
	ModelProvider                   cty.Value             `hcl:"model_provider,optional"`
	Model                           string                `hcl:"model"`
	Profile                         *string               `hcl:"profile,optional"`
	ReasoningEffort                 *string               `hcl:"reasoning_effort,optional"`
	SystemPrompt                    string                `hcl:"system_prompt"`
	FinalQCStrictness               *string               `hcl:"final_qc_strictness,optional"`
	Prompt                          *string               `hcl:"prompt,optional"`
	ToolIDs                         []string              `hcl:"tool_ids,optional"`
	ToolCallQuota                   map[string]int        `hcl:"tool_call_quota,optional"`
	TerminateToolID                 *string               `hcl:"terminate_tool_id,optional"`
	AllowedTools                    []string              `hcl:"allowed_tools,optional"`
	DisallowedTools                 []string              `hcl:"disallowed_tools,optional"`
	SkillDirectories                []string              `hcl:"skill_directories,optional"`
	Skills                          []string              `hcl:"skills,optional"`
	DisabledSkills                  []string              `hcl:"disabled_skills,optional"`
	Permission                      *Permission           `hcl:"permission,optional"`
	MaxProtocolAttempts             *int                  `hcl:"max_protocol_attempts,optional"`
	Timeout                         *string               `hcl:"timeout,optional"`
	RetryBlocks                     []RetryBlock          `hcl:"retry,block"`
	ArtifactBlocks                  []ArtifactBlock       `hcl:"artifact,block"`
	ImportArtifactBlocks            []ImportArtifactBlock `hcl:"import_artifact,block"`
	ToolUseBlocks                   []ToolUseBlock        `hcl:"tool_use,block"`
	QCBlocks                        []QCBlock             `hcl:"qc,block"`
	CollectionModelProvider         cty.Value             `hcl:"collection_model_provider,optional"`
	CollectionBlocks                []CollectionBlock     `hcl:"collection,block"`
	CollectionToolIDs               []string              `hcl:"collection_tool_ids,optional"`
	CollectionMCPToolIDs            []string              `hcl:"collection_mcp_tool_ids,optional"`
	CollectionMCPResourceIDs        []string              `hcl:"collection_mcp_resource_ids,optional"`
	CollectionAllowedBuiltinTools   []string              `hcl:"collection_allowed_builtin_tools,optional"`
	CollectionQCAllowedBuiltinTools []string              `hcl:"collection_qc_allowed_builtin_tools,optional"`
	ResearchAllowedBuiltinTools     []string              `hcl:"research_allowed_builtin_tools,optional"`
	FinalQCAllowedBuiltinTools      []string              `hcl:"final_qc_allowed_builtin_tools,optional"`
	CollectionSkillDirectories      []string              `hcl:"collection_skill_directories,optional"`
	CollectionSkills                []string              `hcl:"collection_skills,optional"`
	CollectionDisabledSkills        []string              `hcl:"collection_disabled_skills,optional"`
	CollectionBatchSize             *int                  `hcl:"collection_batch_size,optional"`
	MaxCollectionRounds             *int                  `hcl:"max_collection_rounds,optional"`
	ContextWindow                   cty.Value             `hcl:"context_window,optional"`
	AutoCompactTokenLimit           cty.Value             `hcl:"auto_compact_token_limit,optional"`
	ReadOnlyCallCap                 cty.Value             `hcl:"read_only_call_cap,optional"`
	Tolerations                     cty.Value             `hcl:"tolerations,optional"`
	CollectionQCBlocks              []CollectionQCBlock   `hcl:"collection_qc,block"`
	StarlarkBlocks                  []StarlarkBlock       `hcl:"starlark,block"`

	planned                Config
	plannedPath            cty.Value
	deferredTaskExpression string
	deferredImportsOnly    bool
	plannedTaskValue       cty.Value
}

type blockApplier interface {
	ApplyBlock(string) error
}

type blockWorkingDirectoryProvider interface {
	BlockWorkingDirectory(string) (string, error)
}

func (*ResearchBlock) Type() string { return "static" }

func (*ResearchBlock) BlockType() string { return "research" }

func (*ResearchBlock) AddressLength() int { return 3 }

func (*ResearchBlock) CanExecutePrePlan() bool { return false }

func (b *ResearchBlock) EvalContext() *hcl.EvalContext {
	return researchBlockEvalContext(b.BaseBlock)
}

func researchBlockEvalContext(block *golden.BaseBlock) *hcl.EvalContext {
	context := block.EvalContext()
	context.Variables = maps.Clone(context.Variables)
	if _, exists := context.Variables["input"]; !exists {
		context.Variables["input"] = cty.DynamicVal
	}
	context.Functions = maps.Clone(context.Functions)
	if context.Functions == nil {
		context.Functions = make(map[string]function.Function)
	}
	context.Functions["block_wd"] = function.New(&function.Spec{
		Params: []function.Parameter{},
		Type:   function.StaticReturnType(cty.String),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			provider, ok := block.Config().(blockWorkingDirectoryProvider)
			if !ok {
				return cty.NilVal, fmt.Errorf("research %q requires an r42 workspace config", block.Name())
			}
			directory, err := provider.BlockWorkingDirectory(block.Address())
			if err != nil {
				return cty.NilVal, err
			}
			return cty.StringVal(directory), nil
		},
	})
	context.Functions["artifact"] = ArtifactReferenceFunction(declaredArtifactReferences(block, context))
	return context
}

func declaredArtifactReferences(block *golden.BaseBlock, context *hcl.EvalContext) map[string]cty.Value {
	declarations := make(map[string]cty.Value)
	for _, nested := range block.HclBlock().NestedBlocks() {
		if nested.Type != "artifact" || len(nested.Labels) == 0 {
			continue
		}
		name := nested.Labels[len(nested.Labels)-1]
		values := map[string]cty.Value{
			"id":   cty.StringVal(artifactReferenceToken(name, "id")),
			"name": cty.StringVal(name),
			"kind": cty.StringVal("artifact"), "type": cty.UnknownVal(cty.String),
			"path": cty.UnknownVal(cty.String), "description": cty.UnknownVal(cty.String),
			"required": cty.BoolVal(false), "non_empty": cty.BoolVal(false),
		}
		for _, name := range []string{"type", "path", "description"} {
			attribute, ok := nested.Attributes()[name]
			if !ok {
				continue
			}
			value, diagnostics := attribute.Expr.Value(context)
			if !diagnostics.HasErrors() && value.Type().Equals(cty.String) {
				values[name] = value
			}
		}
		for _, name := range []string{"required", "non_empty"} {
			attribute, ok := nested.Attributes()[name]
			if !ok {
				continue
			}
			value, diagnostics := attribute.Expr.Value(context)
			if !diagnostics.HasErrors() && value.Type().Equals(cty.Bool) {
				values[name] = value
			}
		}
		declarations[name] = cty.ObjectVal(values)
	}
	return declarations
}

func (b *ResearchBlock) ExecuteDuringPlan() error {
	return debuglog.PlanBlock(b.Context(), b.Address(), b.BlockType(), func() error {
		if b.deferredTaskExpression != "" && !b.deferredImportsOnly {
			return b.validateDeferredTaskKnownFields()
		}
		if err := b.validateNativeStringFields(); err != nil {
			return err
		}
		config, err := b.toConfig()
		if err != nil {
			return err
		}
		if err = config.Validate(); err != nil {
			return err
		}
		b.planned = config
		b.plannedPath = plannedBlockPath(b.BaseBlock)
		return nil
	})
}

func (b *ResearchBlock) validateDeferredTaskKnownFields() error {
	if isAbsentCtyValue(b.plannedTaskValue) {
		return nil
	}
	unmarked, _ := b.plannedTaskValue.UnmarkDeep()
	projection, err := ExtractReviseTriageProviderProjection(unmarked)
	if err != nil {
		return err
	}
	if err := projection.ValidatePhase1(); err != nil {
		return err
	}
	if tolerations, ok := taskAttribute(unmarked, "tolerations"); ok {
		if err := validatePartialTolerations(tolerations); err != nil {
			return err
		}
	}
	if qc, ok := taskAttribute(unmarked, "qc"); ok {
		if err := validatePartialQCBlock(qc); err != nil {
			return err
		}
	}
	return nil
}

func validatePartialQCBlock(value cty.Value) error {
	if isAbsentCtyValue(value) {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() || !unmarked.IsKnown() ||
		(!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		return nil
	}
	container, _ := value.Unmark()
	quota, ok := taskAttribute(container, "tool_call_quota")
	if !ok {
		return nil
	}
	return validatePartialNumberMap(quota, "qc tool_call_quota")
}

func validatePartialNumberMap(value cty.Value, scope string) error {
	if isAbsentCtyValue(value) {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() || !unmarked.IsKnown() {
		return nil
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return fmt.Errorf("%s must be a map of whole numbers", scope)
	}
	container, _ := value.Unmark()
	for key, entry := range container.AsValueMap() {
		if isAbsentCtyValue(entry) {
			continue
		}
		entryUnmarked, _ := entry.UnmarkDeep()
		if entryUnmarked.IsNull() || !entryUnmarked.IsKnown() {
			continue
		}
		if !entryUnmarked.Type().Equals(cty.Number) {
			return fmt.Errorf("%s for %q must be a whole number", scope, key)
		}
		if _, accuracy := entryUnmarked.AsBigFloat().Int64(); accuracy != big.Exact {
			return fmt.Errorf("%s for %q must be a whole number", scope, key)
		}
	}
	return nil
}

func (b *ResearchBlock) Apply() error {
	applier, ok := b.Config().(blockApplier)
	if !ok {
		return fmt.Errorf("research %q requires an r42 apply config", b.Name())
	}
	return applier.ApplyBlock(b.Address())
}

func (b *ResearchBlock) validateNativeStringFields() error {
	if b.BaseBlock == nil {
		return nil
	}
	root, err := b.HclBlock().ExpandDynamicBlocks(b.EvalContext())
	if err != nil {
		return err
	}
	if err := validateStringAttributes(root, b.EvalContext(), "research", []string{
		"model", "profile", "reasoning_effort", "system_prompt", "prompt", "final_qc_strictness", "terminate_tool_id", "permission", "timeout",
	}); err != nil {
		return err
	}
	if err := validateStringCollections(root, b.EvalContext(), "research", []string{
		"tool_ids", "allowed_tools", "disallowed_tools", "skill_directories", "skills", "disabled_skills",
		"collection_tool_ids", "collection_mcp_tool_ids", "collection_mcp_resource_ids", "collection_allowed_builtin_tools", "collection_qc_allowed_builtin_tools",
		"research_allowed_builtin_tools", "final_qc_allowed_builtin_tools", "collection_skill_directories",
		"collection_skills", "collection_disabled_skills",
	}); err != nil {
		return err
	}
	if err := validateNumberAttributes(root, b.EvalContext(), "research", []string{
		"max_protocol_attempts", "collection_batch_size", "max_collection_rounds",
		"context_window", "auto_compact_token_limit", "read_only_call_cap",
	}); err != nil {
		return err
	}
	for _, nested := range root.NestedBlocks() {
		switch nested.Type {
		case "retry":
			if err := validateNumberAttributes(nested, b.EvalContext(), "research retry", retryNumberAttributeNames()); err != nil {
				return err
			}
			if err := validateStringCollections(nested, b.EvalContext(), "research retry", []string{"error_message_regex"}); err != nil {
				return err
			}
		case "artifact":
			if err := validateStringAttributes(nested, b.EvalContext(), "artifact", []string{"type", "path", "description"}); err != nil {
				return err
			}
			if err := validateBoolAttributes(nested, b.EvalContext(), "artifact", []string{"required", "non_empty"}); err != nil {
				return err
			}
		case "import_artifact":
			if err := validateStringAttributes(nested, b.EvalContext(), "import_artifact", []string{"desc"}); err != nil {
				return err
			}
		case "qc":
			if err := validateQCStringFields(nested, b.EvalContext()); err != nil {
				return err
			}
		case "collection_qc":
			if err := validateCollectionQCStringFields(nested, b.EvalContext()); err != nil {
				return err
			}
		case "collection":
			if err := validateStringAttributes(nested, b.EvalContext(), "collection", []string{"model"}); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCollectionQCStringFields(block *golden.HclBlock, context *hcl.EvalContext) error {
	if err := validateStringAttributes(block, context, "collection qc", []string{"model", "reasoning_effort", "permission"}); err != nil {
		return err
	}
	for _, nested := range block.NestedBlocks() {
		if nested.Type != "retry" {
			continue
		}
		if err := validateNumberAttributes(nested, context, "collection qc retry", retryNumberAttributeNames()); err != nil {
			return err
		}
		return validateStringCollections(nested, context, "collection qc retry", []string{"error_message_regex"})
	}
	return nil
}

func validateQCStringFields(block *golden.HclBlock, context *hcl.EvalContext) error {
	if err := validateStringAttributes(block, context, "qc", []string{"model", "reasoning_effort", "permission"}); err != nil {
		return err
	}
	if err := validateStringCollections(block, context, "qc", []string{
		"tool_ids", "allowed_tools", "disallowed_tools", "skill_directories", "skills", "disabled_skills",
	}); err != nil {
		return err
	}
	if err := validateNumberAttributes(block, context, "qc", []string{"max_qc_rounds"}); err != nil {
		return err
	}
	for _, nested := range block.NestedBlocks() {
		switch nested.Type {
		case "retry":
			if err := validateNumberAttributes(nested, context, "qc retry", retryNumberAttributeNames()); err != nil {
				return err
			}
			if err := validateStringCollections(nested, context, "qc retry", []string{"error_message_regex"}); err != nil {
				return err
			}
		case "revise_triage":
			if err := validateStringAttributes(nested, context, "qc revise_triage", []string{"model", "reasoning_effort", "timeout"}); err != nil {
				return err
			}
			if err := validateNumberAttributes(nested, context, "qc revise_triage", []string{"max_output_tokens"}); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStringAttributes(block *golden.HclBlock, context *hcl.EvalContext, scope string, names []string) error {
	return validateScalarAttributes(block, context, scope, names, cty.String, "string")
}

func validateNumberAttributes(block *golden.HclBlock, context *hcl.EvalContext, scope string, names []string) error {
	return validateScalarAttributes(block, context, scope, names, cty.Number, "number")
}

func validateBoolAttributes(block *golden.HclBlock, context *hcl.EvalContext, scope string, names []string) error {
	return validateScalarAttributes(block, context, scope, names, cty.Bool, "bool")
}

func validateScalarAttributes(
	block *golden.HclBlock,
	context *hcl.EvalContext,
	scope string,
	names []string,
	expectedType cty.Type,
	typeName string,
) error {
	for _, name := range names {
		attribute, ok := block.Attributes()[name]
		if !ok {
			continue
		}
		value, diagnostics := attribute.Expr.Value(context)
		if diagnostics.HasErrors() {
			// note: untested because Golden evaluates native fields before plan execution.
			return fmt.Errorf("evaluate %s %s: %w", scope, name, diagnostics)
		}
		unmarked, _ := value.UnmarkDeep()
		if unmarked.IsNull() {
			continue
		}
		if !unmarked.IsWhollyKnown() {
			// note: untested because Golden rejects unknown native strings before plan execution.
			return fmt.Errorf("%s %s must be known during plan", scope, name)
		}
		if !unmarked.Type().Equals(expectedType) {
			return fmt.Errorf("%s %s must be a %s", scope, name, typeName)
		}
	}
	return nil
}

func retryNumberAttributeNames() []string {
	return []string{"lifecycle_retries", "model_call_retries", "interval_seconds", "max_interval_seconds"}
}

func validateStringCollections(block *golden.HclBlock, context *hcl.EvalContext, scope string, names []string) error {
	for _, name := range names {
		attribute, ok := block.Attributes()[name]
		if !ok {
			continue
		}
		value, diagnostics := attribute.Expr.Value(context)
		if diagnostics.HasErrors() {
			// note: untested because Golden evaluates native fields before plan execution.
			return fmt.Errorf("evaluate %s %s: %w", scope, name, diagnostics)
		}
		unmarked, _ := value.UnmarkDeep()
		if unmarked.IsNull() {
			continue
		}
		if !unmarked.IsWhollyKnown() {
			// note: untested because Golden rejects unknown native collections before plan execution.
			return fmt.Errorf("%s %s must be known during plan", scope, name)
		}
		if !unmarked.CanIterateElements() {
			return fmt.Errorf("%s %s must be a collection of strings", scope, name)
		}
		for iterator := unmarked.ElementIterator(); iterator.Next(); {
			_, element := iterator.Element()
			if element.IsNull() || !element.Type().Equals(cty.String) {
				return fmt.Errorf("%s %s must be a collection of strings", scope, name)
			}
		}
	}
	return nil
}

func (b *ResearchBlock) ResearchConfig() Config {
	return cloneConfig(b.planned)
}

func (b *ResearchBlock) PlannedTaskValue() cty.Value {
	return b.plannedTaskValue
}

// SensitiveFields reports whether any plan-known research field or deferred
// task projection carries sensitivity marks that must survive snapshot encoding.
func (b *ResearchBlock) SensitiveFields() bool {
	if !isAbsentCtyValue(b.Tolerations) && corespec.IsSensitive(b.Tolerations) {
		return true
	}
	for _, value := range []cty.Value{b.ContextWindow, b.AutoCompactTokenLimit, b.ReadOnlyCallCap} {
		if !isAbsentCtyValue(value) && corespec.IsSensitive(value) {
			return true
		}
	}
	for _, qc := range b.QCBlocks {
		for _, triage := range qc.ReviseTriageBlocks {
			for _, value := range []cty.Value{
				triage.ModelProvider, triage.Model, triage.ReasoningEffort, triage.Timeout, triage.MaxOutputTokens,
			} {
				if !isAbsentCtyValue(value) && corespec.IsSensitive(value) {
					return true
				}
			}
		}
	}
	return !isAbsentCtyValue(b.plannedTaskValue) && corespec.IsSensitive(b.plannedTaskValue)
}

func (b *ResearchBlock) DeferredTaskExpression() string {
	return b.deferredTaskExpression
}

func (b *ResearchBlock) Values() map[string]cty.Value {
	if b.deferredTaskExpression != "" {
		return deferredStaticResearchValues(b.plannedTaskValue)
	}
	values := map[string]cty.Value{
		"path":                                b.plannedPath,
		"phase_mode":                          cty.StringVal(string(b.planned.EffectivePhaseMode())),
		"sandbox":                             optionalObjectValue(b.Sandbox),
		"harness":                             optionalObjectValue(b.Harness),
		"model_provider":                      optionalObjectValue(b.ModelProvider),
		"model":                               cty.StringVal(b.Model),
		"profile":                             cty.StringVal(b.planned.ProfileName()),
		"reasoning_effort":                    optionalStringValue(b.ReasoningEffort),
		"system_prompt":                       cty.StringVal(b.SystemPrompt),
		"final_qc_strictness":                 cty.StringVal(finalQCStrictnessValue(b.FinalQCStrictness)),
		"prompt":                              optionalStringValue(b.Prompt),
		"tool_ids":                            stringListValue(b.ToolIDs),
		"tool_call_quota":                     intMapValue(b.ToolCallQuota),
		"terminate_tool_id":                   optionalStringValue(b.TerminateToolID),
		"allowed_tools":                       stringListValue(b.AllowedTools),
		"disallowed_tools":                    stringListValue(b.DisallowedTools),
		"skill_directories":                   stringListValue(b.SkillDirectories),
		"skills":                              stringListValue(b.Skills),
		"disabled_skills":                     stringListValue(b.DisabledSkills),
		"permission":                          optionalPermissionValue(b.Permission),
		"max_protocol_attempts":               optionalIntValue(b.MaxProtocolAttempts),
		"timeout":                             optionalStringValue(b.Timeout),
		"retry":                               retryBlockValues(b.RetryBlocks),
		"artifact":                            ArtifactsValue(b.planned.Artifacts, nil),
		"tool_use":                            toolUseValues(b.planned.ToolUses),
		"qc":                                  qcBlockValues(b.QCBlocks),
		"collection_model_provider":           optionalObjectValue(b.CollectionModelProvider),
		"collection":                          collectionBlockValues(b.CollectionBlocks),
		"collection_tool_ids":                 stringListValue(b.CollectionToolIDs),
		"collection_mcp_tool_ids":             stringListValue(b.CollectionMCPToolIDs),
		"collection_mcp_resource_ids":         stringListValue(b.CollectionMCPResourceIDs),
		"collection_allowed_builtin_tools":    stringListValue(b.CollectionAllowedBuiltinTools),
		"collection_qc_allowed_builtin_tools": stringListValue(b.CollectionQCAllowedBuiltinTools),
		"research_allowed_builtin_tools":      stringListValue(b.ResearchAllowedBuiltinTools),
		"final_qc_allowed_builtin_tools":      stringListValue(b.FinalQCAllowedBuiltinTools),
		"collection_skill_directories":        stringListValue(b.CollectionSkillDirectories),
		"collection_skills":                   stringListValue(b.CollectionSkills),
		"collection_disabled_skills":          stringListValue(b.CollectionDisabledSkills),
		"collection_batch_size":               optionalIntValue(b.CollectionBatchSize),
		"max_collection_rounds":               optionalIntValue(b.MaxCollectionRounds),
		"context_window":                      optionalCtyValue(b.ContextWindow, cty.Number),
		"auto_compact_token_limit":            optionalCtyValue(b.AutoCompactTokenLimit, cty.Number),
		"read_only_call_cap":                  optionalCtyValue(b.ReadOnlyCallCap, cty.Number),
		"tolerations":                         projectTolerationsPublicValue(b.Tolerations, b.planned.Tolerations),
		"collection_qc":                       collectionQCBlockValues(b.CollectionQCBlocks),
		"starlark":                            starlarkBlockValues(b.StarlarkBlocks),
	}
	if b.planned.TerminateToolID != nil {
		values["result"] = cty.UnknownVal(cty.String)
	}
	return values
}

func plannedBlockPath(block *golden.BaseBlock) cty.Value {
	if block == nil {
		return cty.UnknownVal(cty.String)
	}
	provider, ok := block.Config().(blockWorkingDirectoryProvider)
	if !ok {
		return cty.UnknownVal(cty.String)
	}
	directory, err := provider.BlockWorkingDirectory(block.Address())
	if err != nil {
		return cty.UnknownVal(cty.String)
	}
	absolute, err := filepath.Abs(filepath.Clean(filepath.FromSlash(directory)))
	if err != nil {
		return cty.UnknownVal(cty.String)
	}
	return cty.StringVal(filepath.ToSlash(filepath.Clean(absolute)))
}

type RetryBlock struct {
	LifecycleRetries   *int     `hcl:"lifecycle_retries,optional"`
	ModelCallRetries   *int     `hcl:"model_call_retries,optional"`
	IntervalSeconds    *int     `hcl:"interval_seconds,optional"`
	MaxIntervalSeconds *int     `hcl:"max_interval_seconds,optional"`
	ErrorMessageRegex  []string `hcl:"error_message_regex,optional"`
}

var retryBlockType = cty.Object(map[string]cty.Type{
	"lifecycle_retries":    cty.Number,
	"model_call_retries":   cty.Number,
	"interval_seconds":     cty.Number,
	"max_interval_seconds": cty.Number,
	"error_message_regex":  cty.List(cty.String),
})

func retryBlockValues(blocks []RetryBlock) cty.Value {
	if len(blocks) == 0 {
		return cty.ListValEmpty(retryBlockType)
	}
	values := make([]cty.Value, len(blocks))
	for index, block := range blocks {
		values[index] = cty.ObjectVal(map[string]cty.Value{
			"lifecycle_retries":    optionalIntValue(block.LifecycleRetries),
			"model_call_retries":   optionalIntValue(block.ModelCallRetries),
			"interval_seconds":     optionalIntValue(block.IntervalSeconds),
			"max_interval_seconds": optionalIntValue(block.MaxIntervalSeconds),
			"error_message_regex":  stringListValue(block.ErrorMessageRegex),
		})
	}
	return cty.ListVal(values)
}

func qcBlockValues(blocks []QCBlock) cty.Value {
	if len(blocks) != 1 {
		return cty.ListValEmpty(qcBlockType())
	}
	block := blocks[0]
	value := cty.ObjectVal(map[string]cty.Value{
		"criteria":          qcCriteriaValue(block.Criteria),
		"harness":           optionalObjectValue(block.Harness),
		"model_provider":    optionalObjectValue(block.ModelProvider),
		"model":             optionalStringValue(block.Model),
		"reasoning_effort":  optionalStringValue(block.ReasoningEffort),
		"tool_ids":          stringListValue(block.ToolIDs),
		"tool_call_quota":   intMapValue(block.ToolCallQuota),
		"allowed_tools":     stringListValue(block.AllowedTools),
		"disallowed_tools":  stringListValue(block.DisallowedTools),
		"skill_directories": stringListValue(block.SkillDirectories),
		"skills":            stringListValue(block.Skills),
		"disabled_skills":   stringListValue(block.DisabledSkills),
		"permission":        optionalPermissionValue(block.Permission),
		"max_qc_rounds":     optionalIntValue(block.MaxQCRounds),
		"retry":             retryBlockValues(block.RetryBlocks),
		"revise_triage":     reviseTriageBlockValues(block.ReviseTriageBlocks),
	})
	return cty.ListVal([]cty.Value{value})
}

func reviseTriageBlockValues(blocks []ReviseTriageBlock) cty.Value {
	if len(blocks) != 1 {
		return cty.ListValEmpty(reviseTriageBlockType())
	}
	block := blocks[0]
	return cty.ListVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{
		"model_provider":    optionalObjectValue(block.ModelProvider),
		"model":             optionalCtyValue(block.Model, cty.String),
		"reasoning_effort":  optionalCtyValue(block.ReasoningEffort, cty.String),
		"timeout":           optionalCtyValue(block.Timeout, cty.String),
		"max_output_tokens": optionalCtyValue(block.MaxOutputTokens, cty.Number),
	})})
}

func reviseTriageBlockType() cty.Type {
	return cty.Object(map[string]cty.Type{
		"model_provider":    cty.EmptyObject,
		"model":             cty.String,
		"reasoning_effort":  cty.String,
		"timeout":           cty.String,
		"max_output_tokens": cty.Number,
	})
}

func tolerationsValue(tolerations []TolerationConfig) cty.Value {
	if len(tolerations) == 0 {
		return cty.EmptyTupleVal
	}
	values := make([]cty.Value, len(tolerations))
	for index, toleration := range tolerations {
		values[index] = cty.ObjectVal(map[string]cty.Value{
			"key":      cty.StringVal(toleration.Key),
			"operator": cty.StringVal(toleration.Operator),
			"value":    cty.StringVal(toleration.Value),
			"effect":   cty.StringVal(toleration.Effect),
		})
	}
	return cty.TupleVal(values)
}

func tolerationValueType() cty.Type {
	return cty.Object(map[string]cty.Type{
		"key":      cty.String,
		"operator": cty.String,
		"value":    cty.String,
		"effect":   cty.String,
	})
}

func projectTolerationsPublicValue(raw cty.Value, decoded []TolerationConfig) cty.Value {
	if isAbsentCtyValue(raw) {
		return tolerationsValue(decoded)
	}
	unmarked, _ := raw.Unmark()
	if unmarked.IsNull() {
		return tolerationsValue(decoded)
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.List(tolerationValueType()))
		if corespec.IsSensitive(raw) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() && !unmarked.Type().IsSetType() {
		return tolerationsValue(decoded)
	}
	values := make([]cty.Value, 0, unmarked.LengthInt())
	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		_, element := iterator.Element()
		values = append(values, projectTolerationPublicElement(element))
	}
	if len(values) == 0 {
		return cty.EmptyTupleVal
	}
	out := cty.TupleVal(values)
	if raw.IsMarked() {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func projectTolerationPublicElement(element cty.Value) cty.Value {
	unmarked, _ := element.Unmark()
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(tolerationValueType())
		if corespec.IsSensitive(element) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if unmarked.IsNull() || (!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		out := cty.NullVal(tolerationValueType())
		if corespec.IsSensitive(element) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	attributes := map[string]cty.Value{}
	operator, hasOperator := taskAttribute(element, "operator")
	operatorExists := false
	if !hasOperator || isNullCtyValue(operator) {
		out := cty.StringVal("Equal")
		if element.IsMarked() {
			out = corespec.MarkSensitive(out)
		}
		attributes["operator"] = out
	} else {
		attributes["operator"] = tolerationFieldString(operator)
		operatorUnmarked, _ := operator.UnmarkDeep()
		operatorExists = operatorUnmarked.IsKnown() && !operatorUnmarked.IsNull() &&
			operatorUnmarked.Type().Equals(cty.String) && operatorUnmarked.AsString() == "Exists"
	}
	for _, name := range []string{"key", "value", "effect"} {
		field, present := taskAttribute(element, name)
		if name == "value" && operatorExists && (!present || isNullCtyValue(field)) {
			out := cty.StringVal("")
			if element.IsMarked() || (present && corespec.IsSensitive(field)) {
				out = corespec.MarkSensitive(out)
			}
			attributes[name] = out
			continue
		}
		if !present {
			out := cty.NullVal(cty.String)
			if element.IsMarked() {
				out = corespec.MarkSensitive(out)
			}
			attributes[name] = out
			continue
		}
		attributes[name] = tolerationFieldString(field)
	}
	out := cty.ObjectVal(attributes)
	if element.IsMarked() {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func tolerationFieldString(value cty.Value) cty.Value {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		out := cty.NullVal(cty.String)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.IsKnown() {
		out := cty.UnknownVal(cty.String)
		if corespec.IsSensitive(value) {
			out = corespec.MarkSensitive(out)
		}
		return out
	}
	if !unmarked.Type().Equals(cty.String) {
		return value
	}
	out := cty.StringVal(unmarked.AsString())
	if corespec.IsSensitive(value) {
		out = corespec.MarkSensitive(out)
	}
	return out
}

func isNullCtyValue(value cty.Value) bool {
	if isAbsentCtyValue(value) {
		return true
	}
	unmarked, _ := value.UnmarkDeep()
	return unmarked.IsNull()
}

func qcCriteriaValue(value cty.Value) cty.Value {
	criteria, err := normalizeCriteria(value, "qc")
	if err != nil {
		return cty.UnknownVal(cty.Map(cty.String))
	}
	return criteria
}

func qcBlockType() cty.Type {
	return cty.Object(map[string]cty.Type{
		"criteria":          cty.Map(cty.String),
		"harness":           cty.EmptyObject,
		"model_provider":    cty.EmptyObject,
		"model":             cty.String,
		"reasoning_effort":  cty.String,
		"tool_ids":          cty.List(cty.String),
		"tool_call_quota":   cty.Map(cty.Number),
		"allowed_tools":     cty.List(cty.String),
		"disallowed_tools":  cty.List(cty.String),
		"skill_directories": cty.List(cty.String),
		"skills":            cty.List(cty.String),
		"disabled_skills":   cty.List(cty.String),
		"permission":        cty.String,
		"max_qc_rounds":     cty.Number,
		"retry":             cty.List(retryBlockType),
		"revise_triage":     cty.List(reviseTriageBlockType()),
	})
}

func collectionQCBlockValues(blocks []CollectionQCBlock) cty.Value {
	if len(blocks) != 1 {
		return cty.ListValEmpty(collectionQCBlockType())
	}
	block := blocks[0]
	criteria := cty.NullVal(cty.Map(cty.String))
	if hasValue(block.Criteria) {
		criteria = qcCriteriaValue(block.Criteria)
	}
	value := cty.ObjectVal(map[string]cty.Value{
		"criteria":         criteria,
		"harness":          optionalObjectValue(block.Harness),
		"model_provider":   optionalObjectValue(block.ModelProvider),
		"model":            optionalStringValue(block.Model),
		"reasoning_effort": optionalStringValue(block.ReasoningEffort),
		"permission":       optionalPermissionValue(block.Permission),
		"retry":            retryBlockValues(block.RetryBlocks),
	})
	return cty.ListVal([]cty.Value{value})
}

func collectionQCBlockType() cty.Type {
	return cty.Object(map[string]cty.Type{
		"criteria":         cty.Map(cty.String),
		"harness":          cty.EmptyObject,
		"model_provider":   cty.EmptyObject,
		"model":            cty.String,
		"reasoning_effort": cty.String,
		"permission":       cty.String,
		"retry":            cty.List(retryBlockType),
	})
}

func collectionBlockValues(blocks []CollectionBlock) cty.Value {
	if len(blocks) != 1 {
		return cty.ListValEmpty(collectionBlockType())
	}
	block := blocks[0]
	value := cty.ObjectVal(map[string]cty.Value{
		"harness":        optionalObjectValue(block.Harness),
		"model_provider": optionalObjectValue(block.ModelProvider),
		"model":          optionalStringValue(block.Model),
	})
	return cty.ListVal([]cty.Value{value})
}

func collectionBlockType() cty.Type {
	return cty.Object(map[string]cty.Type{
		"harness":        cty.EmptyObject,
		"model_provider": cty.EmptyObject,
		"model":          cty.String,
	})
}

func optionalObjectValue(value cty.Value) cty.Value {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) || value.IsNull() {
		return cty.NullVal(cty.EmptyObject)
	}
	return value
}

func isAbsentCtyValue(value cty.Value) bool {
	return value == cty.NilVal || value.Type().Equals(cty.NilType)
}

func optionalCtyValue(value cty.Value, expected cty.Type) cty.Value {
	if isAbsentCtyValue(value) {
		return cty.NullVal(expected)
	}
	if expected.Equals(cty.Number) {
		return normalizedOptionalIntValue(value)
	}
	unmarked, marks := value.UnmarkDeepWithPaths()
	if unmarked.IsNull() {
		return cty.NullVal(expected).MarkWithPaths(marks)
	}
	if !unmarked.Type().Equals(expected) {
		return value
	}
	return unmarked.MarkWithPaths(marks)
}

func optionalCtyString(value cty.Value, name string) (*string, error) {
	if isAbsentCtyValue(value) {
		return nil, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return nil, nil
	}
	if !unmarked.IsKnown() {
		return nil, fmt.Errorf("%s must be known during plan", name)
	}
	if !unmarked.Type().Equals(cty.String) {
		return nil, fmt.Errorf("%s must be a string", name)
	}
	result := unmarked.AsString()
	return &result, nil
}

func optionalCtyInt(value cty.Value, name string) (*int, error) {
	if isAbsentCtyValue(value) {
		return nil, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return nil, nil
	}
	if !unmarked.IsKnown() {
		return nil, fmt.Errorf("%s must be known during plan", name)
	}
	if !unmarked.Type().Equals(cty.Number) {
		return nil, fmt.Errorf("%s must be a number", name)
	}
	integer, accuracy := unmarked.AsBigFloat().Int64()
	if accuracy != big.Exact {
		return nil, fmt.Errorf("%s must be a whole number", name)
	}
	result := int(integer)
	return &result, nil
}

func optionalPositiveIntCtyValue(value cty.Value, name string) (int, error) {
	parsed, err := optionalCtyInt(value, name)
	if err != nil {
		return 0, err
	}
	if parsed == nil {
		return 0, nil
	}
	if *parsed <= 0 {
		return 0, fmt.Errorf("%s must be positive", name)
	}
	return *parsed, nil
}

func optionalStringValue(value *string) cty.Value {
	if value == nil {
		return cty.NullVal(cty.String)
	}
	return cty.StringVal(*value)
}

func optionalPermissionValue(value *Permission) cty.Value {
	if value == nil {
		return cty.NullVal(cty.String)
	}
	return cty.StringVal(string(*value))
}

func optionalIntValue(value *int) cty.Value {
	if value == nil {
		return cty.NullVal(cty.Number)
	}
	return cty.NumberIntVal(int64(*value))
}

func stringListValue(values []string) cty.Value {
	if len(values) == 0 {
		return cty.ListValEmpty(cty.String)
	}
	result := make([]cty.Value, len(values))
	for index, value := range values {
		result[index] = cty.StringVal(value)
	}
	return cty.ListVal(result)
}

func intMapValue(values map[string]int) cty.Value {
	if len(values) == 0 {
		return cty.MapValEmpty(cty.Number)
	}
	result := make(map[string]cty.Value, len(values))
	for key, value := range values {
		result[key] = cty.NumberIntVal(int64(value))
	}
	return cty.MapVal(result)
}

type ArtifactBlock struct {
	Name         string `hcl:"name,label"`
	ArtifactType string `hcl:"type"`
	Path         string `hcl:"path"`
	Description  string `hcl:"description"`
	Required     bool   `hcl:"required,optional"`
	NonEmpty     bool   `hcl:"non_empty,optional"`
}

type ImportArtifactBlock struct {
	Name    string    `hcl:"name,label"`
	Desc    string    `hcl:"desc"`
	Sources cty.Value `hcl:"sources"`
}

type ToolUseBlock struct {
	Name           string    `hcl:"name,label"`
	ToolID         string    `hcl:"tool_id"`
	Terminate      bool      `hcl:"terminate,optional"`
	Input          cty.Value `hcl:"input,optional"`
	InputFromAgent cty.Value `hcl:"input_from_agent,optional"`
	validations    []corespec.Condition
}

type QCBlock struct {
	Criteria           cty.Value           `hcl:"criteria"`
	Harness            cty.Value           `hcl:"harness,optional"`
	ModelProvider      cty.Value           `hcl:"model_provider,optional"`
	Model              *string             `hcl:"model,optional"`
	ReasoningEffort    *string             `hcl:"reasoning_effort,optional"`
	ToolIDs            []string            `hcl:"tool_ids,optional"`
	ToolCallQuota      map[string]int      `hcl:"tool_call_quota,optional"`
	AllowedTools       []string            `hcl:"allowed_tools,optional"`
	DisallowedTools    []string            `hcl:"disallowed_tools,optional"`
	SkillDirectories   []string            `hcl:"skill_directories,optional"`
	Skills             []string            `hcl:"skills,optional"`
	DisabledSkills     []string            `hcl:"disabled_skills,optional"`
	Permission         *Permission         `hcl:"permission,optional"`
	MaxQCRounds        *int                `hcl:"max_qc_rounds,optional"`
	RetryBlocks        []RetryBlock        `hcl:"retry,block"`
	ReviseTriageBlocks []ReviseTriageBlock `hcl:"revise_triage,block"`
}

type ReviseTriageBlock struct {
	ModelProvider   cty.Value `hcl:"model_provider,optional"`
	Model           cty.Value `hcl:"model,optional"`
	ReasoningEffort cty.Value `hcl:"reasoning_effort,optional"`
	Timeout         cty.Value `hcl:"timeout,optional"`
	MaxOutputTokens cty.Value `hcl:"max_output_tokens,optional"`
}

type CollectionQCBlock struct {
	Criteria        cty.Value    `hcl:"criteria,optional"`
	Harness         cty.Value    `hcl:"harness,optional"`
	ModelProvider   cty.Value    `hcl:"model_provider,optional"`
	Model           *string      `hcl:"model,optional"`
	ReasoningEffort *string      `hcl:"reasoning_effort,optional"`
	Permission      *Permission  `hcl:"permission,optional"`
	RetryBlocks     []RetryBlock `hcl:"retry,block"`
}

type CollectionBlock struct {
	Harness       cty.Value `hcl:"harness,optional"`
	ModelProvider cty.Value `hcl:"model_provider,optional"`
	Model         *string   `hcl:"model,optional"`
}

func (b *ResearchBlock) toConfig() (Config, error) {
	if len(b.RetryBlocks) > 1 {
		return Config{}, errors.New("research must have at most one retry block")
	}
	if len(b.QCBlocks) > 1 {
		return Config{}, errors.New("research must have at most one qc block")
	}
	if len(b.CollectionQCBlocks) > 1 {
		return Config{}, errors.New("research must have at most one collection_qc block")
	}
	if len(b.CollectionBlocks) > 1 {
		return Config{}, errors.New("research must have at most one collection block")
	}
	if len(b.StarlarkBlocks) > 1 {
		return Config{}, errors.New("research must have at most one starlark block")
	}
	timeout, err := optionalDuration(b.Timeout, "timeout")
	if err != nil {
		return Config{}, err
	}
	profile, err := resolveProfile(b.Model, b.Profile)
	if err != nil {
		return Config{}, err
	}
	strictness := finalQCStrictnessValue(b.FinalQCStrictness)
	if b.FinalQCStrictness != nil && *b.FinalQCStrictness == "" {
		return Config{}, errors.New("final_qc_strictness must not be empty")
	}
	contextWindow, err := optionalPositiveIntCtyValue(b.ContextWindow, "context_window")
	if err != nil {
		return Config{}, err
	}
	autoCompactTokenLimit, err := optionalPositiveIntCtyValue(b.AutoCompactTokenLimit, "auto_compact_token_limit")
	if err != nil {
		return Config{}, err
	}
	readOnlyCallCap, err := optionalPositiveIntCtyValue(b.ReadOnlyCallCap, "read_only_call_cap")
	if err != nil {
		return Config{}, err
	}
	tolerations, err := decodeTolerations(b.Tolerations)
	if err != nil {
		return Config{}, err
	}
	var hclBlock *golden.HclBlock
	if b.BaseBlock != nil {
		hclBlock = b.HclBlock()
	}
	config := Config{
		PhaseMode:           b.PhaseMode,
		Sandbox:             b.Sandbox,
		Harness:             b.Harness,
		ModelProvider:       b.ModelProvider,
		SandboxRef:          staticOptionalRef(hclBlock, "sandbox", b.Sandbox),
		HarnessRef:          staticOptionalRef(hclBlock, "harness", b.Harness),
		ModelProviderRef:    staticOptionalRef(hclBlock, "model_provider", b.ModelProvider),
		Model:               b.Model,
		Profile:             profile,
		ReasoningEffort:     clonePointer(b.ReasoningEffort),
		SystemPrompt:        b.SystemPrompt,
		FinalQCStrictness:   strictness,
		Prompt:              clonePointer(b.Prompt),
		TerminateToolID:     cloneStringPointer(b.TerminateToolID),
		TerminateToolIDSet:  b.TerminateToolID != nil,
		MaxProtocolAttempts: DefaultMaxProtocolAttempts,
		Timeout:             timeout,
		Policy: SessionPolicy{
			ToolIDs:          slices.Clone(b.ToolIDs),
			ToolCallQuota:    maps.Clone(b.ToolCallQuota),
			AllowedTools:     slices.Clone(b.AllowedTools),
			DisallowedTools:  slices.Clone(b.DisallowedTools),
			SkillDirectories: slices.Clone(b.SkillDirectories),
			Skills:           slices.Clone(b.Skills),
			DisabledSkills:   slices.Clone(b.DisabledSkills),
			Permission:       PermissionApproveAll,
		},
		CollectionToolIDs:               slices.Clone(b.CollectionToolIDs),
		CollectionMCPToolIDs:            slices.Clone(b.CollectionMCPToolIDs),
		CollectionMCPResourceIDs:        slices.Clone(b.CollectionMCPResourceIDs),
		CollectionAllowedBuiltinTools:   slices.Clone(b.CollectionAllowedBuiltinTools),
		CollectionQCAllowedBuiltinTools: slices.Clone(b.CollectionQCAllowedBuiltinTools),
		ResearchAllowedBuiltinTools:     slices.Clone(b.ResearchAllowedBuiltinTools),
		FinalQCAllowedBuiltinTools:      slices.Clone(b.FinalQCAllowedBuiltinTools),
		CollectionModelProvider:         b.CollectionModelProvider,
		CollectionModelProviderRef:      staticOptionalRef(hclBlock, "collection_model_provider", b.CollectionModelProvider),
		CollectionSkillDirectories:      slices.Clone(b.CollectionSkillDirectories),
		CollectionSkills:                slices.Clone(b.CollectionSkills),
		CollectionDisabledSkills:        slices.Clone(b.CollectionDisabledSkills),
		CollectionBatchSize:             DefaultCollectionBatchSize,
		CollectionBatchSizeSet:          b.CollectionBatchSize != nil,
		MaxCollectionRounds:             defaultMaxCollectionRounds(b.MaxCollectionRounds),
		MaxCollectionRoundsSet:          b.MaxCollectionRounds != nil,
		ContextGovernor: ContextGovernorConfig{
			ContextWindow:         contextWindow,
			AutoCompactTokenLimit: autoCompactTokenLimit,
			ReadOnlyCallCap:       readOnlyCallCap,
		},
		Tolerations: tolerations,
		Starlark:    DefaultStarlarkConfig(),
	}
	if len(b.StarlarkBlocks) == 1 {
		config.Starlark, err = b.StarlarkBlocks[0].config()
		if err != nil {
			return Config{}, err
		}
	}
	if config.Policy.DisallowedTools == nil {
		config.Policy.DisallowedTools = []string{"ask_user"}
	}
	if b.Permission != nil {
		config.Policy.Permission = *b.Permission
	}
	if b.MaxProtocolAttempts != nil {
		config.MaxProtocolAttempts = *b.MaxProtocolAttempts
	}
	if b.CollectionBatchSize != nil {
		config.CollectionBatchSize = *b.CollectionBatchSize
	}
	if len(b.RetryBlocks) == 1 {
		config.Retry, err = b.RetryBlocks[0].override()
		if err != nil {
			return Config{}, err
		}
	}
	config.Artifacts = make([]Artifact, len(b.ArtifactBlocks))
	for index, block := range b.ArtifactBlocks {
		config.Artifacts[index] = block.toArtifact()
	}
	config.Imports = make([]ImportArtifact, len(b.ImportArtifactBlocks))
	for index, block := range b.ImportArtifactBlocks {
		config.Imports[index] = ImportArtifact(block)
	}
	if len(b.ToolUseBlocks) > 0 {
		if len(b.ToolIDs) > 0 || b.TerminateToolID != nil {
			return Config{}, errors.New("tool_use cannot be combined with tool_ids or terminate_tool_id")
		}
		config.ToolUses = make([]ToolUse, len(b.ToolUseBlocks))
		for index, block := range b.ToolUseBlocks {
			config.ToolUses[index] = block.toToolUse()
			if block.ToolID != StarlarkToolName {
				config.Policy.ToolIDs = append(config.Policy.ToolIDs, block.ToolID)
			}
			if block.Terminate {
				if block.ToolID == StarlarkToolName {
					return Config{}, errors.New("the builtin starlark tool cannot terminate research")
				}
				toolID := block.ToolID
				config.TerminateToolID = &toolID
			}
		}
	}
	if len(b.QCBlocks) == 1 {
		config.QC, err = b.QCBlocks[0].toConfig()
		if err != nil {
			return Config{}, err
		}
	}
	if len(b.CollectionQCBlocks) == 1 {
		config.CollectionQC, err = b.CollectionQCBlocks[0].toConfig()
		if err != nil {
			return Config{}, err
		}
	}
	if len(b.CollectionBlocks) == 1 {
		config.Collection, err = b.CollectionBlocks[0].toConfig()
		if err != nil {
			return Config{}, err
		}
	}
	return config, nil
}

func (b ToolUseBlock) toToolUse() ToolUse {
	return ToolUse{
		Name: b.Name, ToolID: b.ToolID, Terminate: b.Terminate,
		Input: b.Input, InputFromAgent: b.InputFromAgent,
		Validations: slices.Clone(b.validations),
	}
}

func toolUseValues(toolUses []ToolUse) cty.Value {
	if len(toolUses) == 0 {
		return cty.EmptyTupleVal
	}
	values := make([]cty.Value, len(toolUses))
	for index, toolUse := range toolUses {
		input, _ := toolUseObject(toolUse.Input, "input")
		agent, _ := toolUseObject(toolUse.InputFromAgent, "input_from_agent")
		values[index] = cty.ObjectVal(map[string]cty.Value{
			"name": cty.StringVal(toolUse.Name), "tool_id": cty.StringVal(toolUse.ToolID),
			"terminate": cty.BoolVal(toolUse.Terminate), "input": input, "input_from_agent": agent,
		})
	}
	return cty.TupleVal(values)
}

func resolveProfile(model string, profile *string) (string, error) {
	if profile == nil {
		return model, nil
	}
	if strings.TrimSpace(*profile) == "" {
		return "", errors.New("research profile must not be empty")
	}
	return *profile, nil
}

func (b RetryBlock) override() (provider.RetryOverride, error) {
	interval, err := optionalSeconds(b.IntervalSeconds, "interval_seconds")
	if err != nil {
		return provider.RetryOverride{}, err
	}
	maxInterval, err := optionalSeconds(b.MaxIntervalSeconds, "max_interval_seconds")
	if err != nil {
		return provider.RetryOverride{}, err
	}
	return provider.RetryOverride{
		LifecycleRetries:  clonePointer(b.LifecycleRetries),
		ModelCallRetries:  clonePointer(b.ModelCallRetries),
		Interval:          interval,
		MaxInterval:       maxInterval,
		ErrorMessageRegex: slices.Clone(b.ErrorMessageRegex),
	}, nil
}

func (b ArtifactBlock) toArtifact() Artifact {
	return Artifact{
		Name:        b.Name,
		Type:        ArtifactType(b.ArtifactType),
		Path:        b.Path,
		Description: b.Description,
		Required:    b.Required,
		NonEmpty:    b.NonEmpty,
	}
}

func (b QCBlock) toConfig() (*QCConfig, error) {
	if len(b.RetryBlocks) > 1 {
		return nil, errors.New("qc must have at most one retry block")
	}
	if len(b.ReviseTriageBlocks) > 1 {
		return nil, errors.New("qc must have at most one revise_triage block")
	}
	criteria, err := normalizeCriteria(b.Criteria, "qc")
	if err != nil {
		return nil, err
	}
	config := &QCConfig{
		Criteria:           criteria,
		Harness:            b.Harness,
		HarnessRef:         staticOptionalRef(nil, "harness", b.Harness),
		ModelProvider:      b.ModelProvider,
		ModelProviderRef:   staticOptionalRef(nil, "model_provider", b.ModelProvider),
		Model:              clonePointer(b.Model),
		ReasoningEffort:    clonePointer(b.ReasoningEffort),
		ToolIDs:            slices.Clone(b.ToolIDs),
		ToolCallQuota:      maps.Clone(b.ToolCallQuota),
		AllowedTools:       slices.Clone(b.AllowedTools),
		DisallowedTools:    slices.Clone(b.DisallowedTools),
		DisallowedToolsSet: b.DisallowedTools != nil,
		SkillDirectories:   slices.Clone(b.SkillDirectories),
		Skills:             slices.Clone(b.Skills),
		DisabledSkills:     slices.Clone(b.DisabledSkills),
		Permission:         clonePointer(b.Permission),
		MaxRounds:          DefaultMaxQCRounds,
	}
	if config.DisallowedTools == nil {
		config.DisallowedTools = DefaultQCDisallowedTools()
	}
	if b.MaxQCRounds != nil {
		config.MaxRounds = *b.MaxQCRounds
	}
	if len(b.RetryBlocks) == 1 {
		config.Retry, err = b.RetryBlocks[0].override()
		if err != nil {
			return nil, err
		}
	}
	if len(b.ReviseTriageBlocks) == 1 {
		config.ReviseTriage, err = b.ReviseTriageBlocks[0].toConfig()
		if err != nil {
			return nil, err
		}
	}
	return config, nil
}

func (b ReviseTriageBlock) toConfig() (*ReviseTriageConfig, error) {
	timeout := DefaultReviseTriageTimeout
	timeoutValue, err := optionalCtyString(b.Timeout, "revise_triage timeout")
	if err != nil {
		return nil, err
	}
	if timeoutValue != nil {
		parsed, err := time.ParseDuration(*timeoutValue)
		if err != nil {
			return nil, fmt.Errorf("revise_triage timeout must be a go duration: %w", err)
		}
		timeout = parsed
	}
	maxOutputTokens := DefaultReviseTriageMaxOutputTokens
	maxOutputTokensValue, err := optionalCtyInt(b.MaxOutputTokens, "revise_triage max_output_tokens")
	if err != nil {
		return nil, err
	}
	if maxOutputTokensValue != nil {
		maxOutputTokens = *maxOutputTokensValue
	}
	model, err := optionalCtyString(b.Model, "revise_triage model")
	if err != nil {
		return nil, err
	}
	reasoningEffort, err := optionalCtyString(b.ReasoningEffort, "revise_triage reasoning_effort")
	if err != nil {
		return nil, err
	}
	return &ReviseTriageConfig{
		ModelProvider:    b.ModelProvider,
		ModelProviderRef: staticOptionalRef(nil, "model_provider", b.ModelProvider),
		Model:            model,
		ReasoningEffort:  reasoningEffort,
		Timeout:          timeout,
		MaxOutputTokens:  maxOutputTokens,
	}, nil
}

func (b CollectionQCBlock) toConfig() (*CollectionQCConfig, error) {
	if len(b.RetryBlocks) > 1 {
		return nil, errors.New("collection qc must have at most one retry block")
	}
	config := &CollectionQCConfig{
		Harness:          b.Harness,
		HarnessRef:       staticOptionalRef(nil, "harness", b.Harness),
		ModelProvider:    b.ModelProvider,
		ModelProviderRef: staticOptionalRef(nil, "model_provider", b.ModelProvider),
		Model:            clonePointer(b.Model),
		ReasoningEffort:  clonePointer(b.ReasoningEffort),
		Permission:       clonePointer(b.Permission),
	}
	if hasValue(b.Criteria) {
		criteria, err := normalizeCriteria(b.Criteria, "collection qc")
		if err != nil {
			return nil, err
		}
		config.Criteria = criteria
	}
	if len(b.RetryBlocks) == 1 {
		var err error
		config.Retry, err = b.RetryBlocks[0].override()
		if err != nil {
			return nil, err
		}
	}
	return config, nil
}

func (b CollectionBlock) toConfig() (*CollectionConfig, error) {
	return &CollectionConfig{
		Harness:          b.Harness,
		HarnessRef:       staticOptionalRef(nil, "harness", b.Harness),
		ModelProvider:    b.ModelProvider,
		ModelProviderRef: staticOptionalRef(nil, "model_provider", b.ModelProvider),
		Model:            clonePointer(b.Model),
	}, nil
}

func staticOptionalRef(block *golden.HclBlock, attribute string, value cty.Value) r42config.OptionalRef {
	if block != nil {
		if _, ok := block.Attributes()[attribute]; !ok {
			return r42config.OptionalRef{State: r42config.RefUnset}
		}
	}
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return r42config.OptionalRef{State: r42config.RefUnset}
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return r42config.OptionalRef{State: r42config.RefExplicitNull}
	}
	if address, _, ok := referenceIdentity(value); ok {
		return r42config.OptionalRef{State: r42config.RefAddress, Address: address, Scope: referenceScope(value)}
	}
	return r42config.OptionalRef{State: r42config.RefUnset}
}

func normalizeCriteria(value cty.Value, scope string) (cty.Value, error) {
	unmarked, marks := value.UnmarkDeepWithPaths()
	if !unmarked.IsWhollyKnown() {
		return cty.NilVal, fmt.Errorf("%s criteria must be wholly known during plan", scope)
	}
	if unmarked.IsNull() || (!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		return cty.NilVal, fmt.Errorf("%s criteria must be map of string", scope)
	}
	for _, criterion := range unmarked.AsValueMap() {
		if criterion.IsNull() || !criterion.Type().Equals(cty.String) {
			return cty.NilVal, fmt.Errorf("%s criteria must be map of string", scope)
		}
	}
	converted, err := convert.Convert(unmarked, cty.Map(cty.String))
	if err != nil {
		return cty.NilVal, fmt.Errorf("%s criteria must be map of string: %w", scope, err)
	}
	return converted.MarkWithPaths(objectMarksToMapPaths(marks)), nil
}

func objectMarksToMapPaths(marks []cty.PathValueMarks) []cty.PathValueMarks {
	result := make([]cty.PathValueMarks, len(marks))
	for index, pathMarks := range marks {
		path := make(cty.Path, len(pathMarks.Path))
		for stepIndex, step := range pathMarks.Path {
			if attribute, ok := step.(cty.GetAttrStep); ok {
				step = cty.IndexStep{Key: cty.StringVal(attribute.Name)}
			}
			path[stepIndex] = step
		}
		result[index] = cty.PathValueMarks{Path: path, Marks: pathMarks.Marks}
	}
	return result
}

func optionalDuration(value *string, name string) (*time.Duration, error) {
	if value == nil {
		return nil, nil
	}
	result, err := time.ParseDuration(*value)
	if err != nil {
		return nil, fmt.Errorf("%s must be a go duration: %w", name, err)
	}
	return &result, nil
}

func decodeTolerations(value cty.Value) ([]TolerationConfig, error) {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return nil, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return nil, nil
	}
	if !unmarked.IsWhollyKnown() {
		return nil, errors.New("tolerations must be wholly known during plan")
	}
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() && !unmarked.Type().IsSetType() {
		return nil, errors.New("tolerations must be a list of objects")
	}
	result := make([]TolerationConfig, 0, unmarked.LengthInt())
	for index, element := range unmarked.AsValueSlice() {
		toleration, err := decodeToleration(element, index)
		if err != nil {
			return nil, err
		}
		result = append(result, toleration)
	}
	return result, nil
}

func decodeToleration(value cty.Value, index int) (TolerationConfig, error) {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() || !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return TolerationConfig{}, fmt.Errorf("tolerations[%d] must be an object", index)
	}
	attributes := unmarked.AsValueMap()
	for name := range attributes {
		switch name {
		case "key", "operator", "value", "effect":
		default:
			return TolerationConfig{}, fmt.Errorf("tolerations[%d] contains unsupported attribute %q", index, name)
		}
	}
	key, keyPresent, err := tolerationString(attributes, index, "key")
	if err != nil {
		return TolerationConfig{}, err
	}
	if !keyPresent || strings.TrimSpace(key) == "" {
		return TolerationConfig{}, fmt.Errorf("tolerations[%d] key must not be empty", index)
	}
	operator, operatorPresent, err := tolerationString(attributes, index, "operator")
	if err != nil {
		return TolerationConfig{}, err
	}
	if !operatorPresent {
		operator = "Equal"
	}
	valueField, valuePresent, err := tolerationString(attributes, index, "value")
	if err != nil {
		return TolerationConfig{}, err
	}
	switch operator {
	case "Equal":
		if !valuePresent || valueField == "" {
			return TolerationConfig{}, fmt.Errorf("tolerations[%d] value is required for Equal operator", index)
		}
	case "Exists":
		if valuePresent && valueField != "" {
			return TolerationConfig{}, fmt.Errorf("tolerations[%d] value must be empty for Exists operator", index)
		}
	default:
		return TolerationConfig{}, fmt.Errorf("tolerations[%d] operator must be Equal or Exists", index)
	}
	effect, effectPresent, err := tolerationString(attributes, index, "effect")
	if err != nil {
		return TolerationConfig{}, err
	}
	if !effectPresent || (effect != "NoSchedule" && effect != "PreferNoSchedule" && effect != "NoExecute") {
		return TolerationConfig{}, fmt.Errorf("tolerations[%d] effect must be NoSchedule, PreferNoSchedule, or NoExecute", index)
	}
	return TolerationConfig{Key: key, Operator: operator, Value: valueField, Effect: effect}, nil
}

func validatePartialTolerations(value cty.Value) error {
	if isAbsentCtyValue(value) {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() || !unmarked.IsKnown() {
		return nil
	}
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() && !unmarked.Type().IsSetType() {
		return errors.New("tolerations must be a list of objects")
	}
	if unmarked.IsWhollyKnown() {
		_, err := decodeTolerations(value)
		return err
	}
	index := 0
	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		_, element := iterator.Element()
		if err := validatePartialTolerationElement(element, index); err != nil {
			return err
		}
		index++
	}
	return nil
}

func validatePartialTolerationElement(value cty.Value, index int) error {
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() {
		return nil
	}
	if unmarked.IsNull() || (!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		return fmt.Errorf("tolerations[%d] must be an object", index)
	}
	attributes := unmarked.AsValueMap()
	for name := range attributes {
		switch name {
		case "key", "operator", "value", "effect":
		default:
			return fmt.Errorf("tolerations[%d] contains unsupported attribute %q", index, name)
		}
	}
	for _, name := range []string{"key", "operator", "value", "effect"} {
		field, exists := attributes[name]
		if !exists {
			continue
		}
		fieldUnmarked, _ := field.UnmarkDeep()
		if !fieldUnmarked.IsKnown() || fieldUnmarked.IsNull() {
			continue
		}
		if !fieldUnmarked.Type().Equals(cty.String) {
			return fmt.Errorf("tolerations[%d] %s must be a string", index, name)
		}
	}
	key, keyKnown, keyPresent := tolerationKnownString(attributes, "key")
	if !keyPresent {
		return fmt.Errorf("tolerations[%d] key must not be empty", index)
	}
	if keyKnown && strings.TrimSpace(key) == "" {
		return fmt.Errorf("tolerations[%d] key must not be empty", index)
	}
	operator, operatorKnown, operatorPresent := tolerationKnownString(attributes, "operator")
	if !operatorPresent {
		operator, operatorKnown = "Equal", true
	}
	valueField, valueKnown, valuePresent := tolerationKnownString(attributes, "value")
	if operatorKnown {
		switch operator {
		case "Equal":
			if !valuePresent || (valueKnown && valueField == "") {
				return fmt.Errorf("tolerations[%d] value is required for Equal operator", index)
			}
		case "Exists":
			if valueKnown && valueField != "" {
				return fmt.Errorf("tolerations[%d] value must be empty for Exists operator", index)
			}
		default:
			return fmt.Errorf("tolerations[%d] operator must be Equal or Exists", index)
		}
	}
	effect, effectKnown, effectPresent := tolerationKnownString(attributes, "effect")
	if !effectPresent {
		return fmt.Errorf("tolerations[%d] effect must be NoSchedule, PreferNoSchedule, or NoExecute", index)
	}
	if effectKnown && effect != "NoSchedule" && effect != "PreferNoSchedule" && effect != "NoExecute" {
		return fmt.Errorf("tolerations[%d] effect must be NoSchedule, PreferNoSchedule, or NoExecute", index)
	}
	return nil
}

func tolerationKnownString(attributes map[string]cty.Value, name string) (string, bool, bool) {
	value, exists := attributes[name]
	if !exists {
		return "", false, false
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return "", true, true
	}
	if !unmarked.IsKnown() || !unmarked.Type().Equals(cty.String) {
		return "", false, true
	}
	return unmarked.AsString(), true, true
}

func tolerationString(attributes map[string]cty.Value, index int, name string) (string, bool, error) {
	value, exists := attributes[name]
	if !exists {
		return "", false, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return "", true, nil
	}
	if !unmarked.IsKnown() || !unmarked.Type().Equals(cty.String) {
		return "", false, fmt.Errorf("tolerations[%d] %s must be a string", index, name)
	}
	return unmarked.AsString(), true, nil
}

func optionalSeconds(value *int, name string) (*time.Duration, error) {
	if value == nil {
		return nil, nil
	}
	if *value < math.MinInt64/int(time.Second) || *value > math.MaxInt64/int(time.Second) {
		return nil, fmt.Errorf("%s is too large", name)
	}
	result := time.Duration(*value) * time.Second
	return &result, nil
}

func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}

// defaultMaxCollectionRounds returns the configured hard cap or the default
// when the block omitted it. The default prevents an unbounded Collection loop
// while still allowing an explicit positive override.
func defaultMaxCollectionRounds(configured *int) *int {
	if configured != nil {
		return clonePointer(configured)
	}
	maximum := DefaultMaxCollectionRounds
	return &maximum
}

var artifactValueType = cty.Object(map[string]cty.Type{
	"id": cty.String, "name": cty.String, "kind": cty.String, "type": cty.String, "path": cty.String,
	"description": cty.String, "required": cty.Bool, "non_empty": cty.Bool,
})

func ArtifactsValue(artifacts []Artifact, resolvedPaths map[string]string) cty.Value {
	return ArtifactsValueWithIDs(artifacts, resolvedPaths, nil)
}

func ArtifactsValueWithIDs(
	artifacts []Artifact,
	resolvedPaths map[string]string,
	ids map[string]string,
) cty.Value {
	if len(artifacts) == 0 {
		return cty.MapValEmpty(artifactValueType)
	}
	values := make(map[string]cty.Value, len(artifacts))
	for _, artifact := range artifacts {
		id := cty.UnknownVal(cty.String)
		if resolved, ok := ids[artifact.Name]; ok {
			id = cty.StringVal(resolved)
		}
		path := cty.UnknownVal(cty.String)
		if filepath.IsAbs(artifact.Path) {
			path = cty.StringVal(artifact.Path)
		}
		if resolved, ok := resolvedPaths[artifact.Name]; ok {
			path = cty.StringVal(resolved)
		}
		values[artifact.Name] = cty.ObjectVal(map[string]cty.Value{
			"id":          id,
			"name":        cty.StringVal(artifact.Name),
			"kind":        cty.StringVal("artifact"),
			"type":        cty.StringVal(string(artifact.Type)),
			"path":        path,
			"description": cty.StringVal(artifact.Description),
			"required":    cty.BoolVal(artifact.Required),
			"non_empty":   cty.BoolVal(artifact.NonEmpty),
		})
	}
	return cty.MapVal(values)
}

func cloneConfig(config Config) Config {
	result := config
	result.Sandbox = config.Sandbox
	result.Harness = config.Harness
	result.ModelProvider = config.ModelProvider
	result.SandboxRef = config.SandboxRef
	result.HarnessRef = config.HarnessRef
	result.ModelProviderRef = config.ModelProviderRef
	result.ReasoningEffort = cloneStringPointer(config.ReasoningEffort)
	result.Prompt = cloneStringPointer(config.Prompt)
	result.TerminateToolID = cloneStringPointer(config.TerminateToolID)
	if config.Timeout != nil {
		timeout := *config.Timeout
		result.Timeout = &timeout
	}
	result.Retry = cloneRetryOverride(config.Retry)
	result.Policy.AllowedTools = slices.Clone(config.Policy.AllowedTools)
	result.Policy.ToolIDs = slices.Clone(config.Policy.ToolIDs)
	result.Policy.ToolCallQuota = maps.Clone(config.Policy.ToolCallQuota)
	result.Policy.DisallowedTools = slices.Clone(config.Policy.DisallowedTools)
	result.Policy.SkillDirectories = slices.Clone(config.Policy.SkillDirectories)
	result.Policy.Skills = slices.Clone(config.Policy.Skills)
	result.Policy.DisabledSkills = slices.Clone(config.Policy.DisabledSkills)
	result.CollectionToolIDs = slices.Clone(config.CollectionToolIDs)
	result.CollectionMCPToolIDs = slices.Clone(config.CollectionMCPToolIDs)
	result.CollectionMCPResourceIDs = slices.Clone(config.CollectionMCPResourceIDs)
	result.CollectionModelProvider = config.CollectionModelProvider
	result.CollectionModelProviderRef = config.CollectionModelProviderRef
	if config.Collection != nil {
		collection := *config.Collection
		collection.Model = cloneStringPointer(config.Collection.Model)
		result.Collection = &collection
	}
	result.CollectionAllowedBuiltinTools = slices.Clone(config.CollectionAllowedBuiltinTools)
	result.CollectionQCAllowedBuiltinTools = slices.Clone(config.CollectionQCAllowedBuiltinTools)
	result.ResearchAllowedBuiltinTools = slices.Clone(config.ResearchAllowedBuiltinTools)
	result.FinalQCAllowedBuiltinTools = slices.Clone(config.FinalQCAllowedBuiltinTools)
	result.CollectionSkillDirectories = slices.Clone(config.CollectionSkillDirectories)
	result.CollectionSkills = slices.Clone(config.CollectionSkills)
	result.CollectionDisabledSkills = slices.Clone(config.CollectionDisabledSkills)
	result.MaxCollectionRounds = clonePointer(config.MaxCollectionRounds)
	result.ContextGovernor = config.ContextGovernor
	result.Tolerations = slices.Clone(config.Tolerations)
	result.Artifacts = slices.Clone(config.Artifacts)
	result.Imports = slices.Clone(config.Imports)
	if config.QC != nil {
		qc := *config.QC
		qc.Model = cloneStringPointer(config.QC.Model)
		qc.ReasoningEffort = cloneStringPointer(config.QC.ReasoningEffort)
		if config.QC.Permission != nil {
			permission := *config.QC.Permission
			qc.Permission = &permission
		}
		qc.Retry = cloneRetryOverride(config.QC.Retry)
		qc.ToolIDs = slices.Clone(config.QC.ToolIDs)
		qc.ToolCallQuota = maps.Clone(config.QC.ToolCallQuota)
		qc.AllowedTools = slices.Clone(config.QC.AllowedTools)
		qc.DisallowedTools = slices.Clone(config.QC.DisallowedTools)
		qc.SkillDirectories = slices.Clone(config.QC.SkillDirectories)
		qc.Skills = slices.Clone(config.QC.Skills)
		qc.DisabledSkills = slices.Clone(config.QC.DisabledSkills)
		if config.QC.ReviseTriage != nil {
			triage := *config.QC.ReviseTriage
			triage.Model = clonePointer(config.QC.ReviseTriage.Model)
			triage.ReasoningEffort = clonePointer(config.QC.ReviseTriage.ReasoningEffort)
			qc.ReviseTriage = &triage
		}
		result.QC = &qc
	}
	if config.CollectionQC != nil {
		collectionQC := *config.CollectionQC
		collectionQC.Model = cloneStringPointer(config.CollectionQC.Model)
		collectionQC.ReasoningEffort = cloneStringPointer(config.CollectionQC.ReasoningEffort)
		if config.CollectionQC.Permission != nil {
			permission := *config.CollectionQC.Permission
			collectionQC.Permission = &permission
		}
		collectionQC.Retry = cloneRetryOverride(config.CollectionQC.Retry)
		result.CollectionQC = &collectionQC
	}
	return result
}

func cloneRetryOverride(retry provider.RetryOverride) provider.RetryOverride {
	result := retry
	result.LifecycleRetries = clonePointer(retry.LifecycleRetries)
	result.ModelCallRetries = clonePointer(retry.ModelCallRetries)
	result.Interval = clonePointer(retry.Interval)
	result.MaxInterval = clonePointer(retry.MaxInterval)
	result.ErrorMessageRegex = slices.Clone(retry.ErrorMessageRegex)
	return result
}
