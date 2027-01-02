package diverge

import (
	"maps"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/lonegunmanb/r42/internal/applyeval"
	r42config "github.com/lonegunmanb/r42/internal/config"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

func buildOverrideEvalContext(planned *plan.Plan, researchPlan modulespec.ResearchPlan, nodeConfig cty.Value) *hcl.EvalContext {
	variables := planned.Context()
	if variables == nil {
		variables = make(map[string]cty.Value)
	}
	symbols := collectAvailableSymbols(planned, researchPlan)
	ensureSymbolNamespace(variables, "sandbox", "sandbox", symbols.Sandboxes)
	ensureSymbolNamespace(variables, "harness", "harness", symbols.Harnesses)
	ensureSymbolNamespace(variables, "model_provider", "provider", symbols.ModelProviders)
	variables["self"] = researchSelfValue(researchPlan, nodeConfig)
	return &hcl.EvalContext{
		Variables: variables,
		Functions: applyeval.PureFunctions(""),
	}
}

func ensureSymbolNamespace(variables map[string]cty.Value, namespace, kind string, names []string) {
	values := make(map[string]cty.Value)
	if existing, ok := variables[namespace]; ok {
		unmarked, _ := existing.UnmarkDeep()
		if unmarked.IsKnown() && !unmarked.IsNull() {
			switch {
			case unmarked.Type().IsObjectType(), unmarked.Type().IsMapType():
				maps.Copy(values, unmarked.AsValueMap())
			default:
				return
			}
		}
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, exists := values[name]; exists {
			continue
		}
		values[name] = symbolObjectValue(kind, namespace+"."+name)
	}
	if len(values) > 0 {
		variables[namespace] = cty.ObjectVal(values)
	}
}

func symbolObjectValue(kind, address string) cty.Value {
	name := address
	if _, after, found := strings.CutLast(address, "."); found {
		name = after
	}
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(address),
		"kind":    cty.StringVal(kind),
		"name":    cty.StringVal(name),
	})
}

func researchSelfValue(researchPlan modulespec.ResearchPlan, nodeConfig cty.Value) cty.Value {
	configValue := researchPlan.Config
	sensitiveAttrs := effectiveSensitiveAttrs(nodeConfig, researchPlan)
	values := map[string]cty.Value{
		"sandbox":                             selfRefValue("sandbox", configValue.SandboxRef, resolvedSandboxAddress(researchPlan)),
		"harness":                             selfRefValue("harness", configValue.HarnessRef, resolvedHarnessAddress(researchPlan)),
		"model_provider":                      selfRefValue("provider", configValue.ModelProviderRef, ""),
		"model":                               cty.StringVal(configValue.Model),
		"profile":                             cty.StringVal(configValue.ProfileName()),
		"reasoning_effort":                    optionalStringValue(configValue.ReasoningEffort),
		"system_prompt":                       cty.StringVal(configValue.SystemPrompt),
		"final_qc_strictness":                 cty.StringVal(configValue.FinalQCStrictness),
		"prompt":                              optionalStringValue(configValue.Prompt),
		"terminate_tool_id":                   optionalStringValue(configValue.TerminateToolID),
		"max_protocol_attempts":               cty.NumberIntVal(int64(configValue.MaxProtocolAttempts)),
		"timeout":                             optionalDurationStringValue(configValue.Timeout),
		"tool_ids":                            stringListValue(configValue.Policy.ToolIDs),
		"tool_call_quota":                     intMapValue(configValue.Policy.ToolCallQuota),
		"allowed_tools":                       optionalStringListValue(configValue.Policy.AllowedTools),
		"disallowed_tools":                    optionalStringListValue(configValue.Policy.DisallowedTools),
		"skill_directories":                   stringListValue(configValue.Policy.SkillDirectories),
		"skills":                              stringListValue(configValue.Policy.Skills),
		"disabled_skills":                     stringListValue(configValue.Policy.DisabledSkills),
		"permission":                          optionalPermissionValue(configValue.Policy.Permission),
		"retry":                               retryValue(configValue.Retry),
		"artifact":                            artifactMapValue(configValue.Artifacts),
		"import_artifact":                     importArtifactMapValue(configValue.Imports),
		"tool_use":                            toolUseMapValue(configValue.ToolUses),
		"qc":                                  nullValue(),
		"collection_model_provider":           selfRefValue("provider", configValue.CollectionModelProviderRef, resolvedCollectionProviderAddress(researchPlan)),
		"collection":                          collectionValue(configValue.Collection, researchPlan.CollectionPhase),
		"collection_qc":                       collectionQCValue(configValue.CollectionQC, researchPlan.CollectionQCPhase),
		"collection_tool_ids":                 stringListValue(configValue.CollectionToolIDs),
		"collection_mcp_tool_ids":             stringListValue(configValue.CollectionMCPToolIDs),
		"collection_mcp_resource_ids":         stringListValue(configValue.CollectionMCPResourceIDs),
		"collection_allowed_builtin_tools":    stringListValue(configValue.CollectionAllowedBuiltinTools),
		"collection_qc_allowed_builtin_tools": stringListValue(configValue.CollectionQCAllowedBuiltinTools),
		"research_allowed_builtin_tools":      stringListValue(configValue.ResearchAllowedBuiltinTools),
		"final_qc_allowed_builtin_tools":      stringListValue(configValue.FinalQCAllowedBuiltinTools),
		"collection_skill_directories":        stringListValue(configValue.CollectionSkillDirectories),
		"collection_skills":                   stringListValue(configValue.CollectionSkills),
		"collection_disabled_skills":          stringListValue(configValue.CollectionDisabledSkills),
		"collection_batch_size":               cty.NumberIntVal(int64(configValue.CollectionBatchSize)),
		"max_collection_rounds":               optionalIntValue(configValue.MaxCollectionRounds),
		"context_window":                      optionalPositiveNumberValue(configValue.ContextGovernor.ContextWindow),
		"auto_compact_token_limit":            optionalPositiveNumberValue(configValue.ContextGovernor.AutoCompactTokenLimit),
		"read_only_call_cap":                  optionalPositiveNumberValue(configValue.ContextGovernor.ReadOnlyCallCap),
		"tolerations":                         tolerationsValue(configValue.Tolerations),
		"starlark":                            starlarkValue(configValue.Starlark),
	}
	if configValue.QC != nil {
		values["qc"] = qcValue(researchPlan, *configValue.QC)
	}
	for attr := range sensitiveAttrs {
		root, _, _ := strings.Cut(attr, ".")
		value, ok := values[root]
		if !ok || value == cty.NilVal || value.Type().Equals(cty.NilType) {
			continue
		}
		values[root] = corespec.MarkSensitive(value)
	}
	return cty.ObjectVal(values)
}

func selfRefValue(kind string, ref r42config.OptionalRef, fallbackAddress string) cty.Value {
	switch ref.State {
	case r42config.RefExplicitNull:
		return nullValue()
	case r42config.RefAddress:
		if ref.Address != "" {
			return symbolObjectValue(kind, ref.Address)
		}
	}
	if fallbackAddress != "" {
		return symbolObjectValue(kind, fallbackAddress)
	}
	return nullValue()
}

func qcValue(researchPlan modulespec.ResearchPlan, qc researchspec.QCConfig) cty.Value {
	criteria := qc.Criteria
	if criteria == cty.NilVal || criteria.Type().Equals(cty.NilType) {
		criteria = nullValue()
	}
	values := map[string]cty.Value{
		"criteria":          criteria,
		"harness":           selfRefValue("harness", qc.HarnessRef, phaseHarnessAddress(researchPlan.QCPhase)),
		"model_provider":    selfRefValue("provider", qc.ModelProviderRef, phaseProviderAddress(researchPlan.QCPhase)),
		"model":             optionalStringValue(qc.Model),
		"reasoning_effort":  optionalStringValue(qc.ReasoningEffort),
		"tool_ids":          stringListValue(qc.ToolIDs),
		"tool_call_quota":   intMapValue(qc.ToolCallQuota),
		"allowed_tools":     optionalStringListValue(qc.AllowedTools),
		"disallowed_tools":  optionalStringListValue(qc.DisallowedTools),
		"skill_directories": stringListValue(qc.SkillDirectories),
		"skills":            stringListValue(qc.Skills),
		"disabled_skills":   stringListValue(qc.DisabledSkills),
		"permission":        optionalPermissionValuePtr(qc.Permission),
		"max_qc_rounds":     cty.NumberIntVal(int64(qc.MaxRounds)),
		"max_rounds":        cty.NumberIntVal(int64(qc.MaxRounds)),
		"retry":             retryValue(qc.Retry),
		"revise_triage":     nullValue(),
	}
	if qc.ReviseTriage != nil {
		values["revise_triage"] = cty.ObjectVal(map[string]cty.Value{
			"model_provider":    selfRefValue("provider", qc.ReviseTriage.ModelProviderRef, ""),
			"model":             optionalStringValue(qc.ReviseTriage.Model),
			"reasoning_effort":  optionalStringValue(qc.ReviseTriage.ReasoningEffort),
			"timeout":           optionalDurationValue(qc.ReviseTriage.Timeout),
			"max_output_tokens": optionalPositiveNumberValue(qc.ReviseTriage.MaxOutputTokens),
		})
	}
	return cty.ObjectVal(values)
}

func collectionValue(collection *researchspec.CollectionConfig, phase *modulespec.PhaseExecutionSpec) cty.Value {
	if collection == nil {
		return nullValue()
	}
	return cty.ObjectVal(map[string]cty.Value{
		"harness":        selfRefValue("harness", collection.HarnessRef, phaseHarnessAddress(phase)),
		"model_provider": selfRefValue("provider", collection.ModelProviderRef, phaseProviderAddress(phase)),
		"model":          optionalStringValue(collection.Model),
	})
}

func collectionQCValue(collectionQC *researchspec.CollectionQCConfig, phase *modulespec.PhaseExecutionSpec) cty.Value {
	if collectionQC == nil {
		return nullValue()
	}
	criteria := collectionQC.Criteria
	if criteria == cty.NilVal || criteria.Type().Equals(cty.NilType) {
		criteria = nullValue()
	}
	return cty.ObjectVal(map[string]cty.Value{
		"criteria":         criteria,
		"harness":          selfRefValue("harness", collectionQC.HarnessRef, phaseHarnessAddress(phase)),
		"model_provider":   selfRefValue("provider", collectionQC.ModelProviderRef, phaseProviderAddress(phase)),
		"model":            optionalStringValue(collectionQC.Model),
		"reasoning_effort": optionalStringValue(collectionQC.ReasoningEffort),
		"permission":       optionalPermissionValuePtr(collectionQC.Permission),
		"retry":            retryValue(collectionQC.Retry),
	})
}

func retryValue(retry provider.RetryOverride) cty.Value {
	values := map[string]cty.Value{
		"lifecycle_retries":    optionalIntValue(retry.LifecycleRetries),
		"model_call_retries":   optionalIntValue(retry.ModelCallRetries),
		"interval_seconds":     optionalDurationSecondsValue(retry.Interval),
		"max_interval_seconds": optionalDurationSecondsValue(retry.MaxInterval),
		"error_message_regex":  stringListValue(retry.ErrorMessageRegex),
	}
	return cty.ObjectVal(values)
}

func artifactMapValue(artifacts []researchspec.Artifact) cty.Value {
	values := make(map[string]cty.Value, len(artifacts))
	for _, artifact := range artifacts {
		values[artifact.Name] = cty.ObjectVal(map[string]cty.Value{
			"name": cty.StringVal(artifact.Name), "type": cty.StringVal(string(artifact.Type)),
			"path": cty.StringVal(artifact.Path), "description": cty.StringVal(artifact.Description),
			"required": cty.BoolVal(artifact.Required), "non_empty": cty.BoolVal(artifact.NonEmpty),
		})
	}
	return cty.ObjectVal(values)
}

func importArtifactMapValue(imports []researchspec.ImportArtifact) cty.Value {
	values := make(map[string]cty.Value, len(imports))
	for _, imported := range imports {
		sources := imported.Sources
		if sources == cty.NilVal || sources.Type().Equals(cty.NilType) {
			sources = cty.EmptyTupleVal
		}
		values[imported.Name] = cty.ObjectVal(map[string]cty.Value{
			"name": cty.StringVal(imported.Name), "desc": cty.StringVal(imported.Desc),
			"sources": sources,
		})
	}
	return cty.ObjectVal(values)
}

func toolUseMapValue(toolUses []researchspec.ToolUse) cty.Value {
	values := make(map[string]cty.Value, len(toolUses))
	for _, toolUse := range toolUses {
		values[toolUse.Name] = cty.ObjectVal(map[string]cty.Value{
			"name": cty.StringVal(toolUse.Name), "tool_id": cty.StringVal(toolUse.ToolID),
			"terminate": cty.BoolVal(toolUse.Terminate), "input": normalizeObjectValue(toolUse.Input),
			"input_from_agent": normalizeObjectValue(toolUse.InputFromAgent),
		})
	}
	return cty.ObjectVal(values)
}

func tolerationsValue(tolerations []researchspec.TolerationConfig) cty.Value {
	if len(tolerations) == 0 {
		return cty.EmptyTupleVal
	}
	values := make([]cty.Value, len(tolerations))
	for index, toleration := range tolerations {
		values[index] = cty.ObjectVal(map[string]cty.Value{
			"key": cty.StringVal(toleration.Key), "operator": cty.StringVal(toleration.Operator),
			"value": cty.StringVal(toleration.Value), "effect": cty.StringVal(toleration.Effect),
		})
	}
	return cty.TupleVal(values)
}

func starlarkValue(starlark researchspec.StarlarkConfig) cty.Value {
	if starlark == (researchspec.StarlarkConfig{}) {
		starlark = researchspec.DefaultStarlarkConfig()
	}
	return cty.ObjectVal(map[string]cty.Value{
		"description":      cty.StringVal(starlark.Description),
		"max_steps":        cty.NumberIntVal(int64(starlark.MaxSteps)),
		"timeout":          cty.StringVal(starlark.Timeout.String()),
		"max_source_bytes": cty.NumberIntVal(int64(starlark.MaxSourceBytes)),
		"max_data_bytes":   cty.NumberIntVal(int64(starlark.MaxDataBytes)),
		"max_result_bytes": cty.NumberIntVal(int64(starlark.MaxResultBytes)),
		"max_stdout_bytes": cty.NumberIntVal(int64(starlark.MaxStdoutBytes)),
		"memory_limit":     cty.NumberIntVal(int64(starlark.MemoryLimit)),
	})
}

func nullValue() cty.Value {
	return cty.NullVal(cty.DynamicPseudoType)
}

func optionalStringValue(value *string) cty.Value {
	if value == nil {
		return nullValue()
	}
	return cty.StringVal(*value)
}

func optionalPermissionValue(permission researchspec.Permission) cty.Value {
	if permission == "" {
		return nullValue()
	}
	return cty.StringVal(string(permission))
}

func optionalPermissionValuePtr(permission *researchspec.Permission) cty.Value {
	if permission == nil {
		return nullValue()
	}
	return optionalPermissionValue(*permission)
}

func optionalDurationValue(duration time.Duration) cty.Value {
	if duration <= 0 {
		return nullValue()
	}
	return cty.StringVal(duration.String())
}

func optionalDurationStringValue(duration *time.Duration) cty.Value {
	if duration == nil {
		return nullValue()
	}
	return cty.StringVal(duration.String())
}

func optionalDurationSecondsValue(duration *time.Duration) cty.Value {
	if duration == nil {
		return nullValue()
	}
	return cty.NumberIntVal(int64(*duration) / int64(time.Second))
}

func optionalIntValue(value *int) cty.Value {
	if value == nil {
		return nullValue()
	}
	return cty.NumberIntVal(int64(*value))
}

func optionalPositiveNumberValue(value int) cty.Value {
	if value <= 0 {
		return nullValue()
	}
	return cty.NumberIntVal(int64(value))
}

func stringListValue(values []string) cty.Value {
	if len(values) == 0 {
		return cty.ListValEmpty(cty.String)
	}
	return cty.ListVal(stringListValues(values))
}

func optionalStringListValue(values []string) cty.Value {
	if values == nil {
		return nullValue()
	}
	return stringListValue(values)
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
